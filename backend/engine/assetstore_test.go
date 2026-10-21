package engine

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// Valid asset keys (AssetKeyRe): two keys sharing one shard directory.
const (
	keyA = "assets/ab/0123456789abcdef.txt"
	keyB = "assets/ab/fedcba9876543210.txt"
)

func setupLocalStore(t *testing.T) (*Store, string) {
	t.Helper()
	st := openT(t, Options{})
	return st, st.Dir()
}

func readAllClose(t *testing.T, rc io.ReadCloser) string {
	t.Helper()
	if rc == nil {
		return ""
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return string(data)
}

// The asset methods join a key onto the data dir as a path, verbatim. The old
// asset store once parsed the dir as a URL, so a name holding a %-escape (x%41)
// wrote under another directory (xA) than the one the engine opens, and a '#'
// cut the name short. Engine.Open now refuses those bytes outright (a file:
// URI is spliced from the dir), so the join is exercised on a bare Store.
func TestAssetPutTakesTheDirVerbatim(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"x%41", "xA", "y#z", "y"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"x%41", "y#z"} {
		st := &Store{dir: filepath.Join(root, name)}
		if err := st.AssetPut(ctx, keyA, strings.NewReader(name)); err != nil {
			t.Fatalf("AssetPut under %q: %v", name, err)
		}
		got, err := os.ReadFile(filepath.Join(root, name, "assets", "ab", "0123456789abcdef.txt"))
		if err != nil || string(got) != name {
			t.Errorf("the object for %q is not under %q: (%q, %v)", name, name, got, err)
		}
	}
	for _, other := range []string{"xA", "y"} {
		if _, err := os.Stat(filepath.Join(root, other, "assets")); !os.IsNotExist(err) {
			t.Errorf("a write landed under %q (err=%v), want nothing there", other, err)
		}
	}
}

// An invalid key is an error on every method, never a join (assetPath).
func TestAssetMethodsRefuseInvalidKeys(t *testing.T) {
	st, _ := setupLocalStore(t)
	for _, key := range []string{"drr.db", "assets/../drr.db", "atomic.txt", "assets/ab/k.txt"} {
		if _, err := st.AssetGet(ctx, key); err == nil {
			t.Errorf("AssetGet(%q) = nil error, want refusal", key)
		}
		if _, err := st.AssetStat(ctx, key); err == nil {
			t.Errorf("AssetStat(%q) = nil error, want refusal", key)
		}
		if err := st.AssetPut(ctx, key, strings.NewReader("x")); err == nil {
			t.Errorf("AssetPut(%q) = nil error, want refusal", key)
		}
		if _, _, err := st.AssetStatOptional(ctx, key); err == nil {
			t.Errorf("AssetStatOptional(%q) = nil error, want refusal", key)
		}
	}
}

func TestAssetPutCreatesSubdirectories(t *testing.T) {
	b, dir := setupLocalStore(t)
	if err := b.AssetPut(ctx, keyA, strings.NewReader("data")); err != nil {
		t.Fatalf("AssetPut: %v", err)
	}
	rc, err := b.AssetGet(ctx, keyA)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got := readAllClose(t, rc); got != "data" {
		t.Errorf("content = %q, want %q", got, "data")
	}
	if _, err := os.Stat(filepath.Join(dir, "assets", "ab")); err != nil {
		t.Errorf("the shard directory was not created: %v", err)
	}
}

func TestAssetPutNoTempFileRemains(t *testing.T) {
	b, dir := setupLocalStore(t)
	if err := b.AssetPut(ctx, keyA, strings.NewReader("content")); err != nil {
		t.Fatalf("AssetPut: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, keyA+".tmp.*")); len(matches) != 0 {
		t.Errorf("temp file(s) remain after AssetPut: %v", matches)
	}
	rc, _ := b.AssetGet(ctx, keyA)
	if got := readAllClose(t, rc); got != "content" {
		t.Errorf("content = %q, want %q", got, "content")
	}
}

// A failed AssetPut (here a failing reader) must not leave the
// uniqueTempName(<key>) staging file behind: otherwise a recurring failure (a
// full disk hit every serve --interval cycle) accumulates orphans.
func TestAssetPutFailureRemovesTempFile(t *testing.T) {
	b, dir := setupLocalStore(t)
	wantErr := errors.New("injected read failure")
	if err := b.AssetPut(ctx, keyA, iotest.ErrReader(wantErr)); err == nil {
		t.Fatal("AssetPut with a failing reader should return an error")
	}
	// uniqueTempName appends .tmp.<pid>.<counter>, so glob rather than a fixed name.
	matches, _ := filepath.Glob(filepath.Join(dir, keyA+".tmp.*"))
	if len(matches) != 0 {
		t.Errorf("temp file(s) leaked after failed AssetPut: %v", matches)
	}
	if _, err := os.Stat(filepath.Join(dir, keyA)); !os.IsNotExist(err) {
		t.Error("destination file should not exist after a failed AssetPut")
	}
}

// AssetPut sweeps uniqueTempName leftovers a hard-killed predecessor stranded
// in the target's directory (its rename never ran, and the per-process unique
// name means nothing would ever overwrite them): stale ones (older than
// tempSweepMaxAge) are removed, while a fresh one, potentially another live
// writer's in-flight staging file, is kept by the age gate.
func TestAssetPutSweepsStaleTempLeftovers(t *testing.T) {
	b, dir := setupLocalStore(t)
	stale := filepath.Join(dir, "assets", "ab", "0123456789abcdef.webp.tmp.99999.1")
	fresh := filepath.Join(dir, "assets", "ab", "0123456789abcdef.txt.tmp.99999.2")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{stale, fresh} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-tempSweepMaxAge - time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	// A write to a DIFFERENT key in the same directory triggers the sweep:
	// leftovers heal on any sibling write, not only a rewrite of their own key.
	if err := b.AssetPut(ctx, keyB, strings.NewReader("content")); err != nil {
		t.Fatalf("AssetPut: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale temp leftover survived the sweep (err=%v), want removed", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh temp file swept (err=%v), want kept by the age gate", err)
	}
}

// The sweep's age gate must compare two readings of ONE clock. staleTemp
// takes the filesystem's own "now" (the caller's just-created staging file's
// mtime, read from the same directory listing) because a data dir on an NFS
// or SMB mount is stamped by the server's clock, which may differ arbitrarily
// from this host's, and asset uploads run concurrently inside a single
// process, so two live staging files in one directory need no second writer.
// A server clock running >24h behind would otherwise make every in-flight
// temp look ancient and get it deleted mid-write.
func TestStaleTempUsesOneClock(t *testing.T) {
	now := time.Now()
	if staleTemp(now.Add(-time.Minute), now) {
		t.Error("a fresh temp is stale; want kept")
	}
	if !staleTemp(now.Add(-tempSweepMaxAge-time.Minute), now) {
		t.Error("an aged temp is not stale; want swept")
	}
	// The filesystem's clock reads 48h behind this host's: a temp created
	// "now" by its reckoning must not look 48h old.
	skewed := now.Add(-48 * time.Hour)
	if staleTemp(skewed, skewed) {
		t.Error("clock skew made an in-flight temp look stale; want kept")
	}
	// Unknown age must never mean "delete": a zero mtime, or a reference and
	// a leftover both stamped with the Unix epoch.
	if staleTemp(time.Time{}, now) {
		t.Error("a zero mtime was swept; want kept")
	}
	epoch := time.Unix(0, 0)
	if staleTemp(epoch, epoch) {
		t.Error("an epoch mtime measured against an epoch reference was swept; want kept")
	}
}

// staleTemp comparing one clock is only half the fix: the sweep must actually
// SUPPLY the filesystem's clock, i.e. its own just-created staging file's
// mtime, rather than time.Now(). Both readings are host-now in the AssetPut
// tests above, so those pass either way. Here the filesystem's clock reads
// 48h AHEAD of this host's: a leftover stamped at host-now is then 48h old by
// its reckoning and must be swept, which only happens if the reference came
// from the own-temp entry. (The per-put shard sweep, beside D78's store-wide
// one: both judge age by staleTemp.)
func TestSweepTempLeftoversTakesNowFromOwnTemp(t *testing.T) {
	dir := t.TempDir()
	own := "k.webp.tmp.99999.1"
	leftover := filepath.Join(dir, "k.webp.tmp.11111.7")
	for _, f := range []string{filepath.Join(dir, own), leftover} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ahead := time.Now().Add(48 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, own), ahead, ahead); err != nil {
		t.Fatal(err)
	}

	sweepTempLeftovers(dir, own)

	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Errorf("leftover survived (err=%v); the sweep measured age against this host's clock, not the own-temp mtime", err)
	}
	if _, err := os.Stat(filepath.Join(dir, own)); err != nil {
		t.Errorf("the caller's own staging file was swept (err=%v); it must always be skipped", err)
	}
}

// No reference, no judgement: if our own staging file is missing from the
// listing there is no filesystem-clock reading to age anything against, so
// the sweep must delete nothing, never fall back to this host's clock (the
// per-put shard sweep, beside D78's store-wide one).
func TestSweepTempLeftoversWithoutOwnTempDeletesNothing(t *testing.T) {
	dir := t.TempDir()
	leftover := filepath.Join(dir, "k.webp.tmp.11111.7")
	if err := os.WriteFile(leftover, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-tempSweepMaxAge - time.Hour)
	if err := os.Chtimes(leftover, old, old); err != nil {
		t.Fatal(err)
	}

	sweepTempLeftovers(dir, "k.webp.tmp.99999.1") // never created

	if _, err := os.Stat(leftover); err != nil {
		t.Errorf("an ancient leftover was swept with no reference mtime (err=%v); want no judgement", err)
	}
	// An unreadable directory is janitor work that must stay silent, never
	// panic or fail the AssetPut that triggered it.
	sweepTempLeftovers(filepath.Join(dir, "no-such-dir"), "k.webp.tmp.99999.1")
}

// isTempLeftover must match exactly the uniqueTempName grammar
// (<base>.tmp.<pid>.<n>) so the sweep can never touch a file that merely
// contains ".tmp.".
func TestIsTempLeftover(t *testing.T) {
	for name, want := range map[string]bool{
		"k.webp.tmp.123.4":      true,
		"frontend.js.tmp.1.999": true,
		"k.webp.tmp":            false,
		"k.webp.tmp.123":        false,
		"k.webp.tmp.12a.3":      false,
		"k.webp.tmp..3":         false,
		"k.webp.tmp.3.":         false,
		"notes.tmp.backup":      false,
		"k.webp":                false,
	} {
		if got := isTempLeftover(name); got != want {
			t.Errorf("isTempLeftover(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestMissingKeyContract pins the ONE missing-key contract: absence is
// errors.Is(err, fs.ErrNotExist) from Get and Stat, and a PRESENT object is
// never reported as absent, INCLUDING a zero-byte one. `Stat == 0` used to be
// an absence test, and on an empty object it answered "gone" about a file
// that was right there.
func TestMissingKeyContract(t *testing.T) {
	b, _ := setupLocalStore(t)
	const missing = "assets/ab/00000000000000ff.txt"

	rc, err := b.AssetGet(ctx, missing)
	if rc != nil {
		rc.Close()
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Get(missing) err = %v, want errors.Is(err, fs.ErrNotExist)", err)
	}
	if err != nil && !strings.Contains(err.Error(), "00000000000000ff") {
		t.Errorf("Get(missing) err = %v, want it to name the key", err)
	}
	if _, err := b.AssetStat(ctx, missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat(missing) err = %v, want errors.Is(err, fs.ErrNotExist)", err)
	}
	if size, exists, err := b.AssetStatOptional(ctx, missing); err != nil || exists || size != 0 {
		t.Errorf("StatOptional(missing) = (%d, %v, %v), want (0, false, nil)", size, exists, err)
	}

	for _, tc := range []struct{ name, key, body string }{
		{"nonempty", "assets/cd/1111111111111111.txt", "12345"},
		{"zero-byte", "assets/cd/2222222222222222.txt", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := b.AssetPut(ctx, tc.key, strings.NewReader(tc.body)); err != nil {
				t.Fatalf("AssetPut: %v", err)
			}
			rc, err := b.AssetGet(ctx, tc.key)
			if err != nil {
				t.Fatalf("Get(present) = %v, want nil", err)
			}
			rc.Close()
			if n, err := b.AssetStat(ctx, tc.key); err != nil || n != int64(len(tc.body)) {
				t.Errorf("Stat(present) = (%d, %v), want (%d, nil)", n, err, len(tc.body))
			}
			if ok, err := b.AssetExists(ctx, tc.key); err != nil || !ok {
				t.Errorf("Exists(present) = (%v, %v), want (true, nil)", ok, err)
			}
		})
	}
}

// A Stat error that is not absence proves nothing: StatOptional must hand it
// back, never report "absent". A data dir path under a regular file fails
// with ENOTDIR, which is not fs.ErrNotExist.
func TestStatOptionalPassesOtherErrorsThrough(t *testing.T) {
	b, dir := setupLocalStore(t)
	// engine.Open created assets/ empty: swap it for a regular file.
	if err := os.Remove(filepath.Join(dir, "assets")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	size, exists, err := b.AssetStatOptional(ctx, keyA)
	if err == nil || errors.Is(err, fs.ErrNotExist) || exists || size != 0 {
		t.Errorf("StatOptional under a regular file = (%d, %v, %v), want (0, false, a non-absence error)", size, exists, err)
	}
}

// leftoverAt plants a staging file named name in assets/<shard>/, aged.
func leftoverAt(t *testing.T, dir, shard, name string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, "assets", shard, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

// The sweep is store-wide (D78): a leftover in a shard that receives no upload
// goes too, a young one (a live writer in another process) stays and is listed.
func TestSweepTempLeftoversRemovesStaleAcrossShards(t *testing.T) {
	s := openT(t, Options{})
	a := leftoverAt(t, s.Dir(), "df", "df1fc9a9e3edc324.mp4.tmp.780692.247", 30*time.Hour)
	b := leftoverAt(t, s.Dir(), "93", "93f7057b795e9c70.mp4.tmp.780692.248", 48*time.Hour)
	y := leftoverAt(t, s.Dir(), "aa", "aa00000000000000.mp4.tmp.1.2", time.Hour)
	removed, young, err := s.SweepTempLeftovers(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(removed)
	if want := []string{"assets/93/93f7057b795e9c70.mp4.tmp.780692.248", "assets/df/df1fc9a9e3edc324.mp4.tmp.780692.247"}; !slices.Equal(removed, want) {
		t.Errorf("removed = %q, want %q", removed, want)
	}
	if want := []string{"assets/aa/aa00000000000000.mp4.tmp.1.2"}; !slices.Equal(young, want) {
		t.Errorf("young = %q, want %q", young, want)
	}
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still present", p)
		}
	}
	if _, err := os.Stat(y); err != nil {
		t.Errorf("young leftover removed: %v", err)
	}
}

// The store-wide sweep (D78) removes only the `<key>.tmp.<pid>.<n>` shape.
func TestSweepTempLeftoversIgnoresLookalikes(t *testing.T) {
	s := openT(t, Options{})
	var keep []string
	for _, n := range []string{"foo.tmp.bak", "x.tmp.12.y", "bb00000000000000.mp4"} {
		keep = append(keep, leftoverAt(t, s.Dir(), "bb", n, 72*time.Hour))
	}
	removed, young, err := s.SweepTempLeftovers(time.Now())
	if err != nil || len(removed) != 0 || len(young) != 0 {
		t.Fatalf("Sweep = %q, %q, %v, want nothing", removed, young, err)
	}
	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was touched: %v", p, err)
		}
	}
}

// The store-wide sweep (D78) of a store with no assets/ yet is a quiet no-op.
func TestSweepTempLeftoversWithoutAssetsDir(t *testing.T) {
	s := openT(t, Options{})
	removed, young, err := s.SweepTempLeftovers(time.Now())
	if err != nil || removed != nil || young != nil {
		t.Fatalf("Sweep = %q, %q, %v, want a quiet no-op", removed, young, err)
	}
}
