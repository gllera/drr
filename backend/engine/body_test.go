package engine

import (
	"bytes"
	"compress/gzip"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func body(t *testing.T, s *Store, id int64) ([]byte, Located) {
	t.Helper()
	var (
		b []byte
		l Located
	)
	mustRead(t, s, func(tx *Tx) (err error) { b, l, err = tx.Body(ctx, id); return err })
	return b, l
}

// Spec §3.5 and D74, the storage-collapse spec §2.2: a row is Found with its
// body, the exact bytes Prepare produced; a missing id at or below last_id is
// Gone (410), above it Missing (404), and so is a negative id; an empty store
// has no Gone id.
func TestBodyFoundGoneMissing(t *testing.T) {
	s := openT(t, Options{})
	for _, id := range []int64{0, 1, -1, MaxCursorID} {
		if b, l := body(t, s, id); l != Missing || b != nil {
			t.Errorf("empty store: Body(%d) = %d bytes, %d; want Missing", id, len(b), l)
		}
	}
	feed := addFeed(t, s, "https://a.example/f")
	titles := []string{"zero", "one", "two"}
	r := phase(t, s, 1000, feed, titles...) // ids 0, 1, 2
	for i, id := range r.IDs {
		want := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1000, Title: titles[i], Content: "<p>" + titles[i] + "</p>"})
		if b, l := body(t, s, id); l != Found || !bytes.Equal(b, want.Member) {
			t.Errorf("Body(%d) = %d bytes, %d; want Found with Prepare's %d-byte member", id, len(b), l, len(want.Member))
		}
	}
	exec(t, s, `DELETE FROM articles WHERE id IN (0, 2)`) // last_id stays 2
	for id, want := range map[int64]Located{0: Gone, 1: Found, 2: Gone, 3: Missing, MaxCursorID: Missing, -1: Missing} {
		if b, l := body(t, s, id); l != want || (l != Found && b != nil) {
			t.Errorf("after deleting 0 and 2: Body(%d) = %d bytes, %d; want %d", id, len(b), l, want)
		}
	}
}

// The body is the member /api/article serves: it inflates to the record's
// JSON, byte for byte.
func TestBodyIsTheMember(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "a", "b")
	b, _ := body(t, s, r.IDs[1])
	raw, err := MemberJSON(b)
	if err != nil || string(raw) != `{"f":0,"a":1000,"t":"b","c":"<p>b</p>"}` {
		t.Errorf("MemberJSON = %s, %v", raw, err)
	}
}

// A body that will not inflate is Article's error, naming the id; Body still
// returns its bytes (the route decides what to serve).
func TestArticleOfACorruptBodyIsAnError(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "broken")
	corruptBody(t, s, r.IDs[0])
	err := s.Read(ctx, func(tx *Tx) error { _, _, err := tx.Article(ctx, r.IDs[0]); return err })
	if err == nil || !strings.HasPrefix(err.Error(), "article 0: ") {
		t.Errorf("Article of a corrupt body = %v, want an error naming article 0", err)
	}
	if b, l := body(t, s, r.IDs[0]); l != Found || len(b) == 0 {
		t.Errorf("Body of a corrupt body = %d bytes, %d; want Found", len(b), l)
	}
}

func TestMemberJSON(t *testing.T) {
	ad := ArticleData{FeedID: 4, FetchedAt: 9, Title: "<t>", Content: "<p>&</p>"}
	p := prepT(t, ad)
	want, _ := EncodeMember(ad)
	got, err := MemberJSON(p.Member)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("MemberJSON = %s, %v; want the member's JSON %s byte for byte", got, err, want)
	}
	var two bytes.Buffer
	two.Write(p.Member)
	two.Write(p.Member)
	for name, m := range map[string][]byte{
		"truncated":      p.Member[:len(p.Member)-3],
		"trailing bytes": append(append([]byte{}, p.Member...), 'x'),
		"two members":    two.Bytes(),
		"not gzip":       []byte(`{"f":1}`),
		"empty":          nil,
	} {
		if _, err := MemberJSON(m); err == nil {
			t.Errorf("MemberJSON(%s) succeeded", name)
		}
	}
	// A member written by another gzip writer (a header with a name) still
	// inflates: the format, not the bytes, is the contract.
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Name = "x.json"
	_, _ = zw.Write(want)
	_ = zw.Close()
	if got, err := MemberJSON(b.Bytes()); err != nil || !bytes.Equal(got, want) {
		t.Errorf("MemberJSON(named header) = %s, %v", got, err)
	}
}

// Instance is settings.instance as Open read it, and differs per database.
func TestStoreInstance(t *testing.T) {
	a, b := openT(t, Options{}), openT(t, Options{})
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a.Instance()) {
		t.Errorf("Instance = %q, want 32 hex digits", a.Instance())
	}
	if st := settingsOf(t, a); st.Instance != a.Instance() {
		t.Errorf("Instance = %q, settings.instance = %q", a.Instance(), st.Instance)
	}
	if a.Instance() == b.Instance() {
		t.Error("two stores share an instance")
	}
	dir := a.Dir()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if again := openAt(t, dir, Options{}); again.Instance() != settingsOf(t, again).Instance {
		t.Error("a reopened store reports another instance")
	}
}

func TestAssetPath(t *testing.T) {
	dir := t.TempDir()
	key := "assets/ab/0123456789abcdef.webp"
	if p, err := AssetPath(dir, key); err != nil || p != filepath.Join(dir, "assets", "ab", "0123456789abcdef.webp") {
		t.Errorf("AssetPath(%q) = %q, %v", key, p, err)
	}
	for _, bad := range []string{
		"", "drr.db", "drr.db-wal", "packs/0.gz", "assets/", "assets/ab/../../drr.db", "/etc/passwd",
		"assets/AB/0123456789abcdef.webp", "assets/ab/0123456789abcdef/x", "assets/ab/0123456789abcde.webp",
		"assets/ab/0123456789abcdef.we/bp", "./assets/ab/0123456789abcdef",
	} {
		if p, err := AssetPath(dir, bad); err == nil {
			t.Errorf("AssetPath(%q) = %q, want an error", bad, p)
		}
	}
}

func TestAssetPathRefusesNonKeys(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{
		"drr.db", "drr.db-wal", "packs/0.gz", "../x", "/etc/passwd",
		"assets/zz/0123456789abcdef.webp", "assets/../drr.db", "assets/aa/0123456789abcdef/../../../drr.db", "",
	} {
		if p, err := assetPath(dir, key); err == nil {
			t.Errorf("assetPath(%q) = %q, want a refusal", key, p)
		}
	}
	p, err := assetPath(dir, "assets/aa/0123456789abcdef.webp")
	if err != nil || p != filepath.Join(dir, "assets", "aa", "0123456789abcdef.webp") {
		t.Errorf("assetPath(valid key) = %q, %v", p, err)
	}
}
