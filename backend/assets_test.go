package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drr/engine"
	"drr/mod"
)

func tempStore(t *testing.T) *engine.Store {
	t.Helper()
	st, err := engine.Open(context.Background(), t.TempDir(), engine.Options{Mode: engine.Migrate})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func readKey(t *testing.T, st *engine.Store, key string) []byte {
	t.Helper()
	rc, err := st.AssetGet(context.Background(), key)
	if err != nil {
		t.Fatalf("get %q: %v", key, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return b
}

// writeCacheFile writes content to cacheDir/name (creating parents) for the
// UploadCacheRef tests, returning the cache dir's absolute path.
func writeCacheFile(t *testing.T, cacheDir, name, content string) {
	t.Helper()
	full := filepath.Join(cacheDir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write cache file: %v", err)
	}
}

// fakeProcess writes an executable shell script to a temp dir and returns its
// path (the asset-process command for newAssetFetcher). body is the script
// after the shebang; the cache file path arrives as "$1".
func fakeProcess(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "process.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write process script: %v", err)
	}
	return p
}

// procCounter returns a fakeProcess command that drops one uniquely-named file
// into a temp dir on every invocation, plus count() returning how many times it
// has run (the file count) — i.e. how many times asset-process was invoked.
func procCounter(t *testing.T) (proc string, count func() int) {
	t.Helper()
	countDir := t.TempDir()
	proc = fakeProcess(t, "mktemp '"+countDir+"/run.XXXXXX' >/dev/null\ncat \"$1\"")
	count = func() int {
		t.Helper()
		runs, err := os.ReadDir(countDir)
		if err != nil {
			t.Fatalf("read count dir: %v", err)
		}
		return len(runs)
	}
	return proc, count
}

const encodedBytes = "ENCODED-OUTPUT-BYTES"
const jpegBytes = "\xff\xd8\xff\xe0\x00\x10JFIF\x00original-jpeg"
const pdfBytes = "%PDF-1.4\n original pdf"

func TestUploadCacheRefRunsProcessBeforeUpload(t *testing.T) {
	be := tempStore(t)
	// The command ignores its input and emits fixed bytes — stands in for a transcoder.
	out := filepath.Join(t.TempDir(), "out.bin")
	if err := os.WriteFile(out, []byte(encodedBytes), 0o644); err != nil {
		t.Fatalf("write out: %v", err)
	}
	af := newAssetFetcher(be, 1024, fakeProcess(t, "cat '"+out+"'"))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}

	// Stored bytes are the ENCODER's output; the key is keyed on the SOURCE hash
	// and keeps the source extension.
	sum := sha256.Sum256([]byte(jpegBytes))
	if want := contentHashKey(".jpg", sum); key != want {
		t.Errorf("key = %q, want source-hash key %q", key, want)
	}
	if got := string(readKey(t, be, key)); got != encodedBytes {
		t.Errorf("stored body = %q, want encoded bytes %q", got, encodedBytes)
	}
}

// TestContentHashKeyExtensionAlwaysHarvestable guards that contentHashKey never
// mints a key whose extension the expiration harvest / `drr asset heal` grammar
// (engine.AssetKeyRe) rejects — otherwise the object leaks forever (never expired,
// un-healable). The extension comes from an attacker-influenced marker name
// (path.Ext) or an asset-peek report, so it can carry a hyphen, extra dot,
// space, query fragment, or non-ASCII.
func TestContentHashKeyExtensionAlwaysHarvestable(t *testing.T) {
	var sum [32]byte // all-zero hash → bare key "assets/00/0000000000000000"
	const bare = "assets/00/0000000000000000"

	// Grammar-valid extensions ride the key verbatim (still harvestable).
	for _, ext := range []string{".jpg", ".WEBP"} {
		key := contentHashKey(ext, sum)
		if !engine.AssetKeyRe.MatchString(key) {
			t.Errorf("contentHashKey(%q) = %q, not matched by engine.AssetKeyRe", ext, key)
		}
		if want := bare + ext; key != want {
			t.Errorf("contentHashKey(%q) = %q, want the extension kept: %q", ext, key, want)
		}
	}

	// Grammar-invalid extensions (hyphen, query fragment, embedded space, double
	// dot, non-ASCII) — and the empty extension — collapse to the bare key so the
	// object stays expirable / healable instead of leaking forever.
	for _, ext := range []string{"", ".h264-hi", ".php?x=1", ".jp g", ".tar.gz", ".naïve"} {
		key := contentHashKey(ext, sum)
		if !engine.AssetKeyRe.MatchString(key) {
			t.Errorf("contentHashKey(%q) = %q, not matched by engine.AssetKeyRe", ext, key)
		}
		if key != bare {
			t.Errorf("contentHashKey(%q) = %q, want collapse to bare key %q", ext, key, bare)
		}
	}
}

func TestUploadCacheRefSkipsProcessWhenSourceAlreadyUploaded(t *testing.T) {
	be := tempStore(t)
	// Pre-seed the store at the source-hash key with a sentinel.
	sum := sha256.Sum256([]byte(jpegBytes))
	key := contentHashKey(".jpg", sum)
	if err := be.AssetPut(context.Background(), key, strings.NewReader("ALREADY")); err != nil {
		t.Fatalf("seed store: %v", err)
	}

	// A command with a side effect: if it runs, it creates ran.
	ran := filepath.Join(t.TempDir(), "ran")
	af := newAssetFetcher(be, 1024, fakeProcess(t, "touch '"+ran+"'\ncat \"$1\""))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	got, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got != key {
		t.Errorf("key = %q, want %q", got, key)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Error("encoder ran even though the source was already uploaded")
	}
	if body := string(readKey(t, be, key)); body != "ALREADY" {
		t.Errorf("present key was re-uploaded: stored %q, want ALREADY", body)
	}
}

func TestUploadCacheRefProcessRunsForEveryFileType(t *testing.T) {
	be := tempStore(t)
	// A pass-through command with a side effect, on a non-media (PDF) file: the
	// command must still run (no media gate) and its output is stored verbatim.
	ran := filepath.Join(t.TempDir(), "ran")
	af := newAssetFetcher(be, 1024, fakeProcess(t, "touch '"+ran+"'\ncat \"$1\""))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "doc.pdf", pdfBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "doc.pdf")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("encoder was not run for a non-media file: %v", err)
	}
	if !strings.HasSuffix(key, ".pdf") {
		t.Errorf("key = %q, want source .pdf extension", key)
	}
	if got := string(readKey(t, be, key)); got != pdfBytes {
		t.Errorf("stored body = %q, want %q", got, pdfBytes)
	}
}

func TestUploadCacheRefProcessFailsSoftToOriginal(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, fakeProcess(t, "echo boom >&2\nexit 1"))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft, got error: %v", err)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (fail-soft)", got, jpegBytes)
	}
}

// D102: an asset-process failure still uploads the original
// (fail-soft), but under the key of the original's own type, never the one
// asset-peek predicted for the processed bytes: /assets/ serves the type the
// key's extension names. The bytes' signature names the type; the source
// extension stands where it agrees, or where the signature names nothing drr
// knows. A later run finds the original under that key and uploads nothing.
func TestUploadCacheRefProcessFailureKeysTheOriginalByItsOwnType(t *testing.T) {
	const (
		// An AVIF's ftyp box: a signature http.DetectContentType does not know.
		avifBytes = "\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf"
		// An empty ID3v2.4 tag: http.DetectContentType reads "ID3" as audio/mpeg,
		// whatever stream the tag is prefixed to.
		id3Tag   = "ID3\x04\x00\x00\x00\x00\x00\x00"
		id3AAC   = id3Tag + "\xff\xf1\x50\x80\x02\x1f\xfc" + "adts-aac-frame" // an ADTS header
		id3FLAC  = id3Tag + "fLaC\x00\x00\x00\x22" + "flac-stream"
		id3MP3   = id3Tag + "\xff\xfb\x90\x64" + "mpeg-audio-frame" // a layer III frame header
		bmpBytes = "BM\x3a\x00\x00\x00\x00\x00\x00\x00\x36\x00\x00\x00\x28\x00\x00\x00" + "bitmapinfoheader"
		bmText   = "BMW and Mercedes: the week in motoring\n" // "BM", and no BMP behind it
	)
	for _, tc := range []struct {
		name, file, bytes, wantExt string
		streamed, noPeek           bool
	}{
		{name: "named for its type", file: "photo.jpg", bytes: jpegBytes, wantExt: ".jpg"},
		{name: "named for its type, another spelling", file: "photo.jpeg", bytes: jpegBytes, wantExt: ".jpeg"},
		{name: "no extension", file: "photo", bytes: jpegBytes, wantExt: ".jpg"},
		{name: "misnamed", file: "photo.png", bytes: jpegBytes, wantExt: ".jpg"},
		{name: "streamed from disk", file: "photo", bytes: jpegBytes, wantExt: ".jpg", streamed: true},
		{name: "a signature drr does not know", file: "photo.avif", bytes: avifBytes, wantExt: ".avif"},
		{name: "an ID3 tag over MP3", file: "episode.mp3", bytes: id3MP3, wantExt: ".mp3"},
		{name: "an ID3 tag over AAC", file: "episode.aac", bytes: id3AAC, wantExt: ".aac"},
		{name: "an ID3 tag over AAC, no peek", file: "episode.aac", bytes: id3AAC, wantExt: ".aac", noPeek: true},
		{name: "an ID3 tag over FLAC", file: "track.flac", bytes: id3FLAC, wantExt: ".flac"},
		{name: "an ID3 tag over FLAC, no peek", file: "track.flac", bytes: id3FLAC, wantExt: ".flac", noPeek: true},
		{name: "an ID3 tag, no extension", file: "episode", bytes: id3MP3, wantExt: ".mp3"},
		{name: "an ID3 tag under a container's name", file: "episode.m4a", bytes: id3MP3, wantExt: ".mp3"},
		{name: "a BMP, no extension", file: "image", bytes: bmpBytes, wantExt: ".bmp"},
		{name: "text that starts like a BMP", file: "notes.txt", bytes: bmText, wantExt: ".txt"},
		{name: "text that starts like a BMP, no peek", file: "notes.txt", bytes: bmText, wantExt: ".txt", noPeek: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.streamed {
				shrinkAssetMemory(t, 4) // the payload is the file, re-read for the sniff
			}
			be := tempStore(t)
			var puts atomic.Int32
			put := func(ctx context.Context, key string, r io.Reader) error {
				puts.Add(1)
				return be.AssetPut(ctx, key, r)
			}
			fetcher := func() *assetFetcher { // one per run, as each cycle builds its own
				af := testAssetFetcherPut(be, put, 1024, fakeProcess(t, "echo boom >&2\nexit 1"), 1)
				if !tc.noPeek {
					af.peek = strings.Fields(fakePeek(t, `{"mimetype":"image/avif","extension":"avif","supported":true}`))
				}
				return af
			}
			cacheDir := t.TempDir()
			writeCacheFile(t, cacheDir, tc.file, tc.bytes)
			sum := sha256.Sum256([]byte(tc.bytes))
			want := contentHashKey(tc.wantExt, sum)

			key, err := fetcher().UploadCacheRef(context.Background(), cacheDir, tc.file)
			if err != nil {
				t.Fatalf("UploadCacheRef should fail soft, got error: %v", err)
			}
			if key != want {
				t.Fatalf("key = %q, want %q: the original under its own type", key, want)
			}
			if got := string(readKey(t, be, key)); got != tc.bytes {
				t.Errorf("stored body = %q, want the original %q", got, tc.bytes)
			}
			if predicted := contentHashKey(".avif", sum); predicted != key {
				if ok, err := be.AssetExists(context.Background(), predicted); err != nil || ok {
					t.Errorf("the peek's key %s exists = %v (%v), want nothing stored under it", predicted, ok, err)
				}
			}

			again, err := fetcher().UploadCacheRef(context.Background(), cacheDir, tc.file)
			if err != nil || again != want {
				t.Fatalf("next run = %q, %v; want %q", again, err, want)
			}
			if n := puts.Load(); n != 1 {
				t.Errorf("puts = %d, want 1: the next run finds the original already stored", n)
			}
		})
	}
}

// A process command that overruns procTimeout is killed and fails soft to the
// original bytes — proving the asset-process command IS bounded by procTimeout.
func TestUploadCacheRefProcessTimesOutViaAssetTimeout(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, fakeProcess(t, "exec sleep 5"))
	af.procTimeout = 30 * time.Millisecond // well under the 5s sleep

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft on timeout, got error: %v", err)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (process timed out)", got, jpegBytes)
	}
}

// A zero (unset/default) procTimeout means UNLIMITED: no deadline is applied, so
// even a command that far outruns the shared --cmd-timeout completes. Proves the
// default asset-process timeout is uncapped (media transcode can run arbitrarily
// long) — bounded only by run cancellation, not by any fallback timeout. Under the
// old wiring a zero procTimeout fell back to --cmd-timeout and this would have
// been killed and failed soft to the original.
func TestUploadCacheRefProcessTimeoutUnlimited(t *testing.T) {
	be := tempStore(t)
	out := filepath.Join(t.TempDir(), "out.bin")
	if err := os.WriteFile(out, []byte(encodedBytes), 0o644); err != nil {
		t.Fatalf("write out: %v", err)
	}
	// Sleeps far longer than the tiny shared cmd-timeout set below.
	af := newAssetFetcher(be, 1024, fakeProcess(t, "sleep 0.2\ncat '"+out+"'"))
	af.procTimeout = 0 // unlimited — the default

	orig := mod.CmdTimeout
	mod.CmdTimeout = 20 * time.Millisecond // shrink the SHARED bound below the sleep
	defer func() { mod.CmdTimeout = orig }()

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got := string(readKey(t, be, key)); got != encodedBytes {
		t.Errorf("stored body = %q, want encoded %q (unlimited procTimeout must not fall back to cmd-timeout)", got, encodedBytes)
	}
}

// asset-peek is bounded by --asset-process-timeout (procTimeout), NOT the shared
// --cmd-timeout: with a tiny cmd-timeout and the default unlimited procTimeout, a
// slow peek still completes and its extension is applied. Proves --cmd-timeout no
// longer affects asset processing (neither peek nor process).
func TestUploadCacheRefPeekUnaffectedByCmdTimeout(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "") // no asset-process
	af.peek = strings.Fields(fakeProcess(t, "sleep 0.2\nprintf '{\"mimetype\":\"image/webp\",\"extension\":\"webp\",\"supported\":true}'") + " {input}")
	af.procTimeout = 0 // unlimited — the default

	orig := mod.CmdTimeout
	mod.CmdTimeout = 20 * time.Millisecond // shrink the SHARED bound below the peek sleep
	defer func() { mod.CmdTimeout = orig }()

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	// The slow peek outran --cmd-timeout but must still have applied: the key takes
	// the peek's .webp extension, not the source .jpg (which would signal fail-soft).
	sum := sha256.Sum256([]byte(jpegBytes))
	if want := contentHashKey(".webp", sum); key != want {
		t.Errorf("key = %q, want peek-extension key %q (peek must not be bound by --cmd-timeout)", key, want)
	}
}

func TestUploadCacheRefProcessSubstitutesInputToken(t *testing.T) {
	be := tempStore(t)
	// The script echoes its FIRST positional arg. With {input} substituted in
	// place the cache path lands at $1; if the path were instead appended (the
	// no-token fallback) $1 would be the literal "{input}".
	af := newAssetFetcher(be, 1024, fakeProcess(t, `printf 'GOT:%s' "$1"`)+" {input}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)
	full := filepath.Join(cacheDir, "photo.jpg")

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got, want := string(readKey(t, be, key)), "GOT:"+full; got != want {
		t.Errorf("stored body = %q, want %q ({input} not substituted in place)", got, want)
	}
}

func TestUploadCacheRefProcessSubstitutesInputTokenWithinArg(t *testing.T) {
	be := tempStore(t)
	// {input} inside a larger arg (--in=<path>) must be replaced per-field, not
	// only when it is the whole arg. The script strips the flag prefix and cats
	// the file, prefixed so a fail-soft fallback (which would upload the original
	// jpeg bytes) is distinguishable from a real run.
	af := newAssetFetcher(be, 1024, fakeProcess(t, "f=\"${1#--in=}\"\nprintf 'OK'\ncat \"$f\"")+" --in={input}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got, want := string(readKey(t, be, key)), "OK"+jpegBytes; got != want {
		t.Errorf("stored body = %q, want %q ({input} not substituted within --in=)", got, want)
	}
}

func TestUploadCacheRefProcessOutputWritesFileBytes(t *testing.T) {
	be := tempStore(t)
	// {output} mode: the command writes the processed bytes to the output file
	// and prints metadata JSON to stdout. The stored bytes must come from the
	// FILE, not stdout.
	body := "printf 'PROCESSED' > \"$2\"\nprintf '{\"mimetype\":\"image/webp\",\"extension\":\"webp\"}'"
	af := newAssetFetcher(be, 1024, fakeProcess(t, body)+" {input} {output}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got := string(readKey(t, be, key)); got != "PROCESSED" {
		t.Errorf("stored body = %q, want the output-file bytes %q", got, "PROCESSED")
	}
}

func TestUploadCacheRefProcessOutputEmptyFileFailsSoft(t *testing.T) {
	cap := tempStore(t)
	// Prints JSON but never writes the output file → empty output → fail-soft.
	af := newAssetFetcher(cap, 1024, fakeProcess(t, "printf '{\"mimetype\":\"image/webp\"}'")+" {input} {output}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft, got error: %v", err)
	}
	if got := string(readKey(t, cap, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (fail-soft)", got, jpegBytes)
	}
}

func TestUploadCacheRefProcessOutputBadJSONFailsSoft(t *testing.T) {
	be := tempStore(t)
	// Writes the output file but emits non-JSON on stdout → metadata parse fails
	// → fail-soft to the original.
	af := newAssetFetcher(be, 1024, fakeProcess(t, "printf 'DATA' > \"$2\"\nprintf 'not json'")+" {input} {output}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft, got error: %v", err)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (fail-soft)", got, jpegBytes)
	}
}

func TestUploadCacheRefPeekSetsKeyExtension(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "") // no asset-process
	af.peek = strings.Fields(fakeProcess(t, `printf '{"mimetype":"image/webp","extension":"webp","supported":true}'`) + " {input}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	// Key keeps the SOURCE hash but takes the PEEK extension.
	sum := sha256.Sum256([]byte(jpegBytes))
	if want := contentHashKey(".webp", sum); key != want {
		t.Errorf("key = %q, want peek-extension key %q", key, want)
	}
	// /assets/ serves the key as its extension names (spec §3.6).
	if ct := assetContentType(key); ct != "image/webp" {
		t.Errorf("served as %q, want image/webp (the peek extension)", ct)
	}
}

func TestUploadCacheRefPeekUnsupportedHostsOriginalSkipsProcess(t *testing.T) {
	cap := tempStore(t)
	ran := filepath.Join(t.TempDir(), "ran")
	af := newAssetFetcher(cap, 1024, fakeProcess(t, "touch '"+ran+"'\ncat \"$1\""))
	af.peek = strings.Fields(fakeProcess(t, `printf '{"mimetype":"image/svg+xml","extension":"svg","supported":false}'`) + " {input}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Error("asset-process ran for an unsupported asset")
	}
	sum := sha256.Sum256([]byte(jpegBytes))
	if want := contentHashKey(".svg", sum); key != want {
		t.Errorf("key = %q, want peek-extension key %q", key, want)
	}
	if got := string(readKey(t, cap, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (unsupported)", got, jpegBytes)
	}
}

func TestUploadCacheRefPeekFailSoftUsesSourceExtension(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	af.peek = strings.Fields(fakeProcess(t, "echo boom >&2\nexit 1") + " {input}") // peek fails

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	sum := sha256.Sum256([]byte(jpegBytes))
	if want := contentHashKey(".jpg", sum); key != want {
		t.Errorf("key = %q, want SOURCE-extension key %q (peek fail-soft)", key, want)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want %q", got, jpegBytes)
	}
}

func TestUploadCacheRefStoresUnderContentHashKey(t *testing.T) {
	const body = "IMAGEBYTES"
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "sub/photo.jpg", body)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "sub/photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}

	sum := sha256.Sum256([]byte(body))
	if want := contentHashKey(".jpg", sum); key != want {
		t.Errorf("key = %q, want content-hash key %q", key, want)
	}
	if !strings.HasPrefix(key, "assets/") || !strings.HasSuffix(key, ".jpg") {
		t.Errorf("unexpected key shape: %q", key)
	}
	if got := string(readKey(t, be, key)); got != body {
		t.Errorf("stored body = %q, want %q", got, body)
	}
}

func TestUploadCacheRefSkipsWhenAlreadyPresent(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "p.jpg", "ORIGINAL")

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "p.jpg")
	if err != nil {
		t.Fatalf("first UploadCacheRef: %v", err)
	}

	// Overwrite the stored object with a sentinel; a second call must find the
	// key present and skip the re-upload, leaving the sentinel intact.
	if err := be.AssetPut(context.Background(), key, strings.NewReader("SENTINEL")); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	key2, err := af.UploadCacheRef(context.Background(), cacheDir, "p.jpg")
	if err != nil {
		t.Fatalf("second UploadCacheRef: %v", err)
	}
	if key2 != key {
		t.Errorf("key not stable across runs: %q vs %q", key2, key)
	}
	if got := string(readKey(t, be, key)); got != "SENTINEL" {
		t.Errorf("present key was re-uploaded: stored %q, want SENTINEL", got)
	}
}

func TestUploadCacheRefRejectsTraversal(t *testing.T) {
	parent := t.TempDir()
	cacheDir := filepath.Join(parent, "cache")
	if err := os.Mkdir(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	// A real file outside the cache dir, referenced via "..".
	if err := os.WriteFile(filepath.Join(parent, "outside.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	af := newAssetFetcher(tempStore(t), 1024, "")
	if _, err := af.UploadCacheRef(context.Background(), cacheDir, "../outside.jpg"); err == nil {
		t.Fatal("expected traversal rejection, got nil")
	}
}

func TestUploadCacheRefRejectsSymlink(t *testing.T) {
	parent := t.TempDir()
	cacheDir := filepath.Join(parent, "cache")
	if err := os.Mkdir(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	target := filepath.Join(parent, "secret.jpg")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(cacheDir, "link.jpg")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	af := newAssetFetcher(tempStore(t), 1024, "")
	if _, err := af.UploadCacheRef(context.Background(), cacheDir, "link.jpg"); err == nil {
		t.Fatal("expected symlink rejection, got nil")
	}
}

// An oversize SOURCE is no longer rejected at upload — the cap moved to download
// (#selfhost / external ingest). The cache file is trusted and stored as-is.
func TestUploadCacheRefStoresOversizeSourceUnchecked(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1, "") // 1 KB cap, but no source check anymore
	cacheDir := t.TempDir()
	big := strings.Repeat("x", 4096)
	writeCacheFile(t, cacheDir, "big.jpg", big)
	key, err := af.UploadCacheRef(context.Background(), cacheDir, "big.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should not size-check the source, got: %v", err)
	}
	if got := string(readKey(t, be, key)); got != big {
		t.Errorf("stored body len = %d, want the full %d-byte source", len(got), len(big))
	}
}

// The asset-process OUTPUT is generated at upload (not download-bounded), so a
// fail-soft size guard remains: an over-cap transcode output uploads the original.
func TestUploadCacheRefProcessOutputOversizeFailsSoft(t *testing.T) {
	be := tempStore(t)
	// {output} mode: write a 4 KB result + valid metadata. With a 1 KB cap the
	// output exceeds it, so checkProcOutput fails soft and the original is stored.
	body := `head -c 4096 /dev/zero > "$2"` + "\n" +
		`printf '{"mimetype":"image/webp","extension":"webp"}'`
	af := newAssetFetcher(be, 1, fakeProcess(t, body)+" {input} {output}") // 1 KB cap
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)
	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft on oversize output, got: %v", err)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (oversize output fails soft)", got, jpegBytes)
	}
}

// The stdout-mode asset-process output is generated at upload too (not
// download-bounded), so the same fail-soft cap as the {output} path applies: an
// over-cap stdout result uploads the original. (Regression: the cap check was
// only restored to the {output} branch; webify writes to stdout.)
func TestUploadCacheRefProcessStdoutOversizeFailsSoft(t *testing.T) {
	be := tempStore(t)
	// stdout mode (no {output} token): emit 4 KB to stdout. With a 1 KB cap the
	// output exceeds it, so runProcess fails soft and the original is stored.
	af := newAssetFetcher(be, 1, fakeProcess(t, `head -c 4096 /dev/zero`)) // 1 KB cap
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)
	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft on oversize stdout output, got: %v", err)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (oversize stdout output fails soft)", got, jpegBytes)
	}
}

func TestUploadCacheRefMissingFile(t *testing.T) {
	af := newAssetFetcher(tempStore(t), 1024, "")
	if _, err := af.UploadCacheRef(context.Background(), t.TempDir(), "nope.jpg"); err == nil {
		t.Fatal("expected error for missing file, got nil")
	}
}

// failMidWritePut is an asset put that fails after draining writeOK bytes,
// simulating a mid-stream crash or I/O error. It writes nothing, so the
// existence check still reads the real store untouched.
func failMidWritePut(writeOK int64) func(context.Context, string, io.Reader) error {
	return func(_ context.Context, _ string, r io.Reader) error {
		buf := make([]byte, writeOK)
		io.ReadFull(r, buf) //nolint:errcheck // we intentionally discard the partial read
		return errMidWrite
	}
}

var errMidWrite = io.ErrUnexpectedEOF

// TestUploadCacheRefNoPartialFileOnAssetPutFailure is the B6 regression test:
// a mid-upload failure must leave no partial object at the immutable
// content-hash key.  With AssetPut the write goes to a .tmp file; on failure
// the tmp is abandoned and the final key is never created, so the next
// existence check returns "not found" rather than truncated bytes.
func TestUploadCacheRefNoPartialFileOnAssetPutFailure(t *testing.T) {
	inner := tempStore(t)
	af := newAssetFetcher(inner, 1024, "")
	af.put = failMidWritePut(4) // fail after 4 bytes
	cacheDir := t.TempDir()
	// Content longer than writeOK so the mid-stream failure fires.
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	_, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err == nil {
		t.Fatal("expected upload error, got nil")
	}

	// The immutable key must NOT exist — not even partially.
	sum := sha256.Sum256([]byte(jpegBytes))
	key := contentHashKey(".jpg", sum)
	rc, getErr := getOptional(context.Background(), inner, key)
	if getErr != nil {
		t.Fatalf("Get after failed upload: %v", getErr)
	}
	if rc != nil {
		rc.Close()
		t.Errorf("partial object found at immutable key %q after failed upload; AssetPut should prevent this", key)
	}
}

// TestUploadCacheRefMemoizesWithinRun verifies the within-run memo: a marker
// reused in one fetch short-circuits the repeat before the asset-peek subprocess
// (and the store existence round-trip it precedes), so peek runs exactly once for
// the same source bytes.
func TestUploadCacheRefMemoizesWithinRun(t *testing.T) {
	cap := tempStore(t)
	af := newAssetFetcher(cap, 1024, "") // no asset-process; peek alone
	runs := filepath.Join(t.TempDir(), "peekruns")
	af.peek = strings.Fields(fakeProcess(t,
		`printf x >> '`+runs+`'; printf '{"mimetype":"image/webp","extension":"webp","supported":true}'`) + " {input}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	k1, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("first UploadCacheRef: %v", err)
	}
	k2, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("second UploadCacheRef: %v", err)
	}
	if k1 != k2 {
		t.Errorf("keys differ across the same-bytes references: %q vs %q", k1, k2)
	}
	if b, _ := os.ReadFile(runs); len(b) != 1 {
		t.Errorf("asset-peek ran %d times, want 1 (within-run memo should skip the repeat)", len(b))
	}
}

// Processed outputs are staged under <cache-dir>/_processed/, not the OS temp
// dir: big transcodes can't fill a tmpfs /tmp, and a crash-leaked output sits
// inside the swept cache tree, reclaimed by the post-cycle age sweep. A
// successful upload still removes the staging file immediately.
func TestUploadCacheRefProcessOutputStagedUnderCacheDir(t *testing.T) {
	be := tempStore(t)
	cacheDir := t.TempDir()
	rec := filepath.Join(t.TempDir(), "outpath")
	body := "printf '%s' \"$2\" > " + rec + "\nprintf 'PROCESSED' > \"$2\"\nprintf '{\"mimetype\":\"image/webp\",\"extension\":\"webp\"}'"
	af := newAssetFetcher(be, 1024, fakeProcess(t, body)+" {input} {output}")
	af.procDir = filepath.Join(cacheDir, "_processed")

	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)
	if _, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg"); err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	got, err := os.ReadFile(rec)
	if err != nil {
		t.Fatalf("read recorded output path: %v", err)
	}
	if !strings.HasPrefix(string(got), af.procDir+string(filepath.Separator)) {
		t.Errorf("output staged at %q, want under %q", got, af.procDir)
	}
	ents, err := os.ReadDir(af.procDir)
	if err != nil {
		t.Fatalf("read _processed: %v", err)
	}
	if len(ents) != 0 {
		t.Errorf("staging file not cleaned after successful upload: %v", ents)
	}
}

// fakePeek returns an asset-peek command printing the given JSON.
func fakePeek(t *testing.T, jsonOut string) string {
	t.Helper()
	return fakeProcess(t, "printf '%s' '"+jsonOut+"'")
}

// A peek that cannot identify a file AT ALL (no mimetype, no extension,
// unsupported) on a source claiming a media extension means the bytes are
// corrupt, not merely exotic — publishing them verbatim is the chron-437 bug.
// UploadCacheRef must refuse with errCorruptAsset and store nothing.
// TestUploadCacheRefCorruptMediaMemoized guards that the corrupt-media verdict is
// remembered for the run: a corrupt asset referenced by several articles re-runs
// the (expensive) asset-peek subprocess only once, not once per reference.
func TestUploadCacheRefCorruptMediaMemoized(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	countDir := t.TempDir()
	af.peek = strings.Fields(fakeProcess(t, "mktemp '"+countDir+"/run.XXXXXX' >/dev/null\nprintf '%s' '{\"mimetype\":\"application/octet-stream\",\"extension\":\"\",\"supported\":false}'"))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "clip.mp4", "NOT-A-REAL-MP4")

	for i := range 2 {
		if _, err := af.UploadCacheRef(context.Background(), cacheDir, "clip.mp4"); !errors.Is(err, errCorruptAsset) {
			t.Fatalf("call %d: err = %v, want errCorruptAsset", i, err)
		}
	}
	if runs, _ := os.ReadDir(countDir); len(runs) != 1 {
		t.Errorf("asset-peek ran %d times for a corrupt asset referenced twice, want 1 (memoized)", len(runs))
	}
}

func TestUploadCacheRefCorruptMediaDeclined(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	af.peek = strings.Fields(fakePeek(t, `{"mimetype":"application/octet-stream","extension":"","supported":false}`))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "clip.mp4", "NOT-A-REAL-MP4")

	_, err := af.UploadCacheRef(context.Background(), cacheDir, "clip.mp4")
	if !errors.Is(err, errCorruptAsset) {
		t.Fatalf("err = %v, want errCorruptAsset", err)
	}
	sum := sha256.Sum256([]byte("NOT-A-REAL-MP4"))
	if rc, err := getOptional(context.Background(), be, contentHashKey(".mp4", sum)); err != nil {
		t.Fatalf("Get: %v", err)
	} else if rc != nil {
		rc.Close()
		t.Error("corrupt asset was stored anyway")
	}
	if got := af.corrupt.Load(); got != 1 {
		t.Errorf("corrupt counter = %d, want 1", got)
	}
}

// The same unidentifiable peek on a NON-media source (a document) keeps the
// host-as-is contract: drr cannot judge a .bin/.pdf by refusing to parse it
// as media.
func TestUploadCacheRefUnidentifiedDocumentStillHosted(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	af.peek = strings.Fields(fakePeek(t, `{"mimetype":"application/octet-stream","extension":"","supported":false}`))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "doc.pdf", pdfBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "doc.pdf")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got := string(readKey(t, be, key)); got != pdfBytes {
		t.Errorf("stored body = %q, want original", got)
	}
}

// supported=false WITH an identification (a real but untranscodable format)
// keeps the host-as-is contract — only the unidentifiable case is corrupt.
func TestUploadCacheRefIdentifiedUnsupportedMediaStillHosted(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	af.peek = strings.Fields(fakePeek(t, `{"mimetype":"video/quicktime","extension":"mov","supported":false}`))

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "clip.mp4", "REAL-BUT-EXOTIC")

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "clip.mp4")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got := string(readKey(t, be, key)); got != "REAL-BUT-EXOTIC" {
		t.Errorf("stored body = %q, want original", got)
	}
}

// Peek/process command failures are counted per run so runFetch can surface a
// systemic cause (missing binary, broken PATH) as one cycle-level warning.
func TestProcFailedCounterOnBrokenCommands(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "/nonexistent-process-cmd")
	af.peek = []string{"/nonexistent-peek-cmd"}

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "pic.jpg", jpegBytes)

	if _, err := af.UploadCacheRef(context.Background(), cacheDir, "pic.jpg"); err != nil {
		t.Fatalf("UploadCacheRef must fail soft to the original: %v", err)
	}
	if got := af.procFailed.Load(); got != 2 {
		t.Errorf("procFailed = %d, want 2 (peek + process both failed)", got)
	}
}

// A Stat of 0 is a present, empty object, never absence. Seed a ZERO-byte
// object at the content-hash key and confirm UploadCacheRef dedups on it:
// same key, no asset-process run, no re-upload, the object untouched.
func TestUploadCacheRefDedupsOnAZeroByteObject(t *testing.T) {
	be := tempStore(t)
	sum := sha256.Sum256([]byte(jpegBytes))
	key := contentHashKey(".jpg", sum)
	if err := be.AssetPut(context.Background(), key, strings.NewReader("")); err != nil {
		t.Fatalf("seed zero-byte object: %v", err)
	}

	ran := filepath.Join(t.TempDir(), "ran")
	af := newAssetFetcher(be, 1024, fakeProcess(t, "touch '"+ran+"'\ncat \"$1\""))
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	got, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got != key {
		t.Errorf("key = %q, want %q", got, key)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Error("asset-process ran despite the dedup hit")
	}
	if body := string(readKey(t, be, key)); body != "" {
		t.Errorf("zero-byte object overwritten: stored %q, want empty (dedup, no re-upload)", body)
	}
}

// runPeek fail-soft on invalid JSON: a peek that EXITS 0 but prints non-JSON
// stdout falls back to the source extension and treats the asset as supported —
// distinct from the peek-command-error branch (TestUploadCacheRefPeekFailSoftUsesSourceExtension).
func TestUploadCacheRefPeekInvalidJSONFailsSoft(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, "")
	af.peek = strings.Fields(fakeProcess(t, "printf 'totally not json'") + " {input}")

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft on invalid peek JSON, got: %v", err)
	}
	sum := sha256.Sum256([]byte(jpegBytes))
	if want := contentHashKey(".jpg", sum); key != want {
		t.Errorf("key = %q, want SOURCE-extension key %q (invalid peek JSON → fail-soft)", key, want)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q", got, jpegBytes)
	}
	if got := af.procFailed.Load(); got != 1 {
		t.Errorf("procFailed = %d, want 1 (peek JSON parse failed)", got)
	}
}

// runProcess STDOUT-mode empty-output fail-soft: a process with NO {output}
// token that exits 0 but prints nothing uploads the ORIGINAL unchanged (this is
// the webify production path — it writes to stdout). Distinct from the {output}
// empty-file branch (TestUploadCacheRefProcessOutputEmptyFileFailsSoft).
func TestUploadCacheRefProcessStdoutEmptyFailsSoft(t *testing.T) {
	be := tempStore(t)
	af := newAssetFetcher(be, 1024, fakeProcess(t, "exit 0")) // no {output}, no stdout

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef should fail soft on empty stdout, got: %v", err)
	}
	if got := string(readKey(t, be, key)); got != jpegBytes {
		t.Errorf("stored body = %q, want original %q (empty stdout → fail-soft)", got, jpegBytes)
	}
	if got := af.procFailed.Load(); got != 1 {
		t.Errorf("procFailed = %d, want 1 (empty process output)", got)
	}
}

// A non-missing error from the existence-probe Stat must abort with a "check
// asset" error — never a silent upload that races the real object.
func TestUploadCacheRefStatProbeErrorAborts(t *testing.T) {
	st := tempStore(t)
	af := newAssetFetcher(st, 1024, "")
	af.put = func(_ context.Context, key string, _ io.Reader) error {
		t.Errorf("asset %q was uploaded despite the Stat probe error", key)
		return nil
	}
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	// A regular file where the key's shard directory belongs makes the probe's
	// stat fail with ENOTDIR: neither presence nor fs.ErrNotExist.
	sum := sha256.Sum256([]byte(jpegBytes))
	shard := filepath.Join(st.Dir(), filepath.Dir(contentHashKey(".jpg", sum)))
	if err := os.WriteFile(shard, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err == nil {
		t.Fatal("expected an error from the existence-probe Stat, got nil")
	}
	if errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "check asset") {
		t.Errorf("err = %v, want a non-absence error mentioning 'check asset'", err)
	}
}

// An empty localname is not an asset marker at all → errNotAsset (the caller
// declines the reference, leaving the value untouched, rather than failing the feed).
func TestUploadCacheRefEmptyLocalnameIsNotAsset(t *testing.T) {
	af := newAssetFetcher(tempStore(t), 1024, "")
	if _, err := af.UploadCacheRef(context.Background(), t.TempDir(), ""); !errors.Is(err, errNotAsset) {
		t.Fatalf("err = %v, want errNotAsset for an empty localname", err)
	}
}

// A PNG signature + IHDR head: a few bytes that are not a real image.
const pngBytes = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"

// shrinkAssetMemory lowers the in-memory ceiling for one test, so the
// stream-from-disk path is exercised on a handful of bytes instead of a
// megabyte of fixture.
func shrinkAssetMemory(t *testing.T, max int64) {
	t.Helper()
	prev := assetInMemoryMax
	assetInMemoryMax = max
	t.Cleanup(func() { assetInMemoryMax = prev })
}

// A source at or below the ceiling is hashed and KEPT: the one read that hashes
// it is also the upload body.
func TestHashSourceKeepsSmallSourceInMemory(t *testing.T) {
	dir := t.TempDir()
	writeCacheFile(t, dir, "photo.jpg", jpegBytes)
	full := filepath.Join(dir, "photo.jpg")

	p, sum, err := hashSource(full, "photo.jpg", int64(len(jpegBytes)))
	if err != nil {
		t.Fatalf("hashSource: %v", err)
	}
	if p.path != "" {
		t.Errorf("path = %q, want the payload held in memory", p.path)
	}
	if string(p.data) != jpegBytes {
		t.Errorf("payload = %q, want the whole %d-byte source", p.data, len(jpegBytes))
	}
	if want := sha256.Sum256([]byte(jpegBytes)); sum != want {
		t.Error("hash differs from sha256 of the source bytes")
	}
}

// Above the ceiling the bytes are dropped and the payload is the PATH — that is
// the whole point of the change: peak heap stops scaling with the asset.
func TestHashSourceStreamsLargeSourceFromDisk(t *testing.T) {
	shrinkAssetMemory(t, 8)
	dir := t.TempDir()
	writeCacheFile(t, dir, "clip.mp4", jpegBytes)
	full := filepath.Join(dir, "clip.mp4")

	p, sum, err := hashSource(full, "clip.mp4", int64(len(jpegBytes)))
	if err != nil {
		t.Fatalf("hashSource: %v", err)
	}
	if p.path != full || p.data != nil {
		t.Errorf("payload = (%q, %d bytes held), want the path alone", p.path, len(p.data))
	}
	if want := sha256.Sum256([]byte(jpegBytes)); sum != want {
		t.Error("streaming hash differs from sha256 of the source bytes")
	}
}

// A file that GREW past the ceiling between the stat and the read leaves a
// prefix in the capture buffer. A prefix must never be published as the whole
// object at an immutable content-hash key — the payload falls back to the path,
// and the hash still covers every byte read.
func TestHashSourcePrefixNeverPassesAsWholePayload(t *testing.T) {
	shrinkAssetMemory(t, 8)
	dir := t.TempDir()
	writeCacheFile(t, dir, "photo.jpg", jpegBytes)
	full := filepath.Join(dir, "photo.jpg")

	// A stat size UNDER the ceiling asks for the capture; the file is bigger.
	p, sum, err := hashSource(full, "photo.jpg", 4)
	if err != nil {
		t.Fatalf("hashSource: %v", err)
	}
	if p.path != full || p.data != nil {
		t.Errorf("payload = (%q, %d bytes held), want the path (the capture is only a prefix)", p.path, len(p.data))
	}
	if want := sha256.Sum256([]byte(jpegBytes)); sum != want {
		t.Error("hash covers only the captured prefix, want every byte read")
	}
}

// End to end: an over-ceiling source is streamed from disk to the store, byte
// for byte, under the same content-hash key.
func TestUploadCacheRefStreamsOversizeSourceFromDisk(t *testing.T) {
	shrinkAssetMemory(t, 8)
	cap := tempStore(t)
	af := newAssetFetcher(cap, 1024, "")
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "shot.png", pngBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "shot.png")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	sum := sha256.Sum256([]byte(pngBytes))
	if want := contentHashKey(".png", sum); key != want {
		t.Errorf("key = %q, want %q", key, want)
	}
	if got := string(readKey(t, cap, key)); got != pngBytes {
		t.Errorf("stored body = %q, want the streamed source verbatim", got)
	}
}

// {output} mode uploads FROM the staging file (never slurped): the stored bytes
// come from it, and it is removed only after the upload has read it.
func TestUploadCacheRefProcessOutputStreamsFromStagingFile(t *testing.T) {
	be := tempStore(t)
	const processed = "PROCESSED-OUTPUT-FILE-BYTES"
	body := "printf '" + processed + "' > \"$2\"\nprintf '{\"mimetype\":\"image/webp\",\"extension\":\"webp\"}'"
	af := newAssetFetcher(be, 1024, fakeProcess(t, body)+" {input} {output}")
	cacheDir := t.TempDir()
	af.procDir = filepath.Join(cacheDir, "_processed")
	writeCacheFile(t, cacheDir, "photo.jpg", jpegBytes)

	key, err := af.UploadCacheRef(context.Background(), cacheDir, "photo.jpg")
	if err != nil {
		t.Fatalf("UploadCacheRef: %v", err)
	}
	if got := string(readKey(t, be, key)); got != processed {
		t.Errorf("stored body = %q, want the staging file's bytes %q", got, processed)
	}
	ents, err := os.ReadDir(af.procDir)
	if err != nil {
		t.Fatalf("read _processed: %v", err)
	}
	if len(ents) != 0 {
		t.Errorf("staging file survived the upload: %v", ents)
	}
}
