package mod

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

// D176: the recording and replay seams.

// countRT counts the requests that pass through to the guarded transport.
type countRT struct {
	n     *atomic.Int32
	inner http.RoundTripper
}

func (c countRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.inner.RoundTrip(r)
}

type recSelfhost struct{ url, marker, miss string }

type fakeRecorder struct {
	selfhost []recSelfhost
	shell    map[string][]byte
	shellIn  [][32]byte
	ingest   [][]byte
}

func (r *fakeRecorder) Selfhost(url, marker, miss string) {
	r.selfhost = append(r.selfhost, recSelfhost{url, marker, miss})
}
func (r *fakeRecorder) Shell(token string, in [32]byte, stdout []byte) {
	r.shellIn = append(r.shellIn, in)
	if r.shell == nil {
		r.shell = map[string][]byte{}
	}
	r.shell[token] = stdout
}
func (r *fakeRecorder) IngestStdout(stdout []byte) { r.ingest = append(r.ingest, stdout) }

type fakeTape struct {
	selfhost    map[string][2]string // url -> marker, miss
	shell       map[string][]byte
	ingest      []byte
	hasIngest   bool
	missing     []string
	unrecorded  []string
	shellInputs [][32]byte
}

func (t *fakeTape) Selfhost(url string) (string, string, bool) {
	m, ok := t.selfhost[url]
	return m[0], m[1], ok
}
func (t *fakeTape) Shell(token string, in [32]byte) ([]byte, bool) {
	t.shellInputs = append(t.shellInputs, in)
	o, ok := t.shell[token]
	return o, ok
}
func (t *fakeTape) IngestStdout() ([]byte, bool) { return t.ingest, t.hasIngest }
func (t *fakeTape) Missing(what string)          { t.missing = append(t.missing, what) }
func (t *fakeTape) Unrecorded(what string)       { t.unrecorded = append(t.unrecorded, what) }

func TestReadabilityUsesContextClient(t *testing.T) {
	allowPrivateForTest(t) // the loopback server; a regression fails at the guard, not on a real site
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	t.Cleanup(srv.Close)
	var hits atomic.Int32
	c := &http.Client{Transport: countRT{&hits, SafeTransport()}}
	ctx := WithHTTPClient(context.Background(), c)
	item := &RawItem{Content: "<p>teaser</p>", Link: srv.URL + "/post/1"}
	if err := Process(ctx, "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if hits.Load() != 1 || served.Load() != 1 {
		t.Errorf("context client saw %d requests, server %d, want 1 each", hits.Load(), served.Load())
	}
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("content not extracted through the context client: %q", item.Content)
	}
}

// D176: under a tape with no client set, no request can leave.
func TestTapeWithoutClientRefusesRequests(t *testing.T) {
	allowPrivateForTest(t)
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
	}))
	t.Cleanup(srv.Close)
	tape := &fakeTape{}
	ctx := WithTape(context.Background(), tape)
	_, _, err := fetchReadable(ctx, httpClientFrom(ctx, SafeClient()), srv.URL+"/p", 1<<20, "ua", nil)
	if err == nil || !strings.Contains(err.Error(), "not recorded: request "+srv.URL+"/p") {
		t.Fatalf("err = %v, want not recorded: request ...", err)
	}
	item := &RawItem{Content: "<p>t</p>", Link: srv.URL + "/p"}
	if err := Process(ctx, "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if served.Load() != 0 {
		t.Errorf("the server saw %d requests under a tape", served.Load())
	}
	if len(tape.missing) != 2 {
		t.Errorf("Missing = %v, want both requests reported", tape.missing)
	}
}

func TestSelfhostRecordsOutcomes(t *testing.T) {
	allowPrivateForTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/gone.jpg") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("BYTES"))
	}))
	t.Cleanup(srv.Close)
	rec := &fakeRecorder{}
	ctx := WithRecorder(WithCacheDir(context.Background(), t.TempDir()), rec)
	item := &RawItem{Content: `<img src="` + srv.URL + `/ok.jpg"><img src="` + srv.URL + `/gone.jpg">`}
	if err := Process(ctx, "#selfhost", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(rec.selfhost) != 2 {
		t.Fatalf("recorded %d outcomes, want 2: %+v", len(rec.selfhost), rec.selfhost)
	}
	var markers, misses int
	for _, o := range rec.selfhost {
		switch {
		case o.marker != "" && o.miss == "" && strings.HasPrefix(o.marker, "#") && strings.HasSuffix(o.url, "/ok.jpg"):
			markers++
		case o.marker == "" && o.miss == "HTTP 404" && strings.HasSuffix(o.url, "/gone.jpg"):
			misses++
		}
	}
	if markers != 1 || misses != 1 {
		t.Errorf("want one marker and one HTTP 404, got %+v", rec.selfhost)
	}
}

func TestSelfhostReplaysOutcomes(t *testing.T) {
	const a, b = "https://example.com/a.jpg", "https://example.com/b.png"
	marker := selfhostMarker(a, "/a.jpg")
	tape := &fakeTape{selfhost: map[string][2]string{a: {marker, ""}}}
	// No cache dir: a replay has none.
	ctx := WithTape(context.Background(), tape)
	item := &RawItem{Content: `<img src="` + a + `"><img src="` + b + `">`}
	if err := Process(ctx, "#selfhost", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, `src="`+marker+`"`) {
		t.Errorf("recorded URL not rewritten to %s: %s", marker, item.Content)
	}
	if !strings.Contains(item.Content, `src="`+b+`"`) {
		t.Errorf("unrecorded URL not kept: %s", item.Content)
	}
	if len(tape.unrecorded) != 1 || tape.unrecorded[0] != "selfhost "+b {
		t.Errorf("Unrecorded = %v, want one for %s", tape.unrecorded, b)
	}
}

// A recorded miss keeps the URL and recreates the note the live fetch wrote.
func TestSelfhostReplayKeepsRecordedMiss(t *testing.T) {
	const a = "https://example.com/a.jpg"
	tape := &fakeTape{selfhost: map[string][2]string{a: {"", "HTTP 404"}}}
	item := &RawItem{Content: `<img src="` + a + `">`}
	if err := Process(WithTape(context.Background(), tape), "#selfhost", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, a) || len(tape.unrecorded) != 0 {
		t.Errorf("a recorded miss must stay remote and silent: %s %v", item.Content, tape.unrecorded)
	}
	want := []Note{{Step: "#selfhost", Kind: NoteSelfhostKept, Reason: selfhostNote(map[string]int{"HTTP 404": 1})}}
	if !reflect.DeepEqual(item.Notes, want) {
		t.Errorf("notes = %v, want %v", item.Notes, want)
	}
}

func TestShellStepReplayed(t *testing.T) {
	item := &RawItem{GUID: 5, Title: "Original", Content: "c"}
	in, err := stdinHash(item)
	if err != nil {
		t.Fatal(err)
	}
	tape := &fakeTape{shell: map[string][]byte{"exit 7": []byte(`{"title":"Replayed"}`)}}
	// `exit 7` would fail the step if it ran.
	if err := Process(WithTape(context.Background(), tape), "exit 7", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if item.Title != "Replayed" {
		t.Errorf("title = %q, want the recorded stdout's", item.Title)
	}
	if len(tape.shellInputs) != 1 || tape.shellInputs[0] != in {
		t.Errorf("tape asked with %v, want the item's stdinHash", tape.shellInputs)
	}
}

func TestShellStepNotRecorded(t *testing.T) {
	item := &RawItem{Title: "Original"}
	tape := &fakeTape{}
	err := Process(WithTape(context.Background(), tape), "exit 7", item)
	if err == nil || err.Error() != "not recorded: shell step exit 7" {
		t.Fatalf("err = %v", err)
	}
	if len(tape.missing) != 1 || tape.missing[0] != "shell step exit 7" {
		t.Errorf("Missing = %v", tape.missing)
	}
}

func TestShellStepRecorded(t *testing.T) {
	rec := &fakeRecorder{}
	item := &RawItem{Title: "Original"}
	want, err := stdinHash(item) // before the decode changes the item
	if err != nil {
		t.Fatal(err)
	}
	if err := Process(WithRecorder(context.Background(), rec), `jq -c '.title = "M"'`, item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if got := string(rec.shell[`jq -c '.title = "M"'`]); !strings.Contains(got, `"title":"M"`) {
		t.Errorf("recorded stdout = %q", got)
	}
	if len(rec.shellIn) != 1 || rec.shellIn[0] != want {
		t.Errorf("recorded input hash %x, want stdinHash of the original item %x", rec.shellIn, want)
	}
}

// The hash is of the bytes the command reads: the step saves its stdin.
// stdinHash is the sha256 of exactly the JSON RunSubprocessJSON writes to a
// command's stdin for v, so a recording and a replay key a shell step by the
// same bytes.
func stdinHash(v any) ([32]byte, error) {
	buf, err := encodeStdin(v)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(buf.Bytes()), nil
}

func TestStdinHashIsTheWireBytes(t *testing.T) {
	f := filepath.Join(t.TempDir(), "stdin.json")
	rec := &fakeRecorder{}
	item := &RawItem{GUID: 3, Title: "A", Content: "<p>x & y</p>"}
	want, _ := stdinHash(item)
	if err := Process(WithRecorder(context.Background(), rec), "cat > '"+f+"'; echo '{}'", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	wire, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(wire); got != want || len(rec.shellIn) != 1 || rec.shellIn[0] != want {
		t.Errorf("hash of the bytes the command read %x, stdinHash %x, recorded %x", got, want, rec.shellIn)
	}
	b, _ := stdinHash(&RawItem{Title: "B"})
	a, _ := stdinHash(&RawItem{Title: "A"})
	if a == b {
		t.Error("hash is not content-sensitive")
	}
}
