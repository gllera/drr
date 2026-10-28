package trace

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"drr/internal/jsonx"
	"drr/mod"
)

// D176: errors keep their class, a body error is recorded, a cut body
// is never silently replayed whole, and the transports are race-safe.

// replayOf replays what recorded holds through a client.
func replayOf(in []Input, missing func(string)) *http.Client {
	return &http.Client{Transport: ReplayingTransportWith(&Recording{Inputs: in}, missing, nil)}
}

// viaJSON gives inputs back as the store does: Meta through JSON.
func viaJSON(t *testing.T, in []Input) []Input {
	t.Helper()
	out := make([]Input, len(in))
	for i, x := range in {
		b, err := jsonx.Marshal(x.Meta)
		if err != nil {
			t.Fatal(err)
		}
		x.Meta = nil
		if err := jsonx.Unmarshal(b, &x.Meta); err != nil {
			t.Fatal(err)
		}
		out[i] = x
	}
	return out
}

// A step's timeout is its request's context deadline (as #readability sets
// it), and one that fires mid-body is recorded as a timeout and replayed as
// one. The deadline fires on an event, once the first half was read: the
// context is cancelled with the cause context.DeadlineExceeded, which is what
// the transport ends the body with, as an expired deadline's cause is. No
// clock decides it, so a slow (-race) run cannot expire it before the
// response arrives.
func TestBodyReadErrorRecordedAndReplayed(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("half a page"))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)

	var got []Input
	c := &http.Client{Transport: RecordingTransport(http.DefaultTransport, func(in Input) { got = append(got, in) })}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	half := make([]byte, len("half a page"))
	if _, err := io.ReadFull(resp.Body, half); err != nil {
		t.Fatalf("first half: %v", err)
	}
	cancel(context.DeadlineExceeded)
	rest, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	body := string(half) + string(rest)
	if !errors.Is(err, context.DeadlineExceeded) || body != "half a page" {
		t.Fatalf("live = %q, %v; want the half page, then the deadline", body, err)
	}
	if len(got) != 1 || got[0].Meta["bodyerror"] == nil || got[0].Meta["bodyclass"] != "timeout" || string(got[0].Body) != "half a page" {
		t.Fatalf("recorded = %+v", got)
	}

	_, body, err = httpGet(t, replayOf(viaJSON(t, got), nil), srv.URL+"/")
	var ne net.Error
	if body != "half a page" || !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("replay = %q, %v; want the body then a timeout", body, err)
	}
}

type failingBase struct{ err error }

func (b failingBase) RoundTrip(*http.Request) (*http.Response, error) { return nil, b.err }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// TestReplayedErrorsKeepTheirReason: #readability notes the same reason for a
// recorded timeout and a blocked address as the live run did.
func TestReplayedErrorsKeepTheirReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"timeout", timeoutErr{}, "timeout"},
		{"deadline", context.DeadlineExceeded, "timeout"},
		{"blocked", errors.Join(mod.ErrSSRFGuard, errors.New("private address")), "blocked address"},
		{"other", errors.New("boom"), "network error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason := func(c *http.Client) string {
				item := &mod.RawItem{Title: "T", Content: "x", Link: "https://example.com/a"}
				ctx := mod.WithHTTPClient(context.Background(), c)
				if err := mod.Process(ctx, "#readability", item); err != nil {
					t.Fatal(err)
				}
				return excerptReason(item.Notes)
			}
			var got []Input
			live := reason(&http.Client{Transport: RecordingTransport(failingBase{tc.err}, func(in Input) { got = append(got, in) })})
			if len(got) != 1 {
				t.Fatalf("recorded = %+v", got)
			}
			replayed := reason(replayOf(viaJSON(t, got), nil))
			if live != tc.want || replayed != live {
				t.Errorf("live %q, replayed %q, want %q", live, replayed, tc.want)
			}
		})
	}
}

func TestReplayingCutBodyIsNotSilentlyWhole(t *testing.T) {
	old := MaxBody
	MaxBody = 5
	defer func() { MaxBody = old }()
	srv := newSite()
	defer srv.Close()
	var got []Input
	if _, _, err := httpGet(t, recorder(&got), srv.URL+"/long"); err != nil {
		t.Fatal(err)
	}
	var missing []string
	_, body, err := httpGet(t, replayOf(got, func(s string) { missing = append(missing, s) }), srv.URL+"/long")
	if body != "01234" || !errors.Is(err, mod.ErrNotRecorded) {
		t.Errorf("replay = %q, %v", body, err)
	}
	if len(missing) != 1 || missing[0] != "request "+srv.URL+"/long (body past MaxBody)" {
		t.Errorf("missing = %v", missing)
	}
}

func TestReplayRestoresTypeAndFloatStatus(t *testing.T) {
	srv := newSite()
	defer srv.Close()
	var got []Input
	if _, _, err := httpGet(t, recorder(&got), srv.URL+"/new"); err != nil {
		t.Fatal(err)
	}
	resp, err := replayOf(viaJSON(t, got), nil).Get(srv.URL + "/new")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/html" {
		t.Errorf("replay = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestReplayRefusesAnExchangeWithNoStatus(t *testing.T) {
	var missing []string
	c := replayOf([]Input{{Kind: "http", Key: "GET http://example.com/a", Meta: map[string]any{}}}, func(s string) { missing = append(missing, s) })
	if _, _, err := httpGet(t, c, "http://example.com/a"); !errors.Is(err, mod.ErrNotRecorded) || len(missing) != 1 {
		t.Errorf("err = %v, missing = %v", err, missing)
	}
}

func TestRecordingBodyCloseSemantics(t *testing.T) {
	srv := newSite()
	defer srv.Close()
	var got []Input
	resp, err := recorder(&got).Get(srv.URL + "/new")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	_ = resp.Body.Close()
	if len(got) != 1 || len(got[0].Body) != 0 {
		t.Errorf("close without read, twice = %+v, want one empty-bodied input", got)
	}
}

func TestKeyHidesPassword(t *testing.T) {
	srv := newSite()
	defer srv.Close()
	var got []Input
	u := "http://user:secret@" + srv.Listener.Addr().String() + "/new"
	if _, _, err := httpGet(t, recorder(&got), u); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "GET http://user:xxxxx@"+srv.Listener.Addr().String()+"/new" {
		t.Fatalf("key = %+v", got)
	}
	if _, _, err := httpGet(t, replayOf(got, nil), u); err != nil {
		t.Errorf("replay of a redacted key: %v", err)
	}
}

func TestTransportsConcurrent(t *testing.T) {
	srv := newSite()
	defer srv.Close()
	var n int
	rec := &http.Client{Transport: RecordingTransport(http.DefaultTransport, func(Input) { n++ })} // unlocked: the transport serialises
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = httpGet(t, rec, srv.URL+"/new")
		}()
	}
	wg.Wait()
	if n != 8 {
		t.Fatalf("recorded %d, want 8", n)
	}
	var in []Input
	for range 8 {
		in = append(in, Input{Kind: "http", Key: "GET " + srv.URL + "/new", Meta: map[string]any{"status": 200}, Body: []byte("x")})
	}
	rp := replayOf(in, nil)
	var served sync.Map
	for i := range 9 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, body, err := httpGet(t, rp, srv.URL+"/new")
			served.Store(i, err == nil && body == "x")
		}()
	}
	wg.Wait()
	ok := 0
	served.Range(func(_, v any) bool {
		if v.(bool) {
			ok++
		}
		return true
	})
	if ok != 8 {
		t.Errorf("%d answered, want exactly the 8 recorded", ok)
	}
}

// The fallback answers only what the recording's exchanges do not hold (or
// no longer hold), before anything is missing; a declined request is missing
// as ever.
func TestReplayAnswerFallback(t *testing.T) {
	rec := &Recording{Inputs: []Input{{Kind: "http", Key: "GET http://example.com/a", Meta: map[string]any{"status": 200.0, "type": "text/html"}, Body: []byte("recorded")}}}
	var asked, missing []string
	answer := func(req *http.Request) (Input, bool) {
		asked = append(asked, req.URL.Path)
		if req.URL.Path != "/b" && req.URL.Path != "/a" {
			return Input{}, false
		}
		return Input{Kind: "http", Meta: map[string]any{"status": 200.0, "type": "text/html"}, Body: []byte("answered")}, true
	}
	c := &http.Client{Transport: ReplayingTransportWith(rec, func(s string) { missing = append(missing, s) }, answer)}

	for _, tc := range []struct{ path, body string }{{"/a", "recorded"}, {"/b", "answered"}, {"/a", "answered"}} {
		if status, body, err := httpGet(t, c, "http://example.com"+tc.path); err != nil || status != 200 || body != tc.body {
			t.Errorf("GET %s = %d %q, %v; want %q", tc.path, status, body, err, tc.body)
		}
	}
	if _, _, err := httpGet(t, c, "http://example.com/c"); !errors.Is(err, mod.ErrNotRecorded) {
		t.Errorf("GET /c: err = %v, want not recorded", err)
	}
	// The recorded /a never asks; the second /a, past the recording, does.
	if want := []string{"/b", "/a", "/c"}; !slices.Equal(asked, want) {
		t.Errorf("answer asked for %v, want %v", asked, want)
	}
	if want := []string{"request http://example.com/c"}; !slices.Equal(missing, want) {
		t.Errorf("missing = %v, want %v", missing, want)
	}
}

// D176 (final Minor 3): the recorded Content-Type is the server's to
// fill, and it reaches traces.db and an agent's context, so it is capped at
// MaxType bytes, never splitting a character.
func TestRecordedTypeIsCapped(t *testing.T) {
	long := "text/html; charset=utf-8; junk=" + strings.Repeat("é", 200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", long)
		_, _ = io.WriteString(w, "<p>page</p>")
	}))
	defer srv.Close()
	var got []Input
	if _, _, err := httpGet(t, recorder(&got), srv.URL); err != nil {
		t.Fatal(err)
	}
	typ, _ := got[0].Meta["type"].(string)
	if len(typ) > MaxType || len(typ) < MaxType-1 || !utf8.ValidString(typ) || !strings.HasPrefix(long, typ) {
		t.Fatalf("type = %d bytes %q, want the header cut to %d bytes on a character boundary", len(typ), typ, MaxType)
	}
}

// D188: a cut keeps the charset the header names, which a replay's
// mod.ParsePage reads as the fetch did: one past the cut, or cut through, is
// recorded after the media type.
func TestRecordedTypeKeepsItsCharset(t *testing.T) {
	junk := "text/html; junk=" + strings.Repeat("é", 100)
	// A cut to "charset=iso-8859-1" or "utf-8" would name a charset the
	// fetch never read.
	ascii := "text/html; junk=" + strings.Repeat("a", 300)
	for _, tc := range []struct{ long, want string }{
		{junk + "; charset=windows-1250", "windows-1250"},
		{junk[:MaxType-len("; charset=windows-")] + "; charset=windows-1250", "windows-1250"},
		{ascii[:MaxType-len("; charset=iso-8859-1")] + "; charset=iso-8859-15x", ""},
		{ascii[:MaxType-len("; charset=utf-8")] + "; charset=utf-8x", ""},
	} {
		typ := capType(tc.long)
		if len(typ) > MaxType || !utf8.ValidString(typ) || !strings.HasPrefix(typ, "text/html") || mod.HeaderCharset(typ) != tc.want {
			t.Errorf("capType = %d bytes %q, want text/html with charset %q in at most %d bytes", len(typ), typ, tc.want, MaxType)
		}
	}
}

// excerptReason is the reason of the first excerpt note, "" when there is none.
func excerptReason(notes []mod.Note) string {
	for _, n := range notes {
		if n.Kind == mod.NoteExcerpt {
			return n.Reason
		}
	}
	return ""
}
