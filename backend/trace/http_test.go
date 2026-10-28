package trace

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"drr/mod"
)

// D176: the transports record and answer HTTP exchanges.

func httpGet(t *testing.T, c *http.Client, url string) (int, string, error) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func newSite() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<p>hello</p>"))
	})
	mux.HandleFunc("/long", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("0123456789"))
	})
	return httptest.NewServer(mux)
}

func recorder(got *[]Input) *http.Client {
	return &http.Client{Transport: RecordingTransport(http.DefaultTransport, func(in Input) { *got = append(*got, in) })}
}

func TestRecordingTransport(t *testing.T) {
	srv := newSite()
	defer srv.Close()

	var got []Input
	if code, body, err := httpGet(t, recorder(&got), srv.URL+"/old"); err != nil || code != 200 || body != "<p>hello</p>" {
		t.Fatalf("get = %d %q %v", code, body, err)
	}
	if len(got) != 2 {
		t.Fatalf("inputs = %d, want one per hop", len(got))
	}
	if got[0].Kind != "http" || got[0].Key != "GET "+srv.URL+"/old" || got[0].Meta["location"] != "/new" || got[0].Meta["status"] != 301 {
		t.Errorf("hop 1 = %+v", got[0])
	}
	if got[1].Key != "GET "+srv.URL+"/new" || string(got[1].Body) != "<p>hello</p>" || got[1].Meta["type"] != "text/html" || got[1].Meta["status"] != 200 {
		t.Errorf("hop 2 = %+v", got[1])
	}

	// A refused dial: one input with the error and no body.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	got = nil
	if _, _, err := httpGet(t, recorder(&got), "http://"+addr+"/"); err == nil {
		t.Fatal("dial succeeded")
	}
	if len(got) != 1 || got[0].Meta["error"] == nil || len(got[0].Body) != 0 {
		t.Errorf("refused = %+v", got)
	}

	// A body read halfway records exactly the bytes read.
	got = nil
	resp, err := recorder(&got).Get(srv.URL + "/long")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(got) != 1 || string(got[0].Body) != "0123" {
		t.Errorf("half read = %+v", got)
	}
}

func TestRecordingTransportCutsPastMaxBody(t *testing.T) {
	old := MaxBody
	MaxBody = 5
	defer func() { MaxBody = old }()
	srv := newSite()
	defer srv.Close()
	var got []Input
	if _, body, _ := httpGet(t, recorder(&got), srv.URL+"/long"); body != "0123456789" {
		t.Errorf("caller body = %q, want it whole", body)
	}
	if len(got) != 1 || string(got[0].Body) != "01234" || got[0].Meta["cut"] != true {
		t.Errorf("recorded = %+v", got)
	}
}

func TestReplayingTransport(t *testing.T) {
	srv := newSite()
	defer srv.Close()
	rec := &Recording{}
	live := &http.Client{Transport: RecordingTransport(http.DefaultTransport, func(in Input) { rec.Inputs = append(rec.Inputs, in) })}
	paths := []string{"/old", "/new", "/old"}
	var want []string
	for _, p := range paths {
		code, body, err := httpGet(t, live, srv.URL+p)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, body+"|"+http.StatusText(code))
	}
	rec.Inputs = append(rec.Inputs, Input{Kind: "http", Key: "GET http://example.com/down", Meta: map[string]any{"error": "boom"}})

	var missing []string
	c := &http.Client{Transport: ReplayingTransportWith(rec, func(u string) { missing = append(missing, u) }, nil)}
	for i, p := range paths {
		code, body, err := httpGet(t, c, srv.URL+p)
		if err != nil {
			t.Fatal(err)
		}
		if got := body + "|" + http.StatusText(code); got != want[i] {
			t.Errorf("%s replay = %q, want %q", p, got, want[i])
		}
	}
	if _, _, err := httpGet(t, c, "http://example.com/down"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("recorded error = %v", err)
	}
	if _, _, err := httpGet(t, c, "http://example.com/other"); !errors.Is(err, mod.ErrNotRecorded) {
		t.Fatalf("err = %v, want mod.ErrNotRecorded", err)
	}
	if len(missing) != 1 || missing[0] != "request http://example.com/other" {
		t.Errorf("missing = %v", missing)
	}
	// Exhausted: another ask of a recorded URL is unrecorded too.
	if _, _, err := httpGet(t, c, srv.URL+"/new"); !errors.Is(err, mod.ErrNotRecorded) {
		t.Errorf("exhausted err = %v", err)
	}
}

// A redirect's Location can carry a password in its userinfo (recorder M8):
// the recording keeps the URL without it.
func TestRecordingRedactsLocation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://user:pw@example.com/x?t=1")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	var got []Input
	c := recorder(&got)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if code, _, err := httpGet(t, c, srv.URL); err != nil || code != 302 {
		t.Fatalf("get = %d %v", code, err)
	}
	loc, _ := got[0].Meta["location"].(string)
	if strings.Contains(loc, "pw") || !strings.Contains(loc, "example.com/x?t=1") {
		t.Fatalf("location = %q", loc)
	}
	// One that does not parse cannot be followed, so nothing of it is kept.
	if got := Redact("https://user:pw@[::1/x"); got != "" {
		t.Fatalf("unparsable location = %q", got)
	}
}
