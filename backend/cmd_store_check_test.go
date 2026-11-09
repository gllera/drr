package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/internal/jsonx"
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

// breakStoreIndex redefines an index in sqlite_schema under writable_schema
// (as the engine's check tests do), so drr.db's integrity_check reports rows
// missing from it, then closes the process store: the next open reads the
// redefined schema.
func breakStoreIndex(t *testing.T) {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	for _, q := range []string{
		`PRAGMA writable_schema = ON`,
		`UPDATE sqlite_schema SET sql = 'CREATE INDEX articles_unread_id ON articles(feed_id) WHERE read = 0'
WHERE name = 'articles_unread_id'`,
		`PRAGMA writable_schema = OFF`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	closeStore()
}

// storeGen is the store's change counter, read in its own session.
func storeGen(t *testing.T) int64 {
	t.Helper()
	var gen int64
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		set, err := db.Settings(ctx)
		gen = set.Gen
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return gen
}

// checkedStore seeds feed 0 with three articles: a store that checks clean.
func checkedStore(t *testing.T) {
	t.Helper()
	db, _ := setupTestDB(t)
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
	// Three: total, unread, and the unread buckets' sum against unread
	// (D189).
	if !strings.Contains(out.String(), "error: ") || !strings.Contains(out.String(), "store check: 3 errors") {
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

// D74 (the storage-collapse spec §2.4): a repair refuses only when drr.db
// fails its integrity check, and then writes nothing — not even the counter
// drift it would otherwise fix. The refusal is a validation failure (exit 4),
// and the report carries integrity_check's lines, not only the refusal.
func TestStoreCheckRepairRefusesWhenIntegrityCheckFails(t *testing.T) {
	checkedStore(t)
	storeSQL(t, `UPDATE feeds SET total = total + 5 WHERE id = 0`) // a drift the repair would otherwise fix
	breakStoreIndex(t)
	gen := storeGen(t)

	out := captureCmdStdout(t)
	err := (&StoreCheckCmd{Repair: true}).Run()
	if !errors.Is(err, errValidation) {
		t.Fatalf("store check --repair on a store failing integrity_check = %v, want errValidation", err)
	}
	for _, want := range []string{"error: repair refused: integrity_check failed, a body is damaged or an article has no body; nothing was written\n", "error: integrity_check: "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report:\n%s\nwant %q: the refusal and the integrity lines that caused it", out, want)
		}
	}
	if strings.Contains(out.String(), "repaired: ") {
		t.Errorf("report:\n%s\nlists a repair the refusal did not write", out)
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
		if err := jsonx.Unmarshal(rec.Body.Bytes(), &res); err != nil {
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

// D101 (D72): store check never creates a store. A check that did so on a
// mistyped -o or DRR_STORE would report the empty store it made as healthy,
// and a cron health check would pass forever. A data dir with no drr.db exits 5 (store
// I/O), prints no report, and is left as it was.
func TestStoreCheckRefusesAMissingStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "typo")
	testGlobals(t, Globals{Store: dir})
	refuseMissingStores(t)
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

// A committed repair whose asset sweep fails still prints what it repaired,
// with the sweep's failure as a warning, and exits 0: the repair is durable,
// the SQL-only re-check runs and is clean (D74, the storage-collapse spec
// §2.4), and the zeroed row waits for the next sweep. A read-only shard
// directory fails the sweep's unlink. (A re-check that cannot run after the
// COMMIT is the engine's TestRepairKeepsItsListWhenTheRecheckFails: nothing
// reachable from this package fails the SQL-only re-check alone.)
func TestStoreCheckRepairPrintsItsListWhenTheSweepFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions: a read-only shard cannot make the sweep's unlink fail")
	}
	checkedStore(t)
	storeSQL(t, `UPDATE feeds SET total = total + 5 WHERE id = 0`)
	// A row nothing references: the repair sets its n to 0, and the sweep
	// cannot unlink its file.
	const key = "assets/ab/0123456789abcdef.jpg"
	p := filepath.Join(globals.Store, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	storeSQL(t, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, 0, 1)`, key)
	shard := filepath.Dir(p)
	if err := os.Chmod(shard, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shard, 0o750) }) // before TempDir's removal

	out := captureCmdStdout(t)
	if err := (&StoreCheckCmd{Repair: true}).Run(); err != nil {
		t.Fatalf("store check --repair with a failed sweep = %v, want exit 0 (a warning)\n%s", err, out)
	}
	for _, want := range []string{
		"repaired: feed 0: total/unread/cb 8/",
		"repaired: asset key " + key + ": n 1 → 0\n",
		"warning: asset sweep after the repair: unlink " + key + ": ",
		"store check: ok (1 warnings)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report:\n%s\nwant %q", out, want)
		}
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("the file the sweep could not unlink: %v", err)
	}
}

// D78: a committed `store check --repair` is followed by the FTS5 merge
// rounds, after its COMMIT (the drift it fixed is visible to a fresh read and
// no write session is open when a round starts): its rebuild left the old
// segments fully tombstoned, so the first round has work. A refused repair
// writes nothing and runs no round.
func TestStoreCheckRepairMergesAfterItsCommit(t *testing.T) {
	checkedStore(t)
	putArticles(t, &Item{Feed: reopenDB(t).Feeds()[0], Title: "four", Content: "<p>4</p>"})
	storeSQL(t, `UPDATE feeds SET total = 99 WHERE id = 0`) // a drift the repair fixes
	var rounds []bool
	tapFTSMerge(t, func() {
		if got := reopenDB(t).Feeds()[0].Total; got != 4 {
			t.Errorf("a merge round started with total %d visible, want the repaired 4: the repair had not committed", got)
		}
		if storeLockHeld(t) {
			t.Errorf("a merge round started inside a write session")
		}
	}, &rounds)
	rep, err := storeCheck(ctx, true)
	if err != nil || !rep.OK() || len(rep.Repaired) == 0 {
		t.Fatalf("store check --repair = %+v, %v; want a clean repair", rep, err)
	}
	if len(rounds) < 2 || !rounds[0] || rounds[len(rounds)-1] {
		t.Fatalf("merge rounds = %v, want a first that merged the rebuilt index and a last with no more work", rounds)
	}
	assertStoreClean(t)

	rounds = nil
	breakStoreIndex(t)
	if rep, err := storeCheck(ctx, true); err != nil || rep.OK() || len(rep.Repaired) != 0 {
		t.Fatalf("store check --repair over a failing integrity_check = %+v, %v; want the refusal", rep, err)
	}
	if len(rounds) != 0 {
		t.Errorf("merge rounds after a refused repair = %v, want none", rounds)
	}
}
