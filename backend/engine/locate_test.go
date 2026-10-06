package engine

import (
	"bytes"
	"compress/gzip"
	"path/filepath"
	"regexp"
	"testing"
)

func locate(t *testing.T, s *Store, id int64) (Place, Located) {
	t.Helper()
	var (
		p Place
		l Located
	)
	mustRead(t, s, func(tx *Tx) (err error) { p, l, err = tx.Locate(ctx, id); return err })
	return p, l
}

// Spec §3.5: a row is Found at its member's place; a missing id at or below
// last_id is Gone (410), above it Missing (404); an empty store has no Gone id.
func TestLocateBoundaries(t *testing.T) {
	s := openT(t, Options{})
	for _, id := range []int64{0, 1, MaxCursorID} {
		if _, l := locate(t, s, id); l != Missing {
			t.Errorf("empty store: Locate(%d) = %d, want Missing", id, l)
		}
	}
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "zero", "one", "two") // ids 0, 1, 2
	rows := articleRows(t, s)
	for i, id := range r.IDs {
		p, l := locate(t, s, id)
		want := Place{Pack: rows[i].Pack, Off: rows[i].Off, Len: rows[i].Len}
		if l != Found || p != want {
			t.Errorf("Locate(%d) = %+v, %d; want %+v, Found", id, p, l, want)
		}
	}
	exec(t, s, `DELETE FROM articles WHERE id IN (0, 2)`) // last_id stays 2
	for id, want := range map[int64]Located{0: Gone, 1: Found, 2: Gone, 3: Missing, MaxCursorID: Missing, -1: Missing} {
		if _, l := locate(t, s, id); l != want {
			t.Errorf("after deleting 0 and 2: Locate(%d) = %d, want %d", id, l, want)
		}
	}
}

// Locate's place reads back the exact member ReadMember serves.
func TestLocateNamesTheMember(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "a", "b")
	p, _ := locate(t, s, r.IDs[1])
	m, err := s.ReadMember(p.Pack, p.Off, p.Len)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MemberJSON(m)
	if err != nil || string(raw) != `{"f":0,"a":1000,"t":"b","c":"<p>b</p>"}` {
		t.Errorf("MemberJSON = %s, %v", raw, err)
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
