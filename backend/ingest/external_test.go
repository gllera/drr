package ingest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/internal/jsonx"
	"drr/mod"
)

// requireSh skips a test on the rare platform without /bin/sh, since the
// external-fetcher path shells out unconditionally.
func requireSh(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh available")
	}
}

// emit writes payload to a temp file and returns a shell command that drains
// stdin (the request) and prints the file verbatim as the response — the
// canonical "ignore the request, return this Result" external fetcher.
func emit(t *testing.T, payload string) string {
	t.Helper()
	resp := filepath.Join(t.TempDir(), "resp.json")
	if err := os.WriteFile(resp, []byte(payload), 0644); err != nil {
		t.Fatalf("write resp: %v", err)
	}
	return "cat > /dev/null; cat " + resp
}

// TestExternalFetcherProtocol round-trips a request through a real shell
// pipeline. Confirms encode/decode of etag/last_modified, the uint32 GUID, and
// RFC3339 published parsing. Items on the wire are mod.RawItem records, so the
// external fetcher emits an already-hashed uint32 GUID.
func TestExternalFetcherProtocol(t *testing.T) {
	requireSh(t)

	guid := Hash("abc")
	payload := fmt.Sprintf(`{"etag":"e1","last_modified":"lm1","items":[{"guid":%d,"title":"T","content":"C","link":"https://x/1","published":"2024-03-01T12:00:00Z"}]}`, guid)

	got, err := Fetch(context.Background(), emit(t, payload), nil, nil, Request{URL: "https://x", MaxSize: 1024})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ETag != "e1" || got.LastModified != "lm1" {
		t.Errorf("etag/last_modified roundtrip lost: %+v", got)
	}
	if len(got.Items) != 1 {
		t.Fatalf("got %d items, want 1", len(got.Items))
	}
	if got.Items[0].GUID != guid {
		t.Errorf("GUID round-trip lost: got %d, want %d", got.Items[0].GUID, guid)
	}
	if got.Items[0].Published == nil || got.Items[0].Published.Unix() != 1709294400 {
		t.Errorf("Published = %v, want 2024-03-01T12:00:00Z", got.Items[0].Published)
	}
}

func TestExternalFetcherNotModified(t *testing.T) {
	requireSh(t)

	got, err := Fetch(context.Background(), emit(t, `{"not_modified":true,"etag":"e2"}`), nil, nil, Request{URL: "https://x", MaxSize: 1024})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !got.NotModified {
		t.Errorf("not_modified roundtrip lost")
	}
	if got.ETag != "e2" {
		t.Errorf("etag roundtrip lost: %q", got.ETag)
	}
}

// TestExternalFetcherRequestOnStdin proves the command receives the full
// Request as JSON on stdin — the half of the protocol the other tests skip by
// draining stdin to /dev/null.
func TestExternalFetcherRequestOnStdin(t *testing.T) {
	requireSh(t)

	reqFile := filepath.Join(t.TempDir(), "req.json")
	cmd := fmt.Sprintf("cat > %s; echo '{\"items\":[]}'", reqFile)
	want := Request{URL: "https://example.com/x", ETag: "e-tag", LastModified: "lm", MaxSize: 4096}

	if _, err := Fetch(context.Background(), cmd, nil, nil, want); err != nil {
		t.Fatalf("fetch: %v", err)
	}

	data, err := os.ReadFile(reqFile)
	if err != nil {
		t.Fatalf("read captured request: %v", err)
	}
	var got Request
	if err := jsonx.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode captured request: %v", err)
	}
	if got != want {
		t.Errorf("request on stdin = %+v, want %+v", got, want)
	}
}

// TestExternalFetcherEnvPassthrough proves SRR_* (and any other) environment
// variables reach the command, which is how an external fetcher receives
// credentials/config.
func TestExternalFetcherEnvPassthrough(t *testing.T) {
	requireSh(t)

	t.Setenv("SRR_TEST_TOKEN", "secret123")
	out := filepath.Join(t.TempDir(), "token.txt")
	cmd := fmt.Sprintf(`cat > /dev/null; printf '%%s' "$SRR_TEST_TOKEN" > %s; echo '{"items":[]}'`, out)

	if _, err := Fetch(context.Background(), cmd, nil, nil, Request{URL: "https://x"}); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(data) != "secret123" {
		t.Errorf("env not passed through: got %q, want %q", string(data), "secret123")
	}
}

// TestExternalFetcherSecretEnv proves a GRANTED secret scope (mod.SetSecrets +
// mod.WithSecretScopes on the fetch ctx) is merged into the external fetcher's
// environment AND overrides an ambient process-env var of the same name
// (secrets win) — while an ungranted ctx keeps the ambient value (SEC5
// containment).
func TestExternalFetcherSecretEnv(t *testing.T) {
	requireSh(t)

	t.Setenv("SRR_TEST_SECRET", "ambient") // ambient value the secret must beat
	t.Cleanup(func() { mod.SetSecrets(nil) })
	mod.SetSecrets(map[string]map[string]string{"tg": {"SRR_TEST_SECRET": "from-yaml"}})

	run := func(ctx context.Context) string {
		t.Helper()
		out := filepath.Join(t.TempDir(), "secret.txt")
		cmd := fmt.Sprintf(`cat > /dev/null; printf '%%s' "$SRR_TEST_SECRET" > %s; echo '{"items":[]}'`, out)
		if _, err := Fetch(ctx, cmd, nil, nil, Request{URL: "https://x"}); err != nil {
			t.Fatalf("fetch: %v", err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read secret: %v", err)
		}
		return string(data)
	}

	if got := run(mod.WithSecretScopes(context.Background(), []string{"tg"})); got != "from-yaml" {
		t.Errorf("granted secret not merged into command env: got %q, want %q", got, "from-yaml")
	}
	if got := run(context.Background()); got != "ambient" {
		t.Errorf("ungranted fetcher should see only the ambient value: got %q, want %q", got, "ambient")
	}
}

func TestExternalFetcherDatelessItem(t *testing.T) {
	requireSh(t)

	payload := fmt.Sprintf(`{"items":[{"guid":%d,"title":"T","content":"C","link":"https://x/1"}]}`, Hash("no-date"))
	got, err := Fetch(context.Background(), emit(t, payload), nil, nil, Request{URL: "https://x", MaxSize: 1024})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("got %d items, want 1", len(got.Items))
	}
	if got.Items[0].Published != nil {
		t.Errorf("dateless item Published = %v, want nil", *got.Items[0].Published)
	}
}

func TestExternalFetcherMultipleItemsOrdered(t *testing.T) {
	requireSh(t)

	payload := `{"items":[{"guid":1,"title":"a"},{"guid":2,"title":"b"},{"guid":3,"title":"c"}]}`
	got, err := Fetch(context.Background(), emit(t, payload), nil, nil, Request{URL: "https://x", MaxSize: 1024})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	want := []string{"a", "b", "c"}
	if len(got.Items) != len(want) {
		t.Fatalf("got %d items, want %d", len(got.Items), len(want))
	}
	for i, w := range want {
		if got.Items[i].Title != w {
			t.Errorf("item[%d].Title = %q, want %q (order not preserved)", i, got.Items[i].Title, w)
		}
	}
}

func TestExternalFetcherNonZeroExit(t *testing.T) {
	requireSh(t)

	_, err := Fetch(context.Background(), "cat > /dev/null; exit 3", nil, nil, Request{URL: "https://x"})
	if err == nil {
		t.Fatal("expected error on non-zero exit, got nil")
	}
}

func TestExternalFetcherEmptyOutput(t *testing.T) {
	requireSh(t)

	_, err := Fetch(context.Background(), "cat > /dev/null; true", nil, nil, Request{URL: "https://x"})
	if err == nil {
		t.Fatal("expected error on empty output, got nil")
	}
	if !strings.Contains(err.Error(), "no output") {
		t.Errorf("error = %v, want mention of 'no output'", err)
	}
}

func TestExternalFetcherGarbageOutput(t *testing.T) {
	requireSh(t)

	_, err := Fetch(context.Background(), "cat > /dev/null; echo not-json", nil, nil, Request{URL: "https://x"})
	if err == nil {
		t.Fatal("expected decode error on non-JSON output, got nil")
	}
}

// TestExternalFetcherContextCanceled confirms an already-canceled context
// aborts the subprocess instead of running it — the path graceful shutdown and
// per-fetch deadlines rely on.
func TestExternalFetcherContextCanceled(t *testing.T) {
	requireSh(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Fetch(ctx, "cat > /dev/null; cat", nil, nil, Request{URL: "https://x"})
	if err == nil {
		t.Fatal("expected error when context is canceled, got nil")
	}
}

// --- external working directory ---------------------------------------------
//
// The engine no longer owns asset upload: it only runs the command in the
// caller-provided Request.AssetDir (its working directory). Upload of the files
// the command downloads there is the caller's end-of-pipeline step, exercised
// in the main package (assets_test.go).

const assetTestURL = "https://example.com/feed"

// TestExternalFetcherRunsInProvidedDir confirms the command runs in the
// caller-provided Request.AssetDir — so it can read/write files with plain
// relative paths — and that the directory round-trips to the command as
// Request.asset_dir.
func TestExternalFetcherRunsInProvidedDir(t *testing.T) {
	requireSh(t)

	dir := t.TempDir()
	// The command writes the request to a relative path and touches a marker;
	// both land in its working directory, which must be AssetDir.
	cmd := `cat > req.json; : > marker.txt; echo '{"items":[]}'`

	_, err := Fetch(context.Background(), cmd, nil, nil, Request{URL: assetTestURL, AssetDir: dir})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}

	// Relative writes from the command landed in dir => it was the cwd.
	if _, err := os.Stat(filepath.Join(dir, "marker.txt")); err != nil {
		t.Errorf("command did not run in the provided dir: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "req.json"))
	if err != nil {
		t.Fatalf("read captured request: %v", err)
	}
	var got Request
	if err := jsonx.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if got.AssetDir != dir {
		t.Errorf("Request.asset_dir = %q, want %q", got.AssetDir, dir)
	}
}

// TestExternalFetcherNoAssetDir confirms that with no AssetDir set (preview,
// self-hosting disabled) the command receives an empty asset_dir and the engine
// leaves the calling process's working directory unchanged.
func TestExternalFetcherNoAssetDir(t *testing.T) {
	requireSh(t)

	reqOut := filepath.Join(t.TempDir(), "req.json")
	cmd := fmt.Sprintf(`cat > %s; echo '{"items":[]}'`, reqOut)

	if _, err := Fetch(context.Background(), cmd, nil, nil, Request{URL: assetTestURL}); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	data, err := os.ReadFile(reqOut)
	if err != nil {
		t.Fatalf("read captured request: %v", err)
	}
	var got Request
	if err := jsonx.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if got.AssetDir != "" {
		t.Errorf("asset_dir should be empty when unset, got %q", got.AssetDir)
	}
}

// D201: a command handed the asset dir owns the "#"-markers its
// items carry; without one (preview) nothing will upload, so none is adopted.
func TestExternalFetcherAdoptsMarkers(t *testing.T) {
	requireSh(t)
	cmd := emit(t, `{"items":[{"guid":1,"title":"t","content":"<p><img src=\"#/tg/1.jpg\"><a href=\"#fn1\">1</a></p>"},null]}`)

	res, err := Fetch(context.Background(), cmd, nil, nil, Request{URL: assetTestURL, AssetDir: t.TempDir()})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(res.Items))
	}
	if m := res.Items[0].Markers; len(m) != 2 || !m.Has("/tg/1.jpg") || !m.Has("fn1") {
		t.Errorf("Markers = %v, want /tg/1.jpg and fn1", m)
	}

	res, err = Fetch(context.Background(), cmd, nil, nil, Request{URL: assetTestURL})
	if err != nil {
		t.Fatalf("fetch without an asset dir: %v", err)
	}
	if m := res.Items[0].Markers; m != nil {
		t.Errorf("Markers without an asset dir = %v, want none", m)
	}
}

type ingestTape struct {
	stdout  []byte
	has     bool
	missing []string
}

func (t *ingestTape) Selfhost(string) (string, string, bool) { return "", "", false }
func (t *ingestTape) Shell(string, [32]byte) ([]byte, bool)  { return nil, false }
func (t *ingestTape) IngestStdout() ([]byte, bool)           { return t.stdout, t.has }
func (t *ingestTape) Missing(what string)                    { t.missing = append(t.missing, what) }
func (t *ingestTape) Unrecorded(string)                      {}

// TestIngestStdoutReplayed: D176. With a tape the recorded stdout is the
// fetcher's answer and no process runs (`exit 7` would fail if it did).
func TestIngestStdoutReplayed(t *testing.T) {
	tape := &ingestTape{stdout: []byte(`{"etag":"e9","items":[{"guid":1,"title":"T"}]}`), has: true}
	got, err := Fetch(mod.WithTape(context.Background(), tape), "exit 7", nil, nil, Request{URL: "https://example.com"})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got.ETag != "e9" || len(got.Items) != 1 {
		t.Errorf("got %+v", got)
	}

	none := &ingestTape{}
	_, err = Fetch(mod.WithTape(context.Background(), none), "exit 7", nil, nil, Request{URL: "https://example.com"})
	if err == nil || !strings.Contains(err.Error(), "not recorded: ingest command") || len(none.missing) != 1 {
		t.Errorf("unrecorded: err=%v missing=%v", err, none.missing)
	}
}

type ingestRec struct{ out [][]byte }

func (r *ingestRec) Selfhost(string, string, string) {}
func (r *ingestRec) Shell(string, [32]byte, []byte)  {}
func (r *ingestRec) IngestStdout(b []byte)           { r.out = append(r.out, b) }

func TestIngestStdoutRecorded(t *testing.T) {
	requireSh(t)
	rec := &ingestRec{}
	payload := `{"items":[]}`
	if _, err := Fetch(mod.WithRecorder(context.Background(), rec), emit(t, payload), nil, nil, Request{URL: "https://example.com"}); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(rec.out) != 1 || string(rec.out[0]) != payload {
		t.Errorf("recorded %q", rec.out)
	}
}
