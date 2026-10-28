package trace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"drr/mod"
)

// MaxBody caps the bytes kept of one response; past it the input carries
// meta.cut = true. The caller still gets the whole body. A var so a test can
// lower it.
var MaxBody = 32 << 20

// MaxType caps the bytes kept of a response's Content-Type: the server
// fills it, and a recording reaches traces.db and an agent's context
// (D176, final Minor 3).
const MaxType = 200

// The classes of a recorded error (D176): what mod's steps tell apart
// with errors.Is/As (readabilityReason), kept so a replay of the error is
// classified as the live one was.
const (
	classTimeout = "timeout"
	classBlocked = "blocked"
	classOther   = "other"
)

func errClass(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, mod.ErrSSRFGuard):
		return classBlocked
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return classTimeout
	}
	return classOther
}

// replayedError is a recorded error given back: its text, and the class a
// caller's errors.Is/As sees (a net.Error with Timeout() for a timeout,
// mod.ErrSSRFGuard for a blocked address).
type replayedError struct {
	msg   string
	class string
}

func (e *replayedError) Error() string   { return e.msg }
func (e *replayedError) Timeout() bool   { return e.class == classTimeout }
func (e *replayedError) Temporary() bool { return false }
func (e *replayedError) Unwrap() error {
	if e.class == classBlocked {
		return mod.ErrSSRFGuard
	}
	return nil
}

// KeyOf is the exchange's key: method and URL with any password hidden, so
// credentials in a URL are never stored.
func KeyOf(req *http.Request) string { return req.Method + " " + req.URL.Redacted() }

// capType is a Content-Type cut to MaxType bytes without splitting a
// character. A cut names the charset the header names, none included, which
// a replay's mod.ParsePage reads as the fetch did (D188): when the
// cut would name another, the media type is kept with that charset alone.
func capType(v string) string {
	if len(v) <= MaxType {
		return v
	}
	cut := cutAt(v, MaxType)
	if cs := mod.HeaderCharset(v); mod.HeaderCharset(cut) != cs {
		mt, _, _ := strings.Cut(v, ";")
		if mt = strings.TrimSpace(mt); cs == "" {
			return cutAt(mt, MaxType)
		}
		param := "; charset=" + cs
		return cutAt(mt, MaxType-len(param)) + param
	}
	return cut
}

// cutAt is v cut to at most n bytes without splitting a character.
func cutAt(v string, n int) string {
	if len(v) <= n {
		return v
	}
	for n > 0 && !utf8.RuneStart(v[n]) {
		n--
	}
	return v[:n]
}

// Redact is raw with any password in its userinfo hidden, as KeyOf does for
// the request URL: a feed URL, an item's link or a Location header (recorder
// M8). The client turns that userinfo into an Authorization header, which is
// never recorded. One that does not parse is "", not recorded: it cannot be
// followed either.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Redacted()
}

// GetKey is KeyOf for a GET of u.
func GetKey(u *url.URL) string { return http.MethodGet + " " + u.Redacted() }

// LinkKey is KeyOf for a GET of link, or "" when Redact(link) is.
func LinkKey(link string) string {
	if r := Redact(link); r != "" {
		return http.MethodGet + " " + r
	}
	return ""
}

// RecordingTransport wraps base and reports each round trip to sink once its
// body is closed (a redirect hop is one round trip, an error one with no
// body). Kind "http", Key "METHOD URL" (password redacted), Meta {status, type
// (at most MaxType bytes), location, error+class for a transport error, bodyerror+bodyclass for the
// first non-EOF error reading the body, cut}, Body the bytes the caller read,
// at most MaxBody. Request headers are never read or recorded, and response
// headers only as Meta names.
//
// It is safe for concurrent use: calls to sink are serialised under one lock
// per transport, so a sink needs none (and must not block, it holds the lock).
// Two transports sharing one sink need a lock of their own or a serialised
// sink. A body the caller never closes is never reported: that exchange is
// lost.
func RecordingTransport(base http.RoundTripper, sink func(Input)) http.RoundTripper {
	return &recordingTransport{base: base, sink: sink}
}

type recordingTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	sink func(Input)
}

func (t *recordingTransport) report(in Input) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sink(in)
}

func (t *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := KeyOf(req)
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		t.report(Input{Kind: "http", Key: key, Meta: map[string]any{"error": err.Error(), "class": errClass(err)}})
		return nil, err
	}
	meta := map[string]any{"status": resp.StatusCode}
	if v := resp.Header.Get("Content-Type"); v != "" {
		meta["type"] = capType(v)
	}
	if v := resp.Header.Get("Location"); v != "" {
		meta["location"] = Redact(v)
	}
	resp.Body = &recordingBody{rc: resp.Body, t: t, key: key, meta: meta}
	return resp, nil
}

type recordingBody struct {
	rc   io.ReadCloser
	t    *recordingTransport
	key  string
	meta map[string]any
	buf  bytes.Buffer
	cut  bool
	err  error
	once sync.Once
}

func (b *recordingBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		if room := MaxBody - b.buf.Len(); n <= room {
			b.buf.Write(p[:n])
		} else {
			if room > 0 {
				b.buf.Write(p[:room])
			}
			b.cut = true
		}
	}
	if err != nil && err != io.EOF && b.err == nil {
		b.err = err
	}
	return n, err
}

func (b *recordingBody) Close() error {
	err := b.rc.Close()
	b.once.Do(func() {
		if b.cut {
			b.meta["cut"] = true
		}
		if b.err != nil {
			b.meta["bodyerror"] = b.err.Error()
			// A step's timeout (#readability's, the reference fetch's) is its
			// request's context deadline, which ends the read with
			// context.DeadlineExceeded: class timeout. So is the feed
			// client's Timeout, which the main package's tracedClient leaves
			// to that deadline alone (recorder M2).
			b.meta["bodyclass"] = errClass(b.err)
		}
		b.t.report(Input{Kind: "http", Key: b.key, Meta: b.meta, Body: b.buf.Bytes()})
	})
	return err
}

// ReplayingTransportWith answers each "METHOD URL" from r's http inputs in
// order: a URL asked twice gets its exchanges in turn, a recorded error (dial
// or mid-body) is returned with its class, and `location` is restored so
// http.Client follows redirects. A request the recording does not hold (or
// holds fewer times, or holds with neither a status nor an error) calls
// missing("request ‹url›") and returns mod.NotRecorded of the same text; no
// request ever reaches the network. A body recorded cut at MaxBody replays up
// to the cut, then calls missing("request ‹url› (body past MaxBody)") and
// fails with mod.NotRecorded, so a replay never silently differs from a
// recording whose caller got the whole body.
//
// answer is the fallback (D176): a request the recording's exchanges do not
// hold, or no longer hold, is offered to answer before it is missing, and
// answer's Input is replayed as a recorded exchange is (its status, type,
// location, error and body). Only when answer declines, or is nil, is missing
// called.
//
// Safe for concurrent use: the exchanges are handed out under a lock. missing
// and answer may be called concurrently.
func ReplayingTransportWith(r *Recording, missing func(string), answer func(*http.Request) (Input, bool)) http.RoundTripper {
	t := &replayingTransport{missing: missing, answer: answer, byKey: map[string][]Input{}}
	for _, in := range r.Inputs {
		if in.Kind == "http" {
			t.byKey[in.Key] = append(t.byKey[in.Key], in)
		}
	}
	return t
}

type replayingTransport struct {
	missing func(string)
	answer  func(*http.Request) (Input, bool)
	mu      sync.Mutex
	byKey   map[string][]Input
}

func (t *replayingTransport) miss(what string) error {
	if t.missing != nil {
		t.missing(what)
	}
	return mod.NotRecorded(what)
}

func (t *replayingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := KeyOf(req)
	what := "request " + req.URL.Redacted()
	t.mu.Lock()
	var in Input
	ok := len(t.byKey[key]) > 0
	if ok {
		in = t.byKey[key][0]
		t.byKey[key] = t.byKey[key][1:]
	}
	t.mu.Unlock()
	if !ok && t.answer != nil {
		in, ok = t.answer(req) // outside the lock: answer takes its own
	}
	if !ok {
		return nil, t.miss(what)
	}
	if msg, _ := in.Meta["error"].(string); msg != "" {
		class, _ := in.Meta["class"].(string)
		return nil, &replayedError{msg: msg, class: class}
	}
	status := int(MetaNumber(in.Meta["status"]))
	if status == 0 {
		return nil, t.miss(what)
	}
	h := http.Header{}
	if v, _ := in.Meta["type"].(string); v != "" {
		h.Set("Content-Type", v)
	}
	if v, _ := in.Meta["location"].(string); v != "" {
		h.Set("Location", v)
	}
	var rd io.Reader = bytes.NewReader(in.Body)
	if msg, _ := in.Meta["bodyerror"].(string); msg != "" {
		class, _ := in.Meta["bodyclass"].(string)
		rd = io.MultiReader(rd, errReader{&replayedError{msg: msg, class: class}})
	} else if cut, _ := in.Meta["cut"].(bool); cut {
		rd = io.MultiReader(rd, &cutReader{t: t, what: what + " (body past MaxBody)"})
	}
	return &http.Response{
		Status:        strconv.Itoa(status) + " " + http.StatusText(status),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(rd),
		ContentLength: -1,
		Request:       req,
	}, nil
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// cutReader ends a body recorded cut: on its first read, past the kept bytes,
// it reports the miss and fails.
type cutReader struct {
	t    *replayingTransport
	what string
	err  error
}

func (r *cutReader) Read([]byte) (int, error) {
	if r.err == nil {
		r.err = r.t.miss(r.what)
	}
	return 0, r.err
}

// MetaNumber reads a Meta number whatever it came back as: traces.db returns
// JSON, so a number may be float64 or an int.
func MetaNumber(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	}
	return 0
}
