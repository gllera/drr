package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// articleReq is GET /api/article/<id> with the test store's i and, when
// encoding is not "-", that Accept-Encoding header.
func articleReq(t *testing.T, h http.Handler, id, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", withI(t, "/api/article/"+id), nil)
	req.Host = "localhost"
	if encoding != "-" {
		req.Header.Set("Accept-Encoding", encoding)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// storedMember is article id's raw member: its bodies row, read by SQL on a
// second connection (D74, D77).
func storedMember(t *testing.T, id int64) []byte {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	var m []byte
	if err := conn.QueryRowContext(ctx, `SELECT body FROM bodies WHERE id = ?`, id).Scan(&m); err != nil {
		t.Fatalf("article %d: %v", id, err)
	}
	return m
}

// The id grammar is D57's (400 for anything but canonical decimal in [0,
// 2^53−1]); a missing row is 410 at or below last_id and 404 above it, and
// every id on an empty store is 404 (spec §3.5). Errors are no-store.
func TestArticleStatuses(t *testing.T) {
	seedReaderFixture(t)
	h := newMux()
	for _, c := range []struct {
		id   string
		want int
		msg  string
	}{
		{"0", http.StatusOK, ""},
		{"11", http.StatusOK, ""},
		{"12", http.StatusGone, "gone"},
		{"13", http.StatusNotFound, "not found"},
		{"9007199254740991", http.StatusNotFound, "not found"},
		{"9007199254740992", http.StatusBadRequest, "invalid id"},
		{"x", http.StatusBadRequest, "invalid id"},
		{"-1", http.StatusBadRequest, "invalid id"},
		{"007", http.StatusBadRequest, "invalid id"},
		{"1.0", http.StatusBadRequest, "invalid id"},
	} {
		rec := articleReq(t, h, c.id, "gzip")
		if rec.Code != c.want {
			t.Errorf("article %s = %d (%s), want %d", c.id, rec.Code, rec.Body, c.want)
			continue
		}
		if c.want == http.StatusOK {
			continue
		}
		if msg := errMsg(t, rec); !strings.Contains(msg, c.msg) {
			t.Errorf("article %s: error %q, want %q", c.id, msg, c.msg)
		}
		if cc := rec.Result().Header.Get("Cache-Control"); cc != "no-store" {
			t.Errorf("article %s: Cache-Control %q, want no-store", c.id, cc)
		}
	}
	setupTestDB(t) // an empty store: no id was ever allocated
	if rec := articleReq(t, newMux(), "0", "gzip"); rec.Code != http.StatusNotFound {
		t.Errorf("article 0 on an empty store = %d, want 404", rec.Code)
	}
}

// A client that accepts gzip gets the member byte for byte with
// Content-Encoding: gzip; any other gets the inflated JSON. Both forms are
// application/json, private and immutable, carry Content-Length and Vary:
// Accept-Encoding, and decode to the stored article.
func TestArticleGzipPassthroughAndIdentity(t *testing.T) {
	seedReaderFixture(t)
	h := newMux()
	member := storedMember(t, 0)
	zr, err := gzip.NewReader(bytes.NewReader(member))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		encoding string
		gzipped  bool
	}{
		{"gzip", true},
		{"gzip, deflate, br, zstd", true},
		{"x-gzip", true},
		{"GZIP;q=0.5", true},
		{"*", true},
		{"-", false},
		{"", false},
		{"identity", false},
		{"br", false},
		{"gzip;q=0", false},
		{"gzip;q=0.000", false},
		{"*;q=0", false},
		{"gzip;q=0, *", false},
		{"gzip;q=x", false},
	} {
		rec := articleReq(t, h, "0", c.encoding)
		h := rec.Result().Header
		want, enc := plain, ""
		if c.gzipped {
			want, enc = member, "gzip"
		}
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) || h.Get("Content-Encoding") != enc {
			t.Errorf("Accept-Encoding %q = %d, Content-Encoding %q, %d bytes; want the %s form", c.encoding, rec.Code,
				h.Get("Content-Encoding"), rec.Body.Len(), map[bool]string{true: "gzip", false: "identity"}[c.gzipped])
		}
		for k, v := range map[string]string{
			"Content-Type":   "application/json",
			"Content-Length": strconv.Itoa(len(want)),
			"Vary":           "Accept-Encoding",
			"Cache-Control":  "private, max-age=31536000, immutable",
		} {
			if h.Get(k) != v {
				t.Errorf("Accept-Encoding %q: %s = %q, want %q", c.encoding, k, h.Get(k), v)
			}
		}
	}
	var ad engine.ArticleData
	if err := jsonx.Unmarshal(plain, &ad); err != nil || ad.Title != "Apple pie" || ad.Content != "<p>news</p>" {
		t.Errorf("article 0 decodes to %+v (%v), want the stored Apple pie", ad, err)
	}
}

// A body that does not inflate is a 500 naming the article for a client that
// needs it inflated, logged and never cached (D55, D59); a gzip client gets
// the stored bytes as they are, since the server never inflates for it (D58).
func TestArticleCorruptBody(t *testing.T) {
	seedReaderFixture(t)
	storeSQL(t, `UPDATE bodies SET body = x'00' WHERE id = 0`)
	logs := captureLogs(t)
	rec := articleReq(t, newMux(), "0", "-")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(errMsg(t, rec), "article 0: ") {
		t.Fatalf("a corrupt body, identity = %d %q, want 500 naming the article", rec.Code, rec.Body)
	}
	if rec.Result().Header.Get("Cache-Control") != "no-store" || !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("Cache-Control %q, logs %q: want no-store and an error line", rec.Result().Header.Get("Cache-Control"), logs)
	}
	rec = articleReq(t, newMux(), "0", "gzip")
	h := rec.Result().Header
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), []byte{0}) || h.Get("Content-Encoding") != "gzip" || h.Get("Content-Length") != "1" {
		t.Errorf("a corrupt body, gzip = %d, Content-Encoding %q, Content-Length %q, body %x; want the stored byte as is",
			rec.Code, h.Get("Content-Encoding"), h.Get("Content-Length"), rec.Body.Bytes())
	}
}

// D158: an article whose summary is queued may change, so it is
// served no-cache; once SetSummary lands, or if it was never queued, it is
// immutable again (D59).
func TestArticleCacheWhileQueued(t *testing.T) {
	news, _, _ := seedReaderFixture(t)
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := newMux()
	const immutable = "private, max-age=31536000, immutable"
	cc := func(id string) string { return articleReq(t, h, id, "gzip").Result().Header.Get("Cache-Control") }
	if got := cc("0"); got != immutable {
		t.Errorf("never queued: Cache-Control %q, want %q", got, immutable)
	}
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		return tx.QueueSummaries(ctx, int64(news.id), 1000, []int64{0})
	}); err != nil {
		t.Fatal(err)
	}
	if got := cc("0"); got != "private, no-cache" {
		t.Errorf("queued: Cache-Control %q, want private, no-cache", got)
	}
	if got := cc("2"); got != immutable {
		t.Errorf("another article: Cache-Control %q, want %q", got, immutable)
	}
	var (
		member           []byte
		oldSize, newSize int64
	)
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		if _, err := tx.RecordBatch(ctx, engine.AIBatch{ID: "b", Kind: "summary"}, []int64{0}); err != nil {
			return err
		}
		old, _, err := tx.Body(ctx, 0)
		if err != nil {
			return err
		}
		var ad engine.ArticleData
		if ad, oldSize, err = engine.DecodeMember(old); err != nil {
			return err
		}
		if member, newSize, err = engine.SummarizedMember(ad, "<p>sum</p>", nil); err != nil {
			return err
		}
		ok, err := tx.SetSummary(ctx, "b", 0, oldSize, member, newSize)
		if err == nil && !ok {
			t.Error("SetSummary = false")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := cc("0"); got != immutable {
		t.Errorf("summarized: Cache-Control %q, want %q", got, immutable)
	}
}
