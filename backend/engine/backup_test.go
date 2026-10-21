package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// drr.db's whole-file copy (D78): BackupTo copies every body, writes a new
// instance into each copy (D99), stays consistent under concurrent writes and
// finishes under another process's write lock, refuses an existing or racing
// target, renames where hard links fail and leaves no file when it fails;
// ReferencedAssetKeys lists the live keys only.

// noisy is n bytes of lowercase words drawn from r: text that gzip
// cannot shrink to nothing, so each body takes real pages.
func noisy(r *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		if r.IntN(7) == 0 {
			b[i] = ' '
		} else {
			b[i] = 'a' + r.N(byte(26))
		}
	}
	return string(b)
}

// seedNoisy appends n articles to feed, batch to a transaction, each body
// size bytes (under 64 KiB) of noisy text, a window of one pool at its own
// offset, at increasing stamps from stamp.
func seedNoisy(t *testing.T, s *Store, feed, n, batch, size int, stamp int64) {
	t.Helper()
	pool := noisy(rand.New(rand.NewPCG(uint64(feed), uint64(n))), 1<<16) //nolint:gosec // G404: a fixed seed, filler text
	gz := gzip.NewWriter(nil)
	for done := 0; done < n; stamp++ {
		k := min(batch, n-done)
		arts := make([]*Prepared, k)
		for i := range arts {
			p, err := Prepare(ArticleData{FeedID: feed, FetchedAt: stamp, Title: fmt.Sprintf("a%d", done+i),
				Content: "<p>" + pool[(done+i)*4099%(len(pool)-size):][:size] + "</p>"}, gz)
			if err != nil {
				t.Fatal(err)
			}
			arts[i] = p
		}
		mustWrite(t, s, func(tx *Tx) error { _, err := tx.Append(ctx, stamp, arts, nil); return err })
		done += k
	}
}

// allBodies reads every article's body by id in one read transaction.
func allBodies(t *testing.T, s *Store) map[int64][]byte {
	t.Helper()
	out := map[int64][]byte{}
	mustRead(t, s, func(tx *Tx) error {
		for _, r := range idsTx(t, tx) {
			b, l, err := tx.Body(ctx, r)
			if err != nil {
				return err
			}
			if l != Found {
				return fmt.Errorf("article %d: body %d, want Found", r, l)
			}
			out[r] = b
		}
		return nil
	})
	return out
}

// idsTx lists the article ids inside tx, ascending.
func idsTx(t *testing.T, tx *Tx) []int64 {
	t.Helper()
	got, err := tx.queryIDs(ctx, `SELECT id FROM articles ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// integrityOf runs PRAGMA integrity_check on s and returns its lines.
func integrityOf(t *testing.T, s *Store) []string {
	t.Helper()
	var lines []string
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `PRAGMA integrity_check`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				return err
			}
			lines = append(lines, l)
		}
		return rows.Err()
	})
	return lines
}

// D78: BackupTo's copy is the whole database. Opened as a store of its own,
// it holds the same ids, byte-identical bodies, the same settings but a new
// instance (D99) and the same sequence, passes integrity_check and checks
// clean; the size it returns is the file's.
func TestBackupToCopiesEveryBody(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	seedNoisy(t, s, feed, 50, 10, 600, 1000)
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.MarkRead(ctx, []int64{0, 3, 6, 9}, true); return err }) // read state rides along

	dst := filepath.Join(t.TempDir(), FileName)
	n, err := s.BackupTo(ctx, dst)
	if err != nil {
		t.Fatalf("BackupTo: %v", err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Size() != n {
		t.Fatalf("BackupTo = %d bytes; the file: %v, %v", n, fi, err)
	}

	c := openAt(t, filepath.Dir(dst), Options{})
	if got, want := ids(t, c), ids(t, s); !slices.Equal(got, want) || len(got) != 50 {
		t.Fatalf("copy ids = %v, want the store's %v", got, want)
	}
	want := allBodies(t, s)
	for id, b := range allBodies(t, c) {
		if !bytes.Equal(b, want[id]) {
			t.Errorf("article %d: copy body %d bytes, store %d bytes: not byte-identical", id, len(b), len(want[id]))
		}
	}
	if got, want := articleRows(t, c), articleRows(t, s); !slices.Equal(got, want) {
		t.Errorf("copy rows differ from the store's")
	}
	cs, ss := settingsOf(t, c), settingsOf(t, s)
	if cs.Instance == ss.Instance {
		t.Errorf("copy instance %s is the store's; want a new one (D99)", cs.Instance)
	}
	if cs.Instance = ss.Instance; cs != ss {
		t.Errorf("copy settings %+v, want %+v but the instance", cs, ss)
	}
	if got := integrityOf(t, c); !slices.Equal(got, []string{"ok"}) {
		t.Errorf("copy integrity_check = %v", got)
	}
	requireClean(t, c)
}

// D99: a backup is a new instance. Each copy's settings.instance is a
// fresh random 128-bit value (32 hex digits), unlike the store's and every
// other copy's, so a restored copy is never taken for the store it came from:
// the reader adopts it as a replacement (spec §4.4), and an id the restore
// hands out again is never served from a cache keyed on the old instance. The
// rotation leaves the copy in rollback-journal mode (header bytes 18 and 19
// both 1) with nothing beside it, and is made through a path SQLite's URIs
// would misread ('?', '#', a '%' escape) as through a plain one.
func TestBackupToRotatesTheInstance(t *testing.T) {
	s := openT(t, Options{})
	phase(t, s, 1000, addFeed(t, s, "https://a.example/f"), "one")
	seen := map[string]bool{s.Instance(): true}
	for _, name := range []string{"plain", "plain-again", "a?b#c%41d"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(dir, FileName)
		if _, err := s.BackupTo(ctx, dst); err != nil {
			t.Fatalf("BackupTo into %q: %v", name, err)
		}
		requireEntries(t, dir, FileName)
		hdr := make([]byte, 20)
		f, err := os.Open(dst)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadFull(f, hdr)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if hdr[18] != 1 || hdr[19] != 1 {
			t.Errorf("%q: header bytes 18-19 = %d %d, want 1 1 (rollback journal, not WAL)", name, hdr[18], hdr[19])
		}
		// Open refuses '?', '#' and '%' in a data dir: open the copy from a plain one.
		plain := t.TempDir()
		if err := os.Rename(dst, filepath.Join(plain, FileName)); err != nil {
			t.Fatal(err)
		}
		inst := openAt(t, plain, Options{}).Instance()
		if b, err := hex.DecodeString(inst); err != nil || len(b) != 16 || seen[inst] {
			t.Errorf("%q: copy instance %q; want 32 hex digits, new (seen: %v)", name, inst, seen)
		}
		seen[inst] = true
	}
}

// Review Focus 3: a backup taken while another process commits is one
// consistent database. A second Store on the same dir (another process's
// pools) commits 20 transactions of 5 articles while BackupTo copies; the
// copy holds the seeded articles plus exactly the first k transactions, for
// some k — never part of one — and checks clean. VACUUM INTO reads one
// snapshot and takes no write lock, so the writer is never refused.
func TestBackupToDuringWritesIsConsistent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openAt(t, dir, Options{})
	w := openAt(t, dir, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	seedNoisy(t, s, feed, 2000, 500, 2000, 1000) // a copy that takes a while
	base := ids(t, s)

	const txs, per = 20, 5
	type commit struct {
		ids []int64
		err error
	}
	commits := make(chan commit, txs)
	first := make(chan struct{})
	var committed atomic.Int32
	go func() {
		defer close(commits)
		gz := gzip.NewWriter(nil)
		for i := range txs {
			stamp := int64(5000 + i)
			arts := make([]*Prepared, per)
			for j := range arts {
				p, err := Prepare(ArticleData{FeedID: feed, FetchedAt: stamp, Title: fmt.Sprintf("w%d-%d", i, j), Content: "<p>w</p>"}, gz)
				if err != nil {
					commits <- commit{err: err}
					return
				}
				arts[j] = p
			}
			var r AppendResult
			err := w.Write(context.Background(), func(tx *Tx) (err error) { r, err = tx.Append(ctx, stamp, arts, nil); return err })
			if err == nil {
				committed.Add(1)
			}
			commits <- commit{ids: r.IDs, err: err}
			if i == 0 {
				close(first)
			}
			if err != nil {
				return
			}
		}
	}()

	<-first
	dst := filepath.Join(t.TempDir(), FileName)
	_, berr := s.BackupTo(ctx, dst)
	atReturn := committed.Load()
	var done [][]int64
	for c := range commits {
		if c.err != nil {
			t.Fatalf("writer transaction %d: %v", len(done), c.err)
		}
		done = append(done, c.ids)
	}
	if berr != nil {
		t.Fatalf("BackupTo during writes: %v", berr)
	}
	if len(done) != txs {
		t.Fatalf("writer committed %d transactions, want %d", len(done), txs)
	}

	c := openAt(t, filepath.Dir(dst), Options{})
	got := ids(t, c)
	k := -1
	prefix := slices.Clone(base)
	for i := 0; i <= txs; i++ {
		if slices.Equal(got, prefix) {
			k = i
			break
		}
		if i < txs {
			prefix = append(prefix, done[i]...)
		}
	}
	if k < 1 {
		t.Fatalf("copy holds %d articles, not the %d seeded plus whole writer transactions (from the first, committed before the backup began)", len(got), len(base))
	}
	t.Logf("the copy holds the first %d of %d writer transactions; %d had committed when BackupTo returned", k, txs, atReturn)
	if got := integrityOf(t, c); !slices.Equal(got, []string{"ok"}) {
		t.Errorf("copy integrity_check = %v", got)
	}
	requireClean(t, c)
	if n := len(allBodies(t, c)); n != len(got) {
		t.Errorf("copy reads %d bodies, want %d", n, len(got))
	}
}

// Review Focus 3, deterministically: the copy takes no write lock. Another
// process (a second Store) holds BEGIN IMMEDIATE with five rows appended and
// not committed; BackupTo finishes regardless, at timeouts short enough that
// a wait on the lock would fail it, and the copy holds none of the five.
// Once the writer commits, the store has them.
func TestBackupToFinishesUnderAnotherProcesssWriteLock(t *testing.T) {
	restore := SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond)
	defer restore()
	dir := t.TempDir()
	s := openAt(t, dir, Options{})
	w := openAt(t, dir, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	seedNoisy(t, s, feed, 20, 20, 200, 1000)
	base := ids(t, s)

	inside, release := make(chan struct{}), make(chan struct{})
	werr := make(chan error, 1)
	go func() {
		arts := make([]*Prepared, 5)
		for i := range arts {
			p, err := Prepare(ArticleData{FeedID: feed, FetchedAt: 2000, Title: fmt.Sprintf("held%d", i), Content: "<p>h</p>"}, nil)
			if err != nil {
				werr <- err
				close(inside)
				return
			}
			arts[i] = p
		}
		werr <- w.Write(context.Background(), func(tx *Tx) error {
			if _, err := tx.Append(ctx, 2000, arts, nil); err != nil {
				return err
			}
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	dst := filepath.Join(t.TempDir(), FileName)
	_, err := s.BackupTo(ctx, dst)
	close(release)
	if err := <-werr; err != nil {
		t.Fatalf("the writer: %v", err)
	}
	if err != nil {
		t.Fatalf("BackupTo under another process's write lock: %v", err)
	}
	c := openAt(t, filepath.Dir(dst), Options{})
	if got := ids(t, c); !slices.Equal(got, base) {
		t.Errorf("copy ids = %v, want the %d committed ones %v and none of the held five", got, len(base), base)
	}
	if n := len(ids(t, s)); n != len(base)+5 {
		t.Errorf("store holds %d articles after the writer committed, want %d", n, len(base)+5)
	}
}

// Review Focus 3: BackupTo never overwrites. An existing target — a file
// with bytes, and an empty one, which SQLite's VACUUM INTO itself would
// accept — is refused with fs.ErrExist before any work and left as it was,
// with nothing written beside it.
func TestBackupToRefusesAnExistingFile(t *testing.T) {
	s := openT(t, Options{})
	phase(t, s, 1000, addFeed(t, s, "https://a.example/f"), "one")
	dir := t.TempDir()
	for i, prior := range [][]byte{[]byte("an earlier backup"), {}} {
		dst := filepath.Join(dir, fmt.Sprintf("b%d.db", i))
		if err := os.WriteFile(dst, prior, 0o600); err != nil {
			t.Fatal(err)
		}
		n, err := s.BackupTo(ctx, dst)
		if !errors.Is(err, fs.ErrExist) || n != 0 {
			t.Errorf("BackupTo over a %d-byte file = %d, %v; want fs.ErrExist", len(prior), n, err)
		}
		if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, prior) {
			t.Errorf("the existing %d-byte file is now %q (%v)", len(prior), got, err)
		}
	}
	requireEntries(t, dir, "b0.db", "b1.db")
}

// requireEntries fails unless dir holds exactly names.
func requireEntries(t *testing.T, dir string, names ...string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, names) {
		t.Errorf("%s holds %q, want %q", dir, got, names)
	}
}

// onClaim sets the backupClaimed seam to fn for one test.
func onClaim(t *testing.T, fn func(tmp string)) {
	t.Helper()
	backupClaimed = fn
	t.Cleanup(func() { backupClaimed = nil })
}

// failLinks makes the publish's hard link fail as a filesystem without hard
// links does (EPERM, FAT's answer), for one test.
func failLinks(t *testing.T) {
	t.Helper()
	saved := linkFile
	linkFile = func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EPERM}
	}
	t.Cleanup(func() { linkFile = saved })
}

// holdWriteConn holds s's one write connection in an open write transaction
// until the returned release runs (also a cleanup), so a BackupTo of s waits
// for it after its claim and before VACUUM INTO.
func holdWriteConn(t *testing.T, s *Store) (release func()) {
	t.Helper()
	inside, done := make(chan struct{}), make(chan struct{})
	errc := make(chan error, 1)
	go func() {
		errc <- s.Write(context.Background(), func(*Tx) error { close(inside); <-done; return nil })
	}()
	select {
	case <-inside:
	case err := <-errc:
		t.Fatalf("holdWriteConn: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(done)
			if err := <-errc; err != nil {
				t.Errorf("holdWriteConn: %v", err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// Review Focus 3, the publish: a target that appears after BackupTo checked
// for one (another backup into the same DIR, say) is refused when the copy is
// published, on a filesystem with hard links (the link never replaces a
// file) and on one without (the rename's check). It keeps its bytes, and the
// finished temporary copy is removed.
func TestBackupToRefusesATargetMadeAfterItsCheck(t *testing.T) {
	s := openT(t, Options{})
	phase(t, s, 1000, addFeed(t, s, "https://a.example/f"), "one", "two")
	for _, links := range []bool{true, false} {
		t.Run(fmt.Sprintf("links=%t", links), func(t *testing.T) {
			if !links {
				failLinks(t)
			}
			dir := t.TempDir()
			dst := filepath.Join(dir, FileName)
			onClaim(t, func(string) {
				if err := os.WriteFile(dst, []byte("another backup"), 0o600); err != nil {
					t.Error(err)
				}
			})
			if _, err := s.BackupTo(ctx, dst); !errors.Is(err, fs.ErrExist) {
				t.Errorf("BackupTo onto a target made after its check = %v, want fs.ErrExist", err)
			}
			if got, _ := os.ReadFile(dst); string(got) != "another backup" {
				t.Errorf("the target made after the check now holds %d bytes", len(got))
			}
			requireEntries(t, dir, FileName)
		})
	}
}

// Where hard links fail (FAT, some network shares), BackupTo publishes the
// copy by a rename after checking the name again: the copy arrives whole, the
// temporary name is gone, and the copy is the store's.
func TestBackupToRenamesWhereHardLinksFail(t *testing.T) {
	s := openT(t, Options{})
	seedNoisy(t, s, addFeed(t, s, "https://a.example/f"), 30, 10, 300, 1000)
	failLinks(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, FileName)
	n, err := s.BackupTo(ctx, dst)
	if err != nil {
		t.Fatalf("BackupTo where links fail: %v", err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Size() != n {
		t.Fatalf("BackupTo = %d bytes; the file: %v, %v", n, fi, err)
	}
	requireEntries(t, dir, FileName)
	c := openAt(t, dir, Options{})
	if got, want := ids(t, c), ids(t, s); !slices.Equal(got, want) {
		t.Errorf("copy ids = %v, want %v", got, want)
	}
	requireClean(t, c)
}

// A BackupTo that fails after claiming its temporary file removes it, and
// nothing is left at the target (Q6): a context cancelled before the call,
// and one cancelled after the claim while BackupTo waits for the write
// connection a transaction holds, each leave the directory empty.
func TestBackupToLeavesNoFileWhenItFails(t *testing.T) {
	s := openT(t, Options{})
	phase(t, s, 1000, addFeed(t, s, "https://a.example/f"), "one")
	dir := t.TempDir()
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.BackupTo(cctx, filepath.Join(dir, FileName)); !errors.Is(err, context.Canceled) {
		t.Fatalf("BackupTo on a cancelled context = %v, want context.Canceled", err)
	}
	requireEntries(t, dir)

	release := holdWriteConn(t, s)
	cctx, cancel = context.WithCancel(ctx)
	defer cancel()
	claimed := make(chan string, 1)
	onClaim(t, func(tmp string) { claimed <- tmp })
	res := make(chan error, 1)
	go func() { _, err := s.BackupTo(cctx, filepath.Join(dir, FileName)); res <- err }()
	tmp := <-claimed
	if _, err := os.Stat(tmp); err != nil {
		t.Errorf("the claimed temporary file: %v", err)
	}
	cancel()
	err := <-res // the write connection is still held: only the cancel ends the wait
	release()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("BackupTo cancelled after its claim = %v, want context.Canceled", err)
	}
	requireEntries(t, dir)
}

// ReferencedAssetKeys lists the snapshot's live keys (n > 0), sorted, and
// opens the file read-only: the snapshot's bytes are the same afterwards and
// nothing is created beside it.
func TestReferencedAssetKeysListsLiveKeysOnly(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	k1, k2, k0 := assetKey(2), assetKey(1), assetKey(3)
	appendAt(t, s, 1000, nil,
		ArticleData{FeedID: feed, Title: "a", Content: `<p><img src="` + k1 + `"><img src="` + k2 + `"></p>`},
		ArticleData{FeedID: feed, Title: "b", Content: `<p><img src="` + k1 + `"></p>`})
	exec(t, s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 0, NULL, 1)`, k0)

	dst := filepath.Join(t.TempDir(), FileName)
	if _, err := s.BackupTo(ctx, dst); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ReferencedAssetKeys(ctx, dst)
	if err != nil {
		t.Fatalf("ReferencedAssetKeys: %v", err)
	}
	if want := []string{k2, k1}; !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v (sorted, the zero-ref %s left out)", keys, want, k0)
	}
	if after, _ := os.ReadFile(dst); !bytes.Equal(after, before) {
		t.Error("ReferencedAssetKeys changed the snapshot")
	}
	if ents, _ := os.ReadDir(filepath.Dir(dst)); len(ents) != 1 {
		t.Errorf("the snapshot's dir holds %d entries after the listing, want drr.db alone", len(ents))
	}
}
