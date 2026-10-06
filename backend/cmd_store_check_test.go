package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/engine"
)

// storeSQL runs one statement on drr.db through a second connection: how a
// test injects the drift a bug or a hand edit would leave behind.
func storeSQL(t *testing.T, q string, args ...any) {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// corruptStoredMember overwrites the middle of one article's gzip member in
// its pack file, so the member no longer reads.
func corruptStoredMember(t *testing.T, id int64) {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	var pack, off int64
	if err := conn.QueryRowContext(ctx, `SELECT pack, off FROM articles WHERE id = ?`, id).Scan(&pack, &off); err != nil {
		t.Fatalf("article %d: %v", id, err)
	}
	f, err := os.OpenFile(filepath.Join(globals.Store, "packs", fmt.Sprintf("%d.gz", pack)), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("garbage!"), off+10); err != nil {
		t.Fatal(err)
	}
}

// storeGen is the store's change counter, read in its own session.
func storeGen(t *testing.T) int64 {
	t.Helper()
	var gen int64
	if err := withDB(false, func(_ context.Context, db *DB) error {
		gen = db.Gen()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return gen
}

// checkedStore seeds feed 0 with three articles: a store that checks clean.
func checkedStore(t *testing.T) {
	t.Helper()
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "https://a.example/feed"}
	seedFeed(t, db, f)
	putArticles(t, &Item{Feed: f, Title: "one", Content: "<p>1</p>"},
		&Item{Feed: f, Title: "two", Content: "<p>2</p>"},
		&Item{Feed: f, Title: "three", Content: "<p>3</p>"})
}

// A clean store checks clean: the report says so and the command exits 0.
func TestStoreCheckOnACleanStore(t *testing.T) {
	checkedStore(t)
	out := captureCmdStdout(t)
	if err := (&StoreCheckCmd{}).Run(); err != nil {
		t.Fatalf("store check on a clean store: %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "store check: ok (0 warnings)") {
		t.Errorf("report:\n%s\nwant the ok summary", out)
	}
}

// A drifted counter is an error: the report names it and the command exits 4
// (errValidation), which a cron health check tells apart from busy (3) and
// unreadable (5). --repair rewrites it from the recount, prints what it
// repaired and the post-repair check, and exits 0; a plain check then
// passes.
func TestStoreCheckReportsDriftAndRepairFixesIt(t *testing.T) {
	checkedStore(t)
	storeSQL(t, `UPDATE feeds SET total = total + 5, unread = unread + 5 WHERE id = 0`)

	out := captureCmdStdout(t)
	err := (&StoreCheckCmd{}).Run()
	if !errors.Is(err, errValidation) || exitCodeFor(err) != exitValidation {
		t.Fatalf("store check on a drifted store = %v (exit %d), want errValidation (exit %d)", err, exitCodeFor(err), exitValidation)
	}
	if !strings.Contains(out.String(), "error: ") || !strings.Contains(out.String(), "store check: 2 errors") {
		t.Errorf("report:\n%s\nwant the drift as an error", out)
	}

	out.Reset()
	if err := (&StoreCheckCmd{Repair: true}).Run(); err != nil {
		t.Fatalf("store check --repair: %v\n%s", err, out)
	}
	for _, want := range []string{"repaired: feed 0: total/unread/cb 8/8/", "store check: ok"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("repair report:\n%s\nwant %q", out, want)
		}
	}
	if n := feedTotal(t, 0); n != 3 {
		t.Errorf("feed 0 total after the repair = %d, want 3", n)
	}
	if err := (&StoreCheckCmd{}).Run(); err != nil {
		t.Errorf("store check after the repair: %v", err)
	}
}

// D44: an unreadable live member refuses the repair and nothing is written —
// a recount missing that member's asset keys would let the sweep unlink media
// a live article references. The refusal is a validation failure (exit 4),
// and the report names the member, not only the refusal.
func TestStoreCheckRepairRefusesWithAnUnreadableMember(t *testing.T) {
	checkedStore(t)
	storeSQL(t, `UPDATE feeds SET total = total + 5 WHERE id = 0`) // a drift the repair would otherwise fix
	corruptStoredMember(t, 1)
	gen := storeGen(t)

	out := captureCmdStdout(t)
	err := (&StoreCheckCmd{Repair: true}).Run()
	if !errors.Is(err, errValidation) {
		t.Fatalf("store check --repair with an unreadable member = %v, want errValidation", err)
	}
	for _, want := range []string{"error: repair refused", "error: article 1 (feed 0): member at pack ", " is unreadable: "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report:\n%s\nwant %q: the refusal and the member that caused it", out, want)
		}
	}
	if got := storeGen(t); got != gen {
		t.Errorf("gen %d → %d: the refused repair wrote", gen, got)
	}
	if n := feedTotal(t, 0); n != 8 {
		t.Errorf("feed 0 total = %d, want the untouched drift 8", n)
	}
}

// POST /api/store/check (D25) answers {report, ok, error}, always 200: a clean
// store is ok, a drifted one is ok:false with the validation error and the
// report. It never repairs — the drift is still there after it.
func TestStoreCheckRoute(t *testing.T) {
	checkedStore(t)
	post := func() storeCheckResult {
		t.Helper()
		rec := doReq(t, newMux(), "POST", "/api/store/check", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/store/check = %d, want 200 (%s)", rec.Code, rec.Body)
		}
		var res storeCheckResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		return res
	}

	if res := post(); !res.OK || res.Error != "" || !strings.Contains(res.Report, "store check: ok") {
		t.Errorf("clean store: %+v, want ok with the ok summary", res)
	}

	storeSQL(t, `UPDATE feeds SET unread = unread + 2 WHERE id = 0`)
	res := post()
	if res.OK || !strings.Contains(res.Error, "store validation failed") || !strings.Contains(res.Report, "error: ") {
		t.Errorf("drifted store: %+v, want ok:false with the validation error and the report", res)
	}
	if strings.HasSuffix(res.Report, "\n") {
		t.Errorf("report %q ends in a newline", res.Report)
	}
	if again := post(); again.OK {
		t.Error("the route repaired the store; it must only check")
	}
}

// PROPOSED D72: store check never creates a store. Every other command
// creates a missing data dir (D10), but a check that did so on a mistyped -o
// or DRR_STORE would report the empty store it made as healthy, and a cron
// health check would pass forever. A data dir with no drr.db exits 5 (store
// I/O), prints no report, and is left as it was.
func TestStoreCheckRefusesAMissingStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "typo")
	testGlobals(t, Globals{Store: dir})
	for _, repair := range []bool{false, true} {
		out := captureCmdStdout(t)
		err := (&StoreCheckCmd{Repair: repair}).Run()
		if !errors.Is(err, fs.ErrNotExist) || exitCodeFor(err) != exitStoreIO {
			t.Fatalf("store check (repair %t) on %s = %v (exit %d), want store I/O (exit %d)", repair, dir, err, exitCodeFor(err), exitStoreIO)
		}
		if !strings.Contains(err.Error(), dir) {
			t.Errorf("error %q does not name the data dir", err)
		}
		if out.Len() != 0 {
			t.Errorf("printed a report for a store that does not exist:\n%s", out)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("store check created %s (stat: %v)", dir, err)
	}
}

// renameOnRemoveFS renames from to to when the asset sweep unlinks a file:
// after a repair's COMMIT, before its re-check.
type renameOnRemoveFS struct {
	engine.FS
	from, to string
}

func (f renameOnRemoveFS) Remove(name string) error {
	if err := os.Rename(f.from, f.to); err != nil {
		return err
	}
	return f.FS.Remove(name)
}

// A committed repair whose re-check cannot run still prints what it
// repaired, then fails with the re-check's error (here store I/O, exit 5):
// the repair is durable, and its list is the only record of what the store
// had wrong. packs/ vanishes during the sweep, so the re-check cannot list it.
func TestStoreCheckRepairPrintsItsListWhenTheRecheckFails(t *testing.T) {
	checkedStore(t)
	storeSQL(t, `UPDATE feeds SET total = total + 5 WHERE id = 0`)
	// A row nothing references: the repair sets its n to 0, and the sweep
	// unlinks its file, which renames packs/ away.
	const key = "assets/ab/0123456789abcdef.jpg"
	p := filepath.Join(globals.Store, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	storeSQL(t, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, 0, 1)`, key)
	closeStore()
	storeOptions.FS = renameOnRemoveFS{FS: engine.OSFS(),
		from: filepath.Join(globals.Store, "packs"), to: filepath.Join(globals.Store, "packs.gone")}

	out := captureCmdStdout(t)
	err := (&StoreCheckCmd{Repair: true}).Run()
	if !errors.Is(err, fs.ErrNotExist) || exitCodeFor(err) != exitStoreIO {
		t.Fatalf("store check --repair with a failed re-check = %v (exit %d), want store I/O (exit %d)", err, exitCodeFor(err), exitStoreIO)
	}
	for _, want := range []string{"repaired: feed 0: total/unread/cb 8/", "error: the post-repair check could not run: "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report:\n%s\nwant %q", out, want)
		}
	}
	if strings.Contains(out.String(), "store check: ok") {
		t.Errorf("report:\n%s\nclaims ok for a check that did not run", out)
	}
}
