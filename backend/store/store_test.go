package store

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

var ctx = context.Background()

func setupLocalStore(t *testing.T) (Backend, string) {
	t.Helper()
	dir := t.TempDir()
	b, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	return b, dir
}

func TestLocalRmNonExistent(t *testing.T) {
	b, _ := setupLocalStore(t)
	if err := b.Rm(ctx, "nonexistent.txt"); err != nil {
		t.Errorf("Rm(nonexistent) = %v, want nil", err)
	}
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

func TestLocalPutCreatesSubdirectories(t *testing.T) {
	b, dir := setupLocalStore(t)

	if err := b.Put(ctx, "sub/dir/file.txt", strings.NewReader("data"), true); err != nil {
		t.Fatalf("Put: %v", err)
	}
	rc, err := b.Get(ctx, "sub/dir/file.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got := readAllClose(t, rc); got != "data" {
		t.Errorf("content = %q, want %q", got, "data")
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "dir")); os.IsNotExist(err) {
		t.Error("subdirectories should have been auto-created")
	}
}

func TestLocalPutExclusiveCreateReturnsError(t *testing.T) {
	b, _ := setupLocalStore(t)

	if err := b.Put(ctx, "file.txt", strings.NewReader("first"), false); err != nil {
		t.Fatalf("Put(first): %v", err)
	}
	if err := b.Put(ctx, "file.txt", strings.NewReader("second"), false); err == nil {
		t.Error("Put(ignoreExisting=false) on existing file should fail")
	}
}

func TestLocalAtomicPutNoTempFileRemains(t *testing.T) {
	b, dir := setupLocalStore(t)

	if err := b.AtomicPut(ctx, "atomic.txt", strings.NewReader("content"), ObjectMeta{}); err != nil {
		t.Fatalf("AtomicPut: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "atomic.txt.tmp")); !os.IsNotExist(err) {
		t.Error("temp file should not remain after AtomicPut")
	}
	rc, _ := b.Get(ctx, "atomic.txt")
	if got := readAllClose(t, rc); got != "content" {
		t.Errorf("content = %q, want %q", got, "content")
	}
}

// TestLocalAtomicPutFailureRemovesTempFile mirrors the SFTP backend's cleanup
// guarantee: a failed AtomicPut (here a failing reader) must not leave the
// uniqueTempName(<key>) staging file behind — otherwise a recurring failure
// (e.g. a full disk hit every serve --interval cycle) accumulates orphans.
func TestLocalAtomicPutFailureRemovesTempFile(t *testing.T) {
	b, dir := setupLocalStore(t)
	wantErr := errors.New("injected read failure")
	if err := b.AtomicPut(ctx, "atomic.txt", iotest.ErrReader(wantErr), ObjectMeta{}); err == nil {
		t.Fatal("AtomicPut with a failing reader should return an error")
	}
	// uniqueTempName appends .tmp.<pid>.<counter>, so glob rather than a fixed name.
	matches, _ := filepath.Glob(filepath.Join(dir, "atomic.txt.tmp.*"))
	if len(matches) != 0 {
		t.Errorf("temp file(s) leaked after failed AtomicPut: %v", matches)
	}
	if _, err := os.Stat(filepath.Join(dir, "atomic.txt")); !os.IsNotExist(err) {
		t.Error("destination file should not exist after a failed AtomicPut")
	}
}

// AtomicPut sweeps uniqueTempName leftovers a hard-killed predecessor stranded
// in the target's directory (its rename never ran, and the per-process unique
// name means nothing would ever overwrite or GC them): stale ones (older than
// tempSweepMaxAge) are removed, while a fresh one — potentially another live
// writer's in-flight staging file — is kept by the age gate.
func TestLocalAtomicPutSweepsStaleTempLeftovers(t *testing.T) {
	b, dir := setupLocalStore(t)
	stale := filepath.Join(dir, "db.gz.tmp.99999.1")
	fresh := filepath.Join(dir, "db.gz.tmp.99999.2")
	for _, f := range []string{stale, fresh} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-tempSweepMaxAge - time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	// A write to a DIFFERENT key in the same directory triggers the sweep —
	// leftovers heal on any sibling write, not only a rewrite of their own key.
	if err := b.AtomicPut(ctx, "other.txt", strings.NewReader("content"), ObjectMeta{}); err != nil {
		t.Fatalf("AtomicPut: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale temp leftover survived the sweep (err=%v), want removed", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh temp file swept (err=%v), want kept by the age gate", err)
	}
}

// The sweep's age gate must compare two readings of ONE clock. staleTemp takes
// the store's own "now" — the caller's just-created staging file's mtime, read
// from the same directory listing — precisely because an NFS-mounted local
// store or an SFTP server can stamp mtimes from a clock that differs
// arbitrarily from this host's, and asset uploads run concurrently inside a
// single process, so two live staging files in one directory need no second
// writer at all. A store clock running >24h behind us would otherwise make
// every in-flight temp look ancient and get it deleted mid-write.
func TestStaleTempUsesOneClock(t *testing.T) {
	now := time.Now()
	if staleTemp(now.Add(-time.Minute), now) {
		t.Error("a fresh temp is stale; want kept")
	}
	if !staleTemp(now.Add(-tempSweepMaxAge-time.Minute), now) {
		t.Error("an aged temp is not stale; want swept")
	}
	// The store's clock reads 48h behind this host's: a temp created "now" by
	// the store's reckoning must not look 48h old.
	skewed := now.Add(-48 * time.Hour)
	if staleTemp(skewed, skewed) {
		t.Error("clock skew made an in-flight temp look stale; want kept")
	}
	// Unknown age must never mean "delete". Note pkg/sftp reports a missing
	// mtime as the Unix EPOCH, not Go's zero time, so IsZero does not catch it
	// — what saves us is that such a server stamps the reference file the same
	// way, making the difference 0. Both encodings are pinned here.
	if staleTemp(time.Time{}, now) {
		t.Error("a zero mtime was swept; want kept")
	}
	epoch := time.Unix(0, 0)
	if staleTemp(epoch, epoch) {
		t.Error("an epoch mtime measured against an epoch reference was swept; want kept")
	}
}

// staleTemp comparing one clock is only half the fix: the sweep must actually
// SUPPLY the store's clock, i.e. its own just-created staging file's mtime,
// rather than time.Now(). Both readings are host-now in the AtomicPut tests
// above, so those pass either way. Here the store's clock reads 48h AHEAD of
// this host's: a leftover stamped at host-now is then 48h old by the store's
// reckoning and must be swept — which only happens if the reference came from
// the own-temp entry.
func TestSweepTempLeftoversTakesNowFromOwnTemp(t *testing.T) {
	dir := t.TempDir()
	own := "db.gz.tmp.99999.1"
	leftover := filepath.Join(dir, "db.gz.tmp.11111.7")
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
		t.Errorf("leftover survived (err=%v); the sweep measured age against this host's clock, not the store's own-temp mtime", err)
	}
	if _, err := os.Stat(filepath.Join(dir, own)); err != nil {
		t.Errorf("the caller's own staging file was swept (err=%v); it must always be skipped", err)
	}
}

// No reference, no judgement: if our own staging file is missing from the
// listing there is no store-clock reading to age anything against, so the sweep
// must delete nothing — never fall back to this host's clock.
func TestSweepTempLeftoversWithoutOwnTempDeletesNothing(t *testing.T) {
	dir := t.TempDir()
	leftover := filepath.Join(dir, "db.gz.tmp.11111.7")
	if err := os.WriteFile(leftover, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-tempSweepMaxAge - time.Hour)
	if err := os.Chtimes(leftover, old, old); err != nil {
		t.Fatal(err)
	}

	sweepTempLeftovers(dir, "db.gz.tmp.99999.1") // never created

	if _, err := os.Stat(leftover); err != nil {
		t.Errorf("an ancient leftover was swept with no reference mtime (err=%v); want no judgement", err)
	}
	// An unreadable directory is janitor work that must stay silent, never panic
	// or fail the AtomicPut that triggered it.
	sweepTempLeftovers(filepath.Join(dir, "no-such-dir"), "db.gz.tmp.99999.1")
}

// isTempLeftover must match exactly the uniqueTempName grammar
// (<base>.tmp.<pid>.<n>) so the sweep can never touch a user file that merely
// contains ".tmp.".
func TestIsTempLeftover(t *testing.T) {
	for name, want := range map[string]bool{
		"db.gz.tmp.123.4":       true,
		"frontend.js.tmp.1.999": true,
		"db.gz.tmp":             false,
		"db.gz.tmp.123":         false,
		"db.gz.tmp.12a.3":       false,
		"db.gz.tmp..3":          false,
		"db.gz.tmp.3.":          false,
		"notes.tmp.backup":      false,
		"db.gz":                 false,
	} {
		if got := isTempLeftover(name); got != want {
			t.Errorf("isTempLeftover(%q) = %v, want %v", name, got, want)
		}
	}
}

// backendFixtures returns one live instance of every backend, so a contract
// test states a rule ONCE. drr keeps only the local filesystem backend (spec
// §2.5); the table shape stays so the contract reads the same as it did when
// four backends answered for it.
func backendFixtures(t *testing.T) map[string]Backend {
	t.Helper()
	local, _ := setupLocalStore(t)
	return map[string]Backend{"local": local}
}

// TestBackendMissingKeyConformance pins the ONE missing-key contract across
// every backend: absence is errors.Is(err, fs.ErrNotExist) from Get and Stat,
// silence from Rm, and — the half that actually bit — a PRESENT object is never
// reported as absent, INCLUDING a zero-byte one. `Stat == 0` used to be the
// absence test at three call sites; on an empty object or a store whose HEAD
// omits Content-Length it answered "gone" about a file that was right there.
func TestBackendMissingKeyConformance(t *testing.T) {
	for name, b := range backendFixtures(t) {
		t.Run(name, func(t *testing.T) {
			const missing = "sub/no-such-key.txt"

			rc, err := b.Get(ctx, missing)
			if rc != nil {
				rc.Close()
			}
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Get(missing) err = %v, want errors.Is(err, fs.ErrNotExist)", err)
			}
			if err != nil && !strings.Contains(err.Error(), "no-such-key") {
				t.Errorf("Get(missing) err = %v, want it to name the key", err)
			}
			if _, err := b.Stat(ctx, missing); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Stat(missing) err = %v, want errors.Is(err, fs.ErrNotExist)", err)
			}
			// Rm is the deliberate exception: deleting an absent key IS success,
			// so an idempotent retry after a crash re-deletes freely.
			if err := b.Rm(ctx, missing); err != nil {
				t.Errorf("Rm(missing) = %v, want nil (silent-on-missing)", err)
			}

			for _, tc := range []struct{ name, key, body string }{
				{"nonempty", "sub/present.txt", "data"},
				{"zero-byte", "sub/empty.txt", ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if err := b.Put(ctx, tc.key, strings.NewReader(tc.body), true); err != nil {
						t.Fatalf("Put: %v", err)
					}
					rc, err := b.Get(ctx, tc.key)
					if err != nil {
						t.Fatalf("Get(present) = %v, want nil", err)
					}
					rc.Close()
					if n, err := b.Stat(ctx, tc.key); err != nil {
						t.Errorf("Stat(present) = (%d, %v), want a nil error proving presence", n, err)
					}
				})
			}
		})
	}
}

// TestBackendListConformance pins the List contract across every backend, one
// statement of the rule for all four — the shape that stopped the missing-key
// conventions drifting apart.
//
// What it asserts, and why each half matters to a caller that DELETES from a
// listing: keys come back store-RELATIVE (no bucket prefix, no /base, no temp
// dir), in lexicographic order over the joined key (which a directory walk does
// NOT naturally produce), matched as a plain STRING prefix — so "idx/" excludes
// a sibling "idxfoo/" while "idx" includes it, identically everywhere — and a
// prefix that names nothing is an EMPTY SET with a nil error, never an
// fs.ErrNotExist, because a prefix is not an object.
func TestBackendListConformance(t *testing.T) {
	seed := []string{
		"idx/0.gz", "idx/10.gz", "idxfoo/3.gz",
		"data/1.gz", "db.gz",
		// "seen.gz" sorts BEFORE "seen/1.gz" as a string ('.' < '/') but a
		// directory walk visits the seen/ subtree first: the pair is here to make
		// the ordering clause fail if a backend returns walk order.
		"seen.gz", "seen/1.gz",
	}
	for name, b := range backendFixtures(t) {
		t.Run(name, func(t *testing.T) {
			for _, k := range seed {
				if err := b.Put(ctx, k, strings.NewReader("x"), true); err != nil {
					t.Fatalf("Put %q: %v", k, err)
				}
			}

			if name == "http" {
				// Plain HTTP declines rather than guessing: there is no portable
				// listing verb, and a caller must fall back rather than believe an
				// empty answer.
				if _, err := b.List(ctx, ""); !errors.Is(err, errors.ErrUnsupported) {
					t.Fatalf("List err = %v, want errors.ErrUnsupported", err)
				}
				return
			}

			for _, tc := range []struct {
				prefix string
				want   []string
			}{
				{"", []string{"data/1.gz", "db.gz", "idx/0.gz", "idx/10.gz", "idxfoo/3.gz", "seen.gz", "seen/1.gz"}},
				{"idx/", []string{"idx/0.gz", "idx/10.gz"}},
				{"idx", []string{"idx/0.gz", "idx/10.gz", "idxfoo/3.gz"}},
				{"idx/1", []string{"idx/10.gz"}},
				{"seen", []string{"seen.gz", "seen/1.gz"}},
				// A prefix naming no object and no directory: empty, nil error.
				{"nosuch/", nil},
				{"zzz", nil},
			} {
				got, err := b.List(ctx, tc.prefix)
				if err != nil {
					t.Errorf("List(%q) = %v, want nil error", tc.prefix, err)
					continue
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("List(%q) = %v, want %v", tc.prefix, got, tc.want)
				}
			}
		})
	}
}

// TestBackendRmAllConformance pins the batched delete across every backend,
// which is also the only place both of RmAll's shapes are stated together: the
// parallel Rm fan-out (local/SFTP/HTTP) and S3's native DeleteObjects. The rule
// is the same either way — every listed key gone, an ABSENT key counted as
// success (the GC re-deletes a trailing window of already-gone names on
// purpose, to self-heal crash orphans), and nothing outside the list touched.
func TestBackendRmAllConformance(t *testing.T) {
	for name, b := range backendFixtures(t) {
		t.Run(name, func(t *testing.T) {
			const keep = "data/keep.gz"
			victims := []string{"idx/0.gz", "idx/1.gz", "meta/0.gz"}
			for _, k := range append(slices.Clone(victims), keep) {
				if err := b.Put(ctx, k, strings.NewReader("x"), true); err != nil {
					t.Fatalf("Put %q: %v", k, err)
				}
			}

			keys := append(slices.Clone(victims), "idx/never-written.gz")
			failed, err := RmAll(ctx, b, keys, 3)
			if err != nil || failed != nil {
				t.Fatalf("RmAll = (%v, %v), want (nil, nil) — a missing key is success", failed, err)
			}
			for _, k := range victims {
				if _, err := b.Stat(ctx, k); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Stat(%q) after RmAll = %v, want gone", k, err)
				}
			}
			if _, err := b.Stat(ctx, keep); err != nil {
				t.Errorf("Stat(%q) = %v, want the unlisted object untouched", keep, err)
			}
			// Empty input never reaches the backend at all.
			if failed, err := RmAll(ctx, b, nil, 3); err != nil || failed != nil {
				t.Errorf("RmAll(nil) = (%v, %v), want (nil, nil)", failed, err)
			}
		})
	}
}

// rmFailBackend fails Rm for the keys its predicate picks and records every
// delete attempted, which is what lets a test observe RmAll's central promise:
// a failure neither aborts the run nor cancels the siblings whose deletes are
// the caller's real work.
type rmFailBackend struct {
	Backend
	fail  func(string) bool
	mu    sync.Mutex
	tried []string
}

func (f *rmFailBackend) Rm(ctx context.Context, key string) error {
	f.mu.Lock()
	f.tried = append(f.tried, key)
	f.mu.Unlock()
	if f.fail(key) {
		return errors.New("injected delete failure for " + key)
	}
	return f.Backend.Rm(ctx, key)
}

// A partial failure must report WHICH keys survived without losing the deletes
// that landed — the GC's low-water mark and `srr frontend update`'s sitemap
// both decide on exactly that distinction.
func TestRmAllReportsPartialFailure(t *testing.T) {
	inner, _ := setupLocalStore(t)
	keys := []string{"a.gz", "b.gz", "c.gz", "d.gz"}
	for _, k := range keys {
		if err := inner.Put(ctx, k, strings.NewReader("x"), true); err != nil {
			t.Fatalf("Put %q: %v", k, err)
		}
	}
	be := &rmFailBackend{Backend: inner, fail: func(k string) bool { return k == "b.gz" || k == "d.gz" }}

	failed, err := RmAll(ctx, be, keys, 0) // 0 clamps to a serial fan-out
	if err == nil {
		t.Fatal("RmAll err = nil, want the joined per-key causes")
	}
	if want := []string{"b.gz", "d.gz"}; !slices.Equal(failed, want) {
		t.Errorf("failed = %v, want %v (sorted, whatever the interleaving)", failed, want)
	}
	for _, k := range failed {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("err = %v, want it to name %q", err, k)
		}
	}
	for _, k := range []string{"a.gz", "c.gz"} {
		if _, err := inner.Stat(ctx, k); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q survived: a failure elsewhere must not cancel a sibling delete", k)
		}
	}
	slices.Sort(be.tried)
	if !slices.Equal(be.tried, keys) {
		t.Errorf("attempted = %v, want every key %v (no first-error abort)", be.tried, keys)
	}
}

func TestOpenUnsupportedScheme(t *testing.T) {
	_, err := Open(ctx, "ftp://example.com/path")
	if err == nil {
		t.Error("Open with unsupported scheme should return error")
	}
}
