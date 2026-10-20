package importer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"drr/engine"
	"drr/internal/srrimport"
)

var update = flag.Bool("update", false, "rewrite testdata/small.dump from the committed fixture (review the diff)")

// chaosStores are the committed TestChaosStore fixtures (4a.1), the last one
// ending on a live delta chain.
var chaosStores = []string{"chaos-12345", "chaos-7", "chaos-99", "chaos-2026", "chaos-livechain"}

// fixedNow pins Options.Now, so a rule's fallback since is reproducible.
func fixedNow() time.Time { return time.Unix(1_800_000_000, 0) }

func mustRun(t *testing.T, opt Options) *Report {
	t.Helper()
	if opt.Now == nil {
		opt.Now = fixedNow
	}
	rep, err := Run(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// treeHash is a digest of every entry under dir: path, type, mode, content.
func treeHash(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(h, "%s %v %d\n", rel, fi.Mode(), fi.Size())
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p) //nolint:gosec // G122: the test's own fixture tree, hashed read-only
			if err != nil {
				return err
			}
			h.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// imported walks a source store the way spec §6's rule reads it, independently
// of the importer: every imported line in chron order, plus the stamp IMP-k
// expects.
func imported(t *testing.T, from string) (lines map[int64]srrimport.Line, stamp int64) {
	t.Helper()
	root, err := srrimport.ReadRoot(from)
	if err != nil {
		t.Fatal(err)
	}
	man, err := srrimport.ReadManifest(from, root.ManifestNum)
	if err != nil {
		t.Fatal(err)
	}
	stamp = max(root.FetchedAt, man.FetchedAt)
	lines = map[int64]srrimport.Line{}
	var chron int64
	for _, key := range append(man.Names.DataKeys(), man.Names.DeltaKeys()...) {
		data, err := srrimport.ReadGz(from, key)
		if err != nil {
			t.Fatal(err)
		}
		_, ls, err := srrimport.Lines(data)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range ls {
			if f, ok := man.Feeds[l.FeedID]; ok && chron >= int64(f.AddIdx) {
				lines[chron] = l
				stamp = max(stamp, l.FetchedAt)
			}
			chron++
		}
	}
	return lines, stamp
}

func TestImportChaosStores(t *testing.T) {
	for _, name := range chaosStores {
		t.Run(name, func(t *testing.T) {
			from, dir := fixtureDir(name), t.TempDir()
			before := treeHash(t, from)
			rep := mustRun(t, Options{From: from, Dir: dir, Sample: 0})
			noWAL(t, dir)
			o := readOracle(t, from)
			_, stamp := imported(t, from)
			st := openImported(t, dir)
			arts := listAll(t, st)
			slices.Reverse(arts)
			if len(arts) != len(o.Live) || rep.Imported != len(o.Live) {
				t.Fatalf("%d articles (report %d), the oracle has %d live", len(arts), rep.Imported, len(o.Live))
			}
			for i, w := range o.Live {
				a := arts[i]
				if a.ID != w.Chron || a.FeedID != w.FeedID || a.Title != w.Title || a.Link != w.Link || a.Published != w.Published {
					t.Fatalf("article %d = {%d f%d %q %q %d}, the oracle's chron %d = {f%d %q %q %d}",
						i, a.ID, a.FeedID, a.Title, a.Link, a.Published, w.Chron, w.FeedID, w.Title, w.Link, w.Published)
				}
			}
			read(t, st, func(tx *engine.Tx) error {
				ctx := context.Background()
				feeds, err := tx.Feeds(ctx)
				if err != nil {
					return err
				}
				for _, f := range feeds {
					if f.Total != o.Feeds[strconv.Itoa(f.ID)] || f.Unread != 0 {
						t.Errorf("feed %d: total %d unread %d, the oracle's live count %d", f.ID, f.Total, f.Unread, o.Feeds[strconv.Itoa(f.ID)])
					}
				}
				last, err := tx.LastID(ctx)
				if err != nil || last != int64(o.TotalArt)-1 {
					t.Errorf("LastID %d, %v; want %d", last, err, o.TotalArt-1)
				}
				set, err := tx.Settings(ctx)
				if err != nil || set.FetchedAt != stamp {
					t.Errorf("fetched_at %d, %v; want %d (IMP-k)", set.FetchedAt, err, stamp)
				}
				return nil
			})
			checkOK(t, st)
			if after := treeHash(t, from); after != before {
				t.Fatal("the import changed the source store")
			}
		})
	}
}

// dumpStore renders a CLOSED import as sorted, line-oriented sections
// (design §7.4), read through SQLite with immutable=1 — a plain mode=ro open
// of a cleanly closed WAL database would create drr.db-wal and -shm. It
// leaves out what is random (instance), transaction-shaped (gen, rgen) or
// compressed bytes (body); members are inflated from each article's bodies
// row and listed with their length, which must be the row's isize.
func dumpStore(t *testing.T, dir string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, dbName)+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var b strings.Builder
	section := func(name, q string, skip ...string) {
		fmt.Fprintf(&b, "[%s]\n", name)
		rows, err := db.Query(q)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var fields []string
			for i, c := range cols {
				if !slices.Contains(skip, c) {
					fields = append(fields, c+"="+dumpValue(vals[i]))
				}
			}
			b.WriteString(strings.Join(fields, " ") + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	section("settings", `SELECT key, value FROM settings WHERE key IN ('dd', 'fetched_at') ORDER BY key`)
	section("sqlite_sequence", `SELECT name, seq FROM sqlite_sequence ORDER BY name`)
	section("feeds", `SELECT * FROM feeds ORDER BY id`)
	section("recipes", `SELECT * FROM recipes ORDER BY name`)
	section("watch_rules", `SELECT * FROM watch_rules ORDER BY name`)
	section("watch_hits", `SELECT * FROM watch_hits ORDER BY article_id, rule`)
	section("seen", `SELECT * FROM seen ORDER BY feed_id, hash`)
	section("asset_refs", `SELECT * FROM asset_refs ORDER BY key`)
	section("articles", `SELECT * FROM articles ORDER BY id`)
	section("article_assets", `SELECT * FROM article_assets ORDER BY article_id, key`)
	b.WriteString("[members]\n")
	rows, err := db.Query(`SELECT a.id, b.body, a.isize FROM articles a JOIN bodies b ON b.id = a.id ORDER BY a.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, isize int64
			body      []byte
		)
		if err := rows.Scan(&id, &body, &isize); err != nil {
			t.Fatal(err)
		}
		raw, err := engine.MemberJSON(body)
		if err != nil {
			t.Fatalf("article %d: %v", id, err)
		}
		if int64(len(raw)) != isize {
			t.Errorf("article %d: isize %d, its body inflates to %d bytes", id, isize, len(raw))
		}
		fmt.Fprintf(&b, "%d isize=%d %s\n", id, len(raw), raw)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func dumpValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return "x'" + hex.EncodeToString(x) + "'"
	case string:
		return strconv.Quote(x)
	default:
		return fmt.Sprint(x)
	}
}

// query runs q over a CLOSED import (immutable=1, like dumpStore).
func query(t *testing.T, dir, q string, args ...any) *sql.Rows {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, dbName)+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rows, err := db.Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rows.Close() })
	return rows
}

type assetRef struct {
	n, owner, size int64
}

func assetRefs(t *testing.T, dir string) map[string]assetRef {
	t.Helper()
	rows := query(t, dir, `SELECT key, n, owner_feed, size FROM asset_refs`)
	out := map[string]assetRef{}
	for rows.Next() {
		var k string
		var r assetRef
		if err := rows.Scan(&k, &r.n, &r.owner, &r.size); err != nil {
			t.Fatal(err)
		}
		out[k] = r
	}
	return out
}

func TestImportSmallStore(t *testing.T) {
	from, dir := fixtureDir("small"), t.TempDir()
	rep := mustRun(t, Options{From: from, Dir: dir, Sample: 0})
	noWAL(t, dir)
	got := dumpStore(t, dir)
	golden := filepath.Join("testdata", "small.dump")
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (record it with: go test ./importer -run '^TestImportSmallStore$' -update)", err)
	}
	if got != string(want) {
		g, w := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range min(len(g), len(w)) {
			if g[i] != w[i] {
				t.Fatalf("dump differs from %s at line %d:\n got  %s\n want %s", golden, i+1, g[i], w[i])
			}
		}
		t.Fatalf("dump differs from %s in length: %d lines, want %d", golden, len(g), len(w))
	}

	// The targeted assertions, readable without the dump. The expectations
	// come from the source (srrimport) and from small.sh's script (design §7.3).
	lines, _ := imported(t, from)
	root, err := srrimport.ReadRoot(from)
	if err != nil {
		t.Fatal(err)
	}
	man, err := srrimport.ReadManifest(from, root.ManifestNum)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := srrimport.ReadGzOptional(from, "config.gz")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := srrimport.DecodeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err = srrimport.ReadGz(from, man.Names.SeenKey()); err != nil {
		t.Fatal(err)
	}
	seen, err := srrimport.ParseSeen(raw)
	if err != nil {
		t.Fatal(err)
	}

	// Assets: n, owner = the feed of the lowest-id referencing article, size
	// = the file's (0 when missing, adding nothing to ab).
	type wantRef struct {
		n           int64
		owner, size int64
		feeds       map[int]bool
	}
	refs := map[string]*wantRef{}
	for _, chron := range slices.Sorted(maps.Keys(lines)) {
		l := lines[chron]
		for _, k := range engine.AssetKeys(l.Content) {
			r := refs[k]
			if r == nil {
				r = &wantRef{owner: int64(l.FeedID), size: -1, feeds: map[int]bool{}}
				refs[k] = r
			}
			r.n++
			r.feeds[l.FeedID] = true
		}
	}
	missing, shared := 0, 0
	for k, r := range refs {
		if fi, err := os.Stat(filepath.Join(from, filepath.FromSlash(k))); err == nil {
			r.size = fi.Size()
		} else {
			r.size = 0
			missing++
		}
		if len(r.feeds) > 1 {
			shared++
		}
	}
	if missing != 1 || shared < 1 {
		t.Fatalf("fixture (b) has %d missing and %d shared referenced keys; its contract is exactly 1 missing and a shared one", missing, shared)
	}
	gotRefs := assetRefs(t, dir)
	for k, r := range refs {
		if g := gotRefs[k]; g.n != r.n || g.owner != r.owner || g.size != r.size {
			t.Errorf("asset %s = %+v, want n %d owner %d size %d", k, g, r.n, r.owner, r.size)
		}
	}
	reported := map[string]int64{}
	for _, m := range rep.Missing {
		reported[m.Key]++
	}
	for k, r := range refs {
		want := int64(0)
		if r.size == 0 {
			want = r.n // once per referencing article
		}
		if reported[k] != want {
			t.Errorf("key %s reported missing %d times, want %d", k, reported[k], want)
		}
	}
	if len(reported) != missing {
		t.Errorf("the report names %d missing keys, the source misses %d", len(reported), missing)
	}
	// Watch: `late`'s hits are all at or above its floor, and since is the a
	// of the first imported article there.
	floor := int64(man.WatchFrom["late"])
	if floor != 5 {
		t.Fatalf("wf[late] = %d, small.sh sets it at 5", floor)
	}
	rows := query(t, dir, `SELECT article_id FROM watch_hits WHERE rule = 'late'`)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if id < floor {
			t.Errorf("late has a hit at %d, below its floor %d", id, floor)
		}
	}
	var wantSince int64 = -1
	for _, chron := range slices.Sorted(maps.Keys(lines)) {
		if chron >= floor {
			wantSince = lines[chron].FetchedAt
			break
		}
	}
	st := openImported(t, dir)
	read(t, st, func(tx *engine.Tx) error {
		ctx := context.Background()
		rules, err := tx.WatchRules(ctx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if r.Name == "late" && r.Since != wantSince {
				t.Errorf("late since %d, want %d", r.Since, wantSince)
			}
		}
		feeds, err := tx.Feeds(ctx)
		if err != nil {
			return err
		}
		byID := map[int]engine.FeedRow{}
		for _, f := range feeds {
			byID[f.ID] = f
		}
		a, ok := byID[0]
		if st0 := seen.Feeds[0]; !ok || a.ETag != st0.ETag || a.ETag != `"a-3"` || a.LastModified != st0.LastModified || len(st0.BG) == 0 {
			t.Errorf("feed 0's fetch state %q %q, the sidecar's %+v", a.ETag, a.LastModified, st0)
		}
		b, c1 := byID[1], cfg.Feeds[1]
		if b.Recipe != "clip" || b.Recipe != c1.Recipe || !slices.Equal(b.Pipe, c1.Pipe) || !slices.Equal(b.Secrets, c1.Secrets) || !slices.Equal(b.Secrets, []string{"other"}) {
			t.Errorf("feed 1 recipe %q pipe %v secrets %v, config.gz's %+v", b.Recipe, b.Pipe, b.Secrets, c1)
		}
		for id := range byID {
			if _, ok := man.Feeds[id]; !ok {
				t.Errorf("feed %d is not in the manifest", id)
			}
		}
		set, err := tx.Settings(ctx)
		if err != nil || set.DedupDays != 45 {
			t.Errorf("dd %d, %v; small.sh sets 45", set.DedupDays, err)
		}
		for chron, l := range lines {
			ad, ok, err := tx.Article(ctx, chron)
			if err != nil || !ok || ad.Content == "" || ad.Content != l.Content {
				t.Errorf("article %d: content %q (%v, %v), srr's %q", chron, ad.Content, ok, err, l.Content)
			}
		}
		return nil
	})
	if rep.SkippedRemoved < 1 {
		t.Errorf("no removed feed's line was skipped (%d)", rep.SkippedRemoved)
	}
	// Window rows (D92): the union of the kept entries and each kept feed's bg.
	type key struct {
		feed int
		hash uint32
	}
	union := map[key]bool{}
	for _, e := range seen.Entries {
		if _, ok := man.Feeds[e.Feed]; ok {
			union[key{e.Feed, e.Hash}] = true
		}
	}
	for id, st := range seen.Feeds {
		if _, ok := man.Feeds[id]; ok {
			for _, h := range st.BG {
				union[key{id, h}] = true
			}
		}
	}
	kept := len(union)
	if kept == 0 || rep.SeenRows != kept {
		t.Errorf("seen: %d rows imported, the sidecar has %d for the manifest's feeds", rep.SeenRows, kept)
	}
}

func TestImportedStoreTakesOver(t *testing.T) {
	dir := t.TempDir()
	rep := mustRun(t, Options{From: fixtureDir("small"), Dir: dir})
	ctx := context.Background()
	st, err := engine.Open(ctx, dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	feeds := func() map[int]engine.FeedRow {
		out := map[int]engine.FeedRow{}
		read(t, st, func(tx *engine.Tx) error {
			fs, err := tx.Feeds(ctx)
			for _, f := range fs {
				out[f.ID] = f
			}
			return err
		})
		return out
	}
	write := func(fn func(*engine.Tx) error) {
		t.Helper()
		if err := st.Write(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	// Append: the next id is srr's total_art, and it is unread.
	p, err := engine.Prepare(engine.ArticleData{FeedID: 0, FetchedAt: rep.FetchedAt, Title: "after the import", Content: "<p>new</p>"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(func(tx *engine.Tx) error {
		res, err := tx.Append(ctx, rep.FetchedAt, []*engine.Prepared{p}, nil)
		if err == nil && !slices.Equal(res.IDs, []int64{rep.ArticlesSeq + 1}) {
			t.Errorf("appended ids %v, want [%d]", res.IDs, rep.ArticlesSeq+1)
		}
		return err
	})
	if f := feeds()[0]; f.Unread != 1 {
		t.Fatalf("feed 0 unread %d after one fetched article, want 1", f.Unread)
	}
	// The size-0 repair: the missing key's file comes back, and a fetch that
	// stats it charges the size to the IMPORTED owner.
	if len(rep.Missing) == 0 {
		t.Fatal("fixture (b) reported no missing key")
	}
	key, owner := rep.Missing[0].Key, rep.Missing[0].Feed // ascending ids: the lowest-id referrer owns it
	body := []byte("the file srr's expiry had deleted")
	writeFile(t, filepath.Join(dir, filepath.FromSlash(key)), string(body)) // an asset, not drr.db: safe under the open store
	appender := -1
	for id := range feeds() {
		if id != owner {
			appender = id
			break
		}
	}
	before := feeds()
	q, err := engine.Prepare(engine.ArticleData{FeedID: appender, FetchedAt: rep.FetchedAt, Title: "re-upload",
		Content: `<p><img src="` + key + `"></p>`}, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(func(tx *engine.Tx) error {
		_, err := tx.Append(ctx, rep.FetchedAt, []*engine.Prepared{q}, map[string]int64{key: int64(len(body))})
		return err
	})
	after := feeds()
	if after[owner].AssetBytes != before[owner].AssetBytes+int64(len(body)) || after[appender].AssetBytes != before[appender].AssetBytes {
		t.Fatalf("ab: owner %d %d → %d, appender %d %d → %d; want the owner charged %d",
			owner, before[owner].AssetBytes, after[owner].AssetBytes, appender, before[appender].AssetBytes, after[appender].AssetBytes, len(body))
	}
	// Expire: an expiring imported feed's rows go, and their keys are released.
	exp := -1
	for id, f := range after {
		if f.ExpireDays > 0 {
			exp = id
		}
	}
	if exp < 0 {
		t.Fatal("fixture (b) has no expiring feed (small.sh gives Feed B -e 365)")
	}
	write(func(tx *engine.Tx) error {
		n, err := tx.Expire(ctx, rep.FetchedAt+int64(after[exp].ExpireDays+1)*86400, 5000)
		if err == nil && n != after[exp].Total {
			t.Errorf("expired %d rows, feed %d had %d", n, exp, after[exp].Total)
		}
		return err
	})
	if f := feeds()[exp]; f.Total != 0 {
		t.Fatalf("feed %d keeps %d rows after expiry", exp, f.Total)
	}
	checkOK(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// ...and released its keys (design §8.3): every key's n is now what the
	// surviving articles reference. Read on the CLOSED store (immutable=1).
	lines, _ := imported(t, fixtureDir("small"))
	atImport, survive := map[string]int64{}, map[string]int64{}
	for _, l := range lines {
		for _, k := range engine.AssetKeys(l.Content) {
			atImport[k]++
			if l.FeedID != exp {
				survive[k]++
			}
		}
	}
	if appender != exp { // the re-upload article survives too
		survive[key]++
	}
	noWAL(t, dir)
	refs := assetRefs(t, dir)
	released := 0
	for k, n := range atImport {
		if refs[k].n != survive[k] {
			t.Errorf("asset %s: n %d after the expiry, want %d (n %d at import)", k, refs[k].n, survive[k], n)
		}
		if survive[k] < n {
			released++
		}
	}
	if released < 2 {
		t.Fatalf("the expiry released %d keys; fixture (b)'s expiring feed references its own key and the shared one", released)
	}
}

func TestImportIsDeterministic(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	mustRun(t, Options{From: fixtureDir("small"), Dir: d1})
	mustRun(t, Options{From: fixtureDir("small"), Dir: d2})
	if a, b := dumpStore(t, d1), dumpStore(t, d2); a != b {
		t.Fatalf("two imports of one store differ:\n%s\n---\n%s", a, b)
	}
	instance := func(dir string) string {
		var s string
		rows := query(t, dir, `SELECT value FROM settings WHERE key = 'instance'`)
		if !rows.Next() {
			t.Fatal("no instance")
		}
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if instance(d1) == instance(d2) {
		t.Fatal("two imports share settings.instance (spec §6: every import has a new one)")
	}
}

func TestImportCrashTableEndToEnd(t *testing.T) {
	clean := t.TempDir()
	mustRun(t, Options{From: fixtureDir("small"), Dir: clean})
	want := dumpStore(t, clean)
	inj := errors.New("injected crash")
	for _, label := range []string{hookClosed, hookWALChecked, hookSynced, hookIdentity, hookAssetsMoved, hookDirSynced, hookDBMoved, hookDone} {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			_, err := Run(context.Background(), Options{From: fixtureDir("small"), Dir: dir, Now: fixedNow,
				publishHook: func(after string) error {
					if after == label {
						return inj
					}
					return nil
				}})
			if !errors.Is(err, inj) {
				t.Fatalf("err = %v, want the injected crash", err)
			}
			_, err = Run(context.Background(), Options{From: fixtureDir("small"), Dir: dir, Now: fixedNow})
			switch label {
			case hookDBMoved:
				wantRefusal(t, err, "is a completed import")
				checkOK(t, openImported(t, dir))
			case hookDone:
				wantRefusal(t, err, "already holds a drr store")
			default:
				if err != nil {
					t.Fatalf("re-run: %v", err)
				}
				noWAL(t, dir)
				if got := dumpStore(t, dir); got != want {
					t.Fatal("the re-run's store differs from a clean import's")
				}
			}
		})
	}
}

func TestImportBuildFaultsConverge(t *testing.T) {
	clean := t.TempDir()
	var points []string
	mustRun(t, Options{From: fixtureDir("small"), Dir: clean, Batch: 2,
		buildHook: func(p string) error { points = append(points, p); return nil }})
	want := dumpStore(t, clean)
	last := ""
	for _, p := range points {
		if strings.HasPrefix(p, "batch:") {
			last = p
		}
	}
	if last == "" || last == "batch:1" {
		t.Fatalf("fixture (b) at Batch 2 gave points %v: want several batches", points)
	}
	inj := errors.New("injected build fault")
	for _, at := range []string{"setup", "copy:1", "batch:1", last, "final", "verified"} {
		t.Run(at, func(t *testing.T) {
			dir := t.TempDir()
			_, err := Run(context.Background(), Options{From: fixtureDir("small"), Dir: dir, Batch: 2, Now: fixedNow,
				buildHook: func(p string) error {
					if p == at {
						return inj
					}
					return nil
				}})
			if !errors.Is(err, inj) {
				t.Fatalf("err = %v, want the injected fault", err)
			}
			wantShape(t, dir, ".import/")
			mustRun(t, Options{From: fixtureDir("small"), Dir: dir, Batch: 2})
			if got := dumpStore(t, dir); got != want {
				t.Fatal("the re-run's store differs from a clean import's")
			}
		})
	}
}

// TestImportCrashChild is the helper process of TestImportSurvivesSIGKILL: it
// runs only when DRR_IMPORT_TEST_CRASH_AT names a build point, and kills
// itself there.
func TestImportCrashChild(t *testing.T) {
	at := os.Getenv("DRR_IMPORT_TEST_CRASH_AT")
	if at == "" {
		t.Skip("the helper process of TestImportSurvivesSIGKILL")
	}
	_, _ = Run(context.Background(), Options{From: os.Getenv("DRR_IMPORT_TEST_FROM"), Dir: os.Getenv("DRR_IMPORT_TEST_DIR"), Batch: 2,
		buildHook: func(p string) error {
			if p == at {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				time.Sleep(time.Minute)
			}
			return nil
		}})
	t.Fatal("the child was not killed at " + at)
}

func TestImportSurvivesSIGKILL(t *testing.T) {
	clean := t.TempDir()
	mustRun(t, Options{From: fixtureDir("small"), Dir: clean, Batch: 2})
	want := dumpStore(t, clean)
	from, err := filepath.Abs(fixtureDir("small"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestImportCrashChild$", "-test.count=1") //nolint:gosec // G204: re-runs this test binary as the SIGKILL helper
	cmd.Env = append(os.Environ(), "DRR_IMPORT_TEST_CRASH_AT=batch:1", "DRR_IMPORT_TEST_FROM="+from, "DRR_IMPORT_TEST_DIR="+dir)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("the child exited %v:\n%s", err, out)
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("the child ended with %v, want SIGKILL:\n%s", ee, out)
	}
	wantShape(t, dir, ".import/")
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("the killed child's lock is still held: %v", err)
	}
	_ = unix.Close(fd)
	mustRun(t, Options{From: fixtureDir("small"), Dir: dir, Batch: 2})
	if got := dumpStore(t, dir); got != want {
		t.Fatal("the run after the SIGKILL differs from a clean import's")
	}
}
