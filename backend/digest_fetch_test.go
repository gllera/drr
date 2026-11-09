package main

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/aitx"
	"drr/engine"
	"drr/ingest"
	"drr/internal/jsonx"
)

// D159: the #digest feed's fetch in drr serve (spec §5.2, §5.3,
// §5.5). At its due time a cycle sends one Message Batches request over the
// feed's window and records it in the ledger; the next cycles poll it, and the
// one that finds it ended stores the edition and moves the feed's checkpoint
// in the same commit. Whole cycles through runFetch, over real SQLite and the
// fake Batches API (batchAPI: tests never reach the real one), with the
// digest's clock (digestNow) moved by the test.

// digestAltSpec is digestSpec with another prompt: a changed transform.
var digestAltSpec = strings.Replace(digestSpec, "Write the digest.", "Write the digest, briefly.", 1)

// digestFixture is a store with the digest transform, the Batches API and the
// digest engine of drr serve against it, two source feeds (tags spanish and
// english), and the digest's clock at base: a UTC midnight a week before the
// real one, so that every due instant a test reaches is in the real past (a
// fetch never dates an item after its own clock).
type digestFixture struct {
	db     *testDB
	api    *batchAPI
	base   time.Time
	es, en *Feed
}

func newDigestFixture(t *testing.T) *digestFixture {
	t.Helper()
	db, _ := setupTestDB(t)
	captureLogs(t) // the fetch's own lines stay out of a -v run; a test that reads them captures its own
	seedDigestTransform(t, "digest", digestSpec)
	api := newBatchAPI(t)
	useDigest(t, api.srv.URL)
	procDigestServe = true
	t.Cleanup(func() { digestNow = time.Now })
	x := &digestFixture{db: db, api: api, base: time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -7)}
	x.es = &Feed{Title: "Uno", URL: "https://example.com/uno.xml", Tag: "spanish"}
	x.en = &Feed{Title: "One", URL: "https://example.com/one.xml", Tag: "english"}
	seedFeed(t, db, x.es)
	seedFeed(t, db, x.en)
	x.clock(0)
	return x
}

// clock sets the digest's clock to base plus d.
func (x *digestFixture) clock(d time.Duration) { x.at(x.base.Add(d)) }

// at sets the digest's clock to at.
func (x *digestFixture) at(at time.Time) { digestNow = func() time.Time { return at } }

// day is the date of base plus n days, as an edition names it.
func (x *digestFixture) day(n int) string { return x.base.AddDate(0, 0, n).Format("2006-01-02") }

// due is the due instant of the edition of base plus n days (07:00 UTC).
func (x *digestFixture) due(n int) time.Time { return x.base.AddDate(0, 0, n).Add(7 * time.Hour) }

// digestFeed adds a #digest feed over tags, due at 07:00 UTC, with pipe as
// its own pipe (none: the default recipe's).
func (x *digestFixture) digestFeed(t *testing.T, title, tags string, pipe ...string) *Feed {
	t.Helper()
	f := &Feed{Title: title, URL: "digest:" + tags + "?lang=Spanish&at=07:00", Tag: "digest",
		Ingest: ingest.Digest, Pipe: pipe}
	seedFeed(t, x.db, f)
	return f
}

// seeded sets each feed's checkpoint as its first fetch before base's 07:00
// would: (-1, yesterday's due instant), yesterday published and nothing
// fetched by then.
func (x *digestFixture) seeded(t *testing.T, feeds ...*Feed) {
	t.Helper()
	for _, f := range feeds {
		setDigestCheckpoint(t, f, -1, x.due(-1))
	}
}

// put stores one article per title in f, fetched at base plus d (or at the
// store's fetched_at, when that is later), and returns their ids.
func (x *digestFixture) put(t *testing.T, f *Feed, d time.Duration, titles ...string) []int64 {
	t.Helper()
	var ids []int64
	stamp := x.base.Add(d).Unix()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		live, err := db.FeedByID(ctx, f.id)
		if err != nil {
			return err
		}
		gz := gzip.NewWriter(io.Discard)
		preps := make([]*engine.Prepared, len(titles))
		for i, title := range titles {
			it := &Item{Feed: live, Title: title, Link: "https://example.com/" + title,
				Content: "<p>" + title + " body</p>"}
			if preps[i], err = engine.Prepare(it.articleData(stamp), gz); err != nil {
				return err
			}
		}
		r, err := db.Tx().Append(ctx, stamp, preps, nil)
		ids = r.IDs
		return err
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	return ids
}

// cycle runs one whole fetch cycle over feeds.
func (x *digestFixture) cycle(t *testing.T, feeds ...*Feed) {
	t.Helper()
	o := &FetchCmd{}
	for _, f := range feeds {
		o.only = append(o.only, f.id)
	}
	if _, err := o.runFetch(ctx, newFetchClient(2), nil); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}
}

// sent adds the digest feed of tag spanish (with pipe), runs its first
// fetch at 01:00, which seeds its checkpoint, adds two spanish articles and an
// english one fetched at 05:00, and runs the cycle at 07:00 that sends its
// batch, msgbatch_1. It returns the feed and the spanish ids.
func (x *digestFixture) sent(t *testing.T, pipe ...string) (*Feed, []int64) {
	t.Helper()
	dg := x.digestFeed(t, "Resumen", "spanish", pipe...)
	x.clock(time.Hour)
	x.cycle(t, dg) // the first fetch seeds the checkpoint: yesterday is published
	ids := x.put(t, x.es, 5*time.Hour, "Alfa", "Beta")
	x.put(t, x.en, 5*time.Hour, "Gamma")
	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	if open := openDigestBatches(t); len(open) != 1 || open[0].ID != "msgbatch_1" {
		t.Fatalf("ledger %+v, want msgbatch_1 open", open)
	}
	return dg, ids
}

// header is the header of a spanish window of base's day n sent at its due
// instant over a period from from (D164), with no previous
// edition.
func (x *digestFixture) header(n int, from time.Time) aitx.Header {
	return aitx.Header{Lang: "Spanish", Date: x.day(n), From: from, To: x.due(n)}
}

// coversLine is the header's period line from from to to (D164).
func coversLine(from, to time.Time) string {
	const layout = "2006-01-02 15:04"
	return fmt.Sprintf("Covers: the articles fetched from %s to %s UTC\n", from.UTC().Format(layout), to.UTC().Format(layout))
}

// end ends batch id with f's one result.
func (x *digestFixture) end(id, result string) { x.api.set(id, "ended", result) }

// estimate is the reservation of f's request over the spanish articles
// titled titles, fed by Uno at base's day and sent at its due instant by a
// feed seeded the day before (its window's period, D164), as
// DigestRequest makes it.
func (x *digestFixture) estimate(t *testing.T, f *Feed, titles ...string) int64 {
	t.Helper()
	tr, err := aitx.Parse("digest", []byte(digestSpec))
	if err != nil {
		t.Fatal(err)
	}
	var arts []aitx.WindowArticle
	for _, title := range titles {
		arts = append(arts, aitx.WindowArticle{Feed: "Uno", Title: title, Text: title + " body"})
	}
	w, err := x.header(0, x.due(-1)).Compose(arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	req, err := procDigest.DigestRequest(tr, digestCustomID(f.id), w)
	if err != nil {
		t.Fatal(err)
	}
	return req.Estimate
}

// plant records an open digest batch with spec (a value marshalled, or a raw
// string), sent at sentAt.
func plant(t *testing.T, id string, spec any, reserved int64, sentAt time.Time) {
	t.Helper()
	raw, ok := spec.(string)
	if !ok {
		raw = string(mustJSON(t, spec))
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, engine.AIBatch{ID: id, Kind: digestBatchKind, Spec: raw,
			SentAt: sentAt.Unix(), Reserved: reserved}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func openIDs(t *testing.T) []string {
	t.Helper()
	var ids []string
	for _, ob := range openDigestBatches(t) {
		ids = append(ids, ob.ID)
	}
	return ids
}

// liveFeed is f as the store holds it now.
func liveFeed(t *testing.T, f *Feed) *Feed {
	t.Helper()
	var out *Feed
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		out, err = db.FeedByID(ctx, f.id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func openDigestBatches(t *testing.T) []engine.AIBatch {
	t.Helper()
	var out []engine.AIBatch
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		out, err = db.Tx().OpenBatches(ctx, digestBatchKind)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func specOf(t *testing.T, ob engine.AIBatch) digestBatchSpec {
	t.Helper()
	var s digestBatchSpec
	if err := jsonx.Unmarshal([]byte(ob.Spec), &s); err != nil {
		t.Fatalf("spec of %s: %v", ob.ID, err)
	}
	return s
}

func checkpointOf(t *testing.T, f *Feed) (cp engine.Checkpoint, ok bool) {
	t.Helper()
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		cp, ok, err = digestCheckpoint(ctx, db, f.id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return cp, ok
}

// stillSeeded fails the test unless f's checkpoint is still the seed sent's
// first fetch wrote, (-1, yesterday's due instant): nothing moved it.
func (x *digestFixture) stillSeeded(t *testing.T, f *Feed) {
	t.Helper()
	if cp, ok := checkpointOf(t, f); !ok || cp.ID != -1 || cp.At != x.due(-1).Unix() {
		t.Errorf("checkpoint %+v (%v), want the seed (-1, %d) unmoved", cp, ok, x.due(-1).Unix())
	}
}

func setDigestCheckpoint(t *testing.T, f *Feed, id int64, at time.Time) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, _, err := db.Tx().SetCheckpoint(ctx, digestCheckpointName(f.id), id, at.Unix())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func attemptsOf(t *testing.T, f *Feed) engine.DigestAttempts {
	t.Helper()
	var a engine.DigestAttempts
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		a, err = db.Tx().DigestAttempts(ctx, f.id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return a
}

func editionsOf(t *testing.T, f *Feed) []engine.ArticleData {
	t.Helper()
	var out []engine.ArticleData
	for _, a := range storedArticles(t) {
		if a.FeedID == f.id {
			out = append(out, a)
		}
	}
	return out
}

func storedDigestTokens(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := withDB(true, func(ctx context.Context, db *DB) (err error) {
		n, err = db.Tx().AddDayTokens(ctx, "digest", procDigest.Status().Day, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// digestAnswer is an answer to digestSpec citing refs, the window's numbers
// (any JSON value: a bad ref is one).
func digestAnswer(t *testing.T, refs ...any) string {
	t.Helper()
	stories := []any{}
	for i, r := range refs {
		stories = append(stories, map[string]any{"claim": fmt.Sprintf("Historia %d", i+1), "ref": r})
	}
	return string(mustJSON(t, map[string]any{"top": "Lo esencial del día", "stories": stories}))
}

// digestResult is f's result line in a batch: custom_id d<feed id>.
func digestResult(t *testing.T, f *Feed, result map[string]any) string {
	t.Helper()
	return string(mustJSON(t, map[string]any{"custom_id": "d" + strconv.Itoa(f.id), "result": result})) + "\n"
}

// digestSucceeded is f's answer text, with in and out tokens.
func digestSucceeded(t *testing.T, f *Feed, text string, in, out int64) string {
	t.Helper()
	return digestResult(t, f, map[string]any{"type": "succeeded", "message": batchMessage("end_turn", text, in, out)})
}

// linksTo reports whether content links to article id by the reader's route,
// ./#<id>, quoted or not (#minify drops the quotes).
func linksTo(content string, id int64) bool {
	return regexp.MustCompile(fmt.Sprintf(`href="?\./#%d["> ]`, id)).MatchString(content)
}

// requestText is the user message of a create's one request.
func requestText(t *testing.T, c batchCreate) string {
	t.Helper()
	if len(c.Requests) != 1 {
		t.Fatalf("create %s holds %d requests, want 1", c.ID, len(c.Requests))
	}
	msgs, _ := c.Requests[0].Params["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("create %s: messages %v", c.ID, c.Requests[0].Params["messages"])
	}
	content, _ := msgs[0].(map[string]any)["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("create %s: content %v", c.ID, msgs[0])
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

// Before its due time a digest feed sends nothing (the day before is
// published); at 07:00 one cycle sends one batch whose one request, d<feed
// id>, is the window (the spanish articles, oldest first, numbered from 1)
// under the digest's model with adaptive thinking, and the ledger holds its
// spec and its reservation, which the engine holds against the cap. The
// fetch itself stores nothing and records no error.
func TestDigestNotDueThenSends(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	ids := x.put(t, x.es, 5*time.Hour, "Alfa", "Beta")
	last := x.put(t, x.en, 5*time.Hour, "Gamma")[0]
	setDigestCheckpoint(t, dg, -1, x.due(-1))

	x.clock(6*time.Hour + 59*time.Minute)
	x.cycle(t, dg)
	if n := x.api.tried(); n != 0 {
		t.Fatalf("%d creates before the due time, want none", n)
	}
	if f := liveFeed(t, dg); f.FetchError != "" || f.LastOK == 0 {
		t.Fatalf("before the due time: error %q, last ok %d; want a quiet success", f.FetchError, f.LastOK)
	}

	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	creates := x.api.created()
	if len(creates) != 1 || !slices.Equal(creates[0].customIDs(), []string{"d" + strconv.Itoa(dg.id)}) {
		t.Fatalf("creates %+v, want one of d%d", creates, dg.id)
	}
	tr, err := aitx.Parse("digest", []byte(digestSpec))
	if err != nil {
		t.Fatal(err)
	}
	open := openDigestBatches(t)
	if len(open) != 1 || open[0].ID != "msgbatch_1" || open[0].Kind != "digest" || open[0].Reserved <= 0 ||
		open[0].SentAt != x.due(0).Unix() {
		t.Fatalf("ledger %+v, want msgbatch_1 sent at the due time with a reservation", open)
	}
	if got := procDigest.Status().Reserved; got != open[0].Reserved {
		t.Errorf("engine reserves %d, want the ledger's %d", got, open[0].Reserved)
	}
	want := digestBatchSpec{Feed: dg.id, Day: x.day(0), Due: x.due(0).Unix(), After: -1, Upto: last,
		T: transformHash(tr), Transform: "digest", Lang: "Spanish", Arts: []digestArt{
			{ID: ids[0], Feed: "Uno", Title: "Alfa", Link: "https://example.com/Alfa"},
			{ID: ids[1], Feed: "Uno", Title: "Beta", Link: "https://example.com/Beta"},
		}}
	if got := specOf(t, open[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("spec %+v\nwant %+v", got, want)
	}
	// The header names the period, from the checkpoint's at to the send
	// (D164); a first edition has no previous one.
	w, err := x.header(0, x.due(-1)).Compose([]aitx.WindowArticle{
		{ID: ids[0], Feed: "Uno", Title: "Alfa", Text: "Alfa body"},
		{ID: ids[1], Feed: "Uno", Title: "Beta", Text: "Beta body"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := requestText(t, creates[0]); got != w.Text() {
		t.Errorf("request text\n%s\nwant\n%s", got, w.Text())
	}
	p := creates[0].Requests[0].Params
	if think, _ := p["thinking"].(map[string]any); p["model"] != "claude-opus-5-5" || think["type"] != "adaptive" {
		t.Errorf("request model %v thinking %v, want claude-opus-5-5 with adaptive thinking", p["model"], p["thinking"])
	}
	if eds := editionsOf(t, dg); len(eds) != 0 {
		t.Errorf("the send stored %d articles", len(eds))
	}
	if f := liveFeed(t, dg); f.FetchError != "" || f.FailStreak != 0 {
		t.Errorf("after the send: error %q, streak %d", f.FetchError, f.FailStreak)
	}
}

// A new digest feed's first fetch (D159) sends nothing: it seeds
// the checkpoint at the current edition day's due instant, with the newest
// article fetched by then, so that day counts as published. Added at 01:00
// with at=07:00, the day is yesterday's: nothing goes out at 01:00, and at
// 07:00 one batch covers what came after yesterday's 07:00.
func TestDigestNewFeedSeedsThenSendsAtAt(t *testing.T) {
	x := newDigestFixture(t)
	before := x.put(t, x.es, -18*time.Hour, "Ayer")[0]  // yesterday 06:00, before its due instant
	after := x.put(t, x.es, -16*time.Hour, "Anoche")[0] // yesterday 08:00
	dg := x.digestFeed(t, "Resumen", "spanish")

	x.clock(time.Hour)
	x.cycle(t, dg)
	if n := x.api.tried(); n != 0 {
		t.Fatalf("%d creates at the first fetch, want none", n)
	}
	if f := liveFeed(t, dg); f.FetchError != "" || f.LastOK == 0 {
		t.Fatalf("the seeding fetch: error %q, last ok %d; want a quiet success", f.FetchError, f.LastOK)
	}
	if cp, ok := checkpointOf(t, dg); !ok || cp.ID != before || cp.At != x.due(-1).Unix() {
		t.Fatalf("checkpoint %+v (%v), want (%d, yesterday's due %d)", cp, ok, before, x.due(-1).Unix())
	}
	x.clock(3 * time.Hour)
	x.cycle(t, dg) // seeded: still nothing until 07:00
	if n := x.api.tried(); n != 0 {
		t.Fatalf("%d creates before 07:00, want none", n)
	}

	today := x.put(t, x.es, 5*time.Hour, "Hoy")[0]
	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	open := openDigestBatches(t)
	if n := x.api.tried(); n != 1 || len(open) != 1 {
		t.Fatalf("%d creates, ledger %+v; want one batch at 07:00", n, open)
	}
	s := specOf(t, open[0])
	var got []int64
	for _, a := range s.Arts {
		got = append(got, a.ID)
	}
	if s.Day != x.day(0) || s.After != before || !slices.Equal(got, []int64{after, today}) {
		t.Fatalf("spec day %s after %d arts %v; want %s over (%d, …] holding %v",
			s.Day, s.After, got, x.day(0), before, []int64{after, today})
	}
}

// Added after the day's due instant, a digest feed seeds that day as
// published and sends nothing until the next one; its first edition covers
// exactly what came after today's due instant (D159).
func TestDigestNewFeedAfterAtWaitsForTomorrow(t *testing.T) {
	x := newDigestFixture(t)
	before := x.put(t, x.es, 5*time.Hour, "Alfa")[0]
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	if cp, ok := checkpointOf(t, dg); !ok || cp.ID != before || cp.At != x.due(0).Unix() {
		t.Fatalf("checkpoint %+v (%v), want (%d, today's due %d)", cp, ok, before, x.due(0).Unix())
	}
	after := x.put(t, x.es, 9*time.Hour, "Beta")[0]
	for _, at := range []time.Duration{12 * time.Hour, 30*time.Hour + 59*time.Minute} {
		x.clock(at)
		x.cycle(t, dg)
		if n := x.api.tried(); n != 0 {
			t.Fatalf("at +%s: %d creates, want none before tomorrow's 07:00", at, n)
		}
		if f := liveFeed(t, dg); f.FetchError != "" {
			t.Fatalf("at +%s: error %q", at, f.FetchError)
		}
	}

	x.clock(31 * time.Hour)
	x.cycle(t, dg)
	open := openDigestBatches(t)
	if len(open) != 1 {
		t.Fatalf("ledger %+v, want one batch at tomorrow's 07:00", open)
	}
	if s := specOf(t, open[0]); s.Day != x.day(1) || s.After != before || len(s.Arts) != 1 || s.Arts[0].ID != after {
		t.Fatalf("spec %+v, want %s over (%d, …] holding %d alone", s, x.day(1), before, after)
	}
	x.end(open[0].ID, digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.clock(32 * time.Hour)
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 1 || eds[0].Published != x.due(1).Unix() {
		t.Fatalf("editions %+v, want the first, published at %d", eds, x.due(1).Unix())
	}
}

// The first fetch seeds whatever the transform's state: one that is gone
// still fails the fetch, naming it, but the feed's first edition stays the
// next due instant after its first fetch (D159).
func TestDigestSeedsWithMissingTransform(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.Tx().DeleteTransform(ctx, "digest")
	}); err != nil {
		t.Fatal(err)
	}
	x.clock(time.Hour)
	x.cycle(t, dg)
	if f := liveFeed(t, dg); !strings.Contains(f.FetchError, `no stored transform "digest"`) {
		t.Errorf("error %q, want the missing transform", f.FetchError)
	}
	x.stillSeeded(t, dg)
	if n := x.api.tried(); n != 0 {
		t.Errorf("%d creates, want none", n)
	}
}

// A batch still in progress gives nothing. The cycle that finds it ended
// stores one article: the rendered edition, titled by default, published at
// the due instant, with no link. Its commit moves the checkpoint to (Upto,
// due), closes the ledger row and deletes the attempts row; the usage is
// counted and saved. The next cycle of the same day sends nothing.
func TestDigestPublishesWhenEnded(t *testing.T) {
	x := newDigestFixture(t)
	dg, ids := x.sent(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().AddDigestAttempt(ctx, dg.id, x.day(0)) // an earlier failure of the day
		return err
	}); err != nil {
		t.Fatal(err)
	}
	spec := specOf(t, openDigestBatches(t)[0])

	x.clock(7*time.Hour + 5*time.Minute)
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 0 || len(openDigestBatches(t)) != 1 {
		t.Fatalf("in progress: %d editions, ledger %+v", len(eds), openDigestBatches(t))
	}

	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 2, 1), 1000, 200))
	x.clock(7*time.Hour + 10*time.Minute)
	x.cycle(t, dg)

	eds := editionsOf(t, dg)
	if len(eds) != 1 {
		t.Fatalf("%d editions, want 1", len(eds))
	}
	ed := eds[0]
	if ed.Title != "Digest — "+x.day(0) || ed.Published != x.due(0).Unix() || ed.Link != "" {
		t.Errorf("edition title %q published %d link %q; want the default title, %d and no link",
			ed.Title, ed.Published, ed.Link, x.due(0).Unix())
	}
	for _, s := range []string{"Lo esencial del día", ">Beta<", ">Alfa<"} {
		if !strings.Contains(ed.Content, s) {
			t.Errorf("edition content %q lacks %q", ed.Content, s)
		}
	}
	for _, id := range ids {
		if !linksTo(ed.Content, id) {
			t.Errorf("edition content %q has no link to article %d", ed.Content, id)
		}
	}
	if strings.Index(ed.Content, ">Beta<") > strings.Index(ed.Content, ">Alfa<") {
		t.Errorf("stories out of the answer's order: %q", ed.Content)
	}
	if cp, ok := checkpointOf(t, dg); !ok || cp.ID != spec.Upto || cp.At != x.due(0).Unix() {
		t.Errorf("checkpoint %+v (%v), want (%d, %d)", cp, ok, spec.Upto, x.due(0).Unix())
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want the row gone", a)
	}
	if f := liveFeed(t, dg); f.FetchError != "" || f.FailStreak != 0 {
		t.Errorf("error %q, streak %d", f.FetchError, f.FailStreak)
	}
	if st := procDigest.Status(); st.DayTokens != 1200 || st.Reserved != 0 {
		t.Errorf("day tokens %d, reserved %d; want 1200 and none held", st.DayTokens, st.Reserved)
	}
	if n := storedDigestTokens(t); n != 1200 {
		t.Errorf("stored digest tokens %d, want 1200", n)
	}

	x.clock(12 * time.Hour)
	x.cycle(t, dg)
	if n := x.api.tried(); n != 1 {
		t.Errorf("%d creates, want the one: the day is published", n)
	}
	if eds := editionsOf(t, dg); len(eds) != 1 {
		t.Errorf("%d editions after the next cycle, want 1", len(eds))
	}
	assertStoreClean(t)
}

// Review Focus 1: a new process with the same store holds the open batch's
// reservation from its first cycle on, sends no second batch and publishes
// the first when it ends.
func TestDigestResumesOpenBatchAfterRestart(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	reserved := openDigestBatches(t)[0].Reserved

	// The restart: the store closed, a new engine that reserves nothing yet.
	closeStore()
	resetDigestProc()
	useDigest(t, x.api.srv.URL)
	procDigestServe = true

	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	if n := x.api.tried(); n != 1 {
		t.Fatalf("%d creates after the restart, want the first alone", n)
	}
	if got := procDigest.Status().Reserved; got != reserved {
		t.Errorf("the new engine reserves %d, want the ledger's %d", got, reserved)
	}
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 900, 100))
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 1 {
		t.Fatalf("%d editions, want 1", len(eds))
	}
	if n := x.api.tried(); n != 1 || len(openDigestBatches(t)) != 0 {
		t.Errorf("%d creates, ledger %+v; want one create and an empty ledger", n, openDigestBatches(t))
	}
}

// Review Focus 2: two digest feeds due at the same minute, the same
// transform over different tags, each get their own batch, edition and
// checkpoint, with no story of the other's window.
func TestDigestTwoFeedsSameMinute(t *testing.T) {
	x := newDigestFixture(t)
	es := x.digestFeed(t, "Resumen", "spanish")
	en := x.digestFeed(t, "Summary", "english")
	x.seeded(t, es, en)
	esIDs := x.put(t, x.es, 5*time.Hour, "Alfa", "Beta")
	enIDs := x.put(t, x.en, 5*time.Hour, "Gamma")
	x.clock(7 * time.Hour)
	x.cycle(t, es, en)

	creates := x.api.created()
	if len(creates) != 2 {
		t.Fatalf("%d creates, want 2", len(creates))
	}
	batchOf := map[int]string{}
	for _, ob := range openDigestBatches(t) {
		s := specOf(t, ob)
		var want []int64
		switch s.Feed {
		case es.id:
			want = esIDs
		case en.id:
			want = enIDs
		default:
			t.Fatalf("batch %s for feed %d", ob.ID, s.Feed)
		}
		var got []int64
		for _, a := range s.Arts {
			got = append(got, a.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("feed %d's window %v, want %v", s.Feed, got, want)
		}
		batchOf[s.Feed] = ob.ID
	}
	for _, c := range creates {
		var feed int
		for f, b := range batchOf {
			if b == c.ID {
				feed = f
			}
		}
		if got := c.customIDs(); !slices.Equal(got, []string{"d" + strconv.Itoa(feed)}) {
			t.Errorf("create %s holds %v, want d%d alone", c.ID, got, feed)
		}
	}
	if len(batchOf) != 2 {
		t.Fatalf("batches %v, want one per feed", batchOf)
	}
	x.end(batchOf[es.id], digestSucceeded(t, es, digestAnswer(t, 1, 2), 800, 100))
	x.end(batchOf[en.id], digestSucceeded(t, en, digestAnswer(t, 1), 700, 100))
	x.clock(8 * time.Hour)
	x.cycle(t, es, en)

	for _, c := range []struct {
		f        *Feed
		has, not []string
	}{{es, []string{">Alfa<", ">Beta<"}, []string{"Gamma"}}, {en, []string{">Gamma<"}, []string{"Alfa", "Beta"}}} {
		eds := editionsOf(t, c.f)
		if len(eds) != 1 {
			t.Fatalf("feed %d: %d editions, want 1", c.f.id, len(eds))
		}
		for _, s := range c.has {
			if !strings.Contains(eds[0].Content, s) {
				t.Errorf("feed %d's edition lacks %s: %q", c.f.id, s, eds[0].Content)
			}
		}
		for _, s := range c.not {
			if strings.Contains(eds[0].Content, s) {
				t.Errorf("feed %d's edition cites %s: %q", c.f.id, s, eds[0].Content)
			}
		}
		if cp, ok := checkpointOf(t, c.f); !ok || cp.Name != digestCheckpointName(c.f.id) || cp.At != x.due(0).Unix() {
			t.Errorf("feed %d's checkpoint %+v (%v)", c.f.id, cp, ok)
		}
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
}

// Review Focus 5: an answer whose ref is not the number of one of the
// window's articles (0, above N, negative, a string) stores no edition,
// fails the fetch, counts its usage and one attempt, and closes the batch;
// the next cycle sends a second one.
func TestDigestBadAnswerCountsAttempt(t *testing.T) {
	for _, ref := range []any{0, 3, -1, "1"} {
		t.Run(fmt.Sprint(ref), func(t *testing.T) {
			x := newDigestFixture(t)
			dg, _ := x.sent(t)
			x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1, ref), 1000, 200))
			x.clock(8 * time.Hour)
			x.cycle(t, dg)

			if eds := editionsOf(t, dg); len(eds) != 0 {
				t.Fatalf("%d editions, want none", len(eds))
			}
			f := liveFeed(t, dg)
			if f.FailStreak != 1 || !strings.Contains(f.FetchError, "unknown-id") || !strings.Contains(f.FetchError, "msgbatch_1") {
				t.Errorf("streak %d, error %q; want 1 and an unknown-id naming the batch", f.FailStreak, f.FetchError)
			}
			if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 1}) {
				t.Errorf("attempts %+v, want 1 on %s", a, x.day(0))
			}
			x.stillSeeded(t, dg)
			if open := openDigestBatches(t); len(open) != 0 {
				t.Errorf("ledger %+v, want empty", open)
			}
			if st := procDigest.Status(); st.DayTokens != 1200 {
				t.Errorf("day tokens %d, want the answer's 1200", st.DayTokens)
			}

			x.cycle(t, dg)
			if n := x.api.tried(); n != 2 || len(openDigestBatches(t)) != 1 {
				t.Errorf("%d creates, ledger %+v; want a second batch", n, openDigestBatches(t))
			}
		})
	}
}

// Two failed attempts use the day up: every cycle until the next day's due
// instant fails naming it and sends nothing, so the streak climbs; at the next
// due instant a new day starts at no attempt and sends.
func TestDigestStopsAfterTwoAttempts(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	x.end("msgbatch_1", digestResult(t, dg, map[string]any{"type": "errored",
		"error": map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": "boom"}}}))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	if f := liveFeed(t, dg); !strings.Contains(f.FetchError, "errored") || attemptsOf(t, dg).N != 1 {
		t.Fatalf("first failure: error %q, attempts %+v", f.FetchError, attemptsOf(t, dg))
	}
	x.cycle(t, dg) // the second attempt's send
	x.end("msgbatch_2", digestResult(t, dg, map[string]any{"type": "expired"}))
	x.cycle(t, dg)
	if f := liveFeed(t, dg); !strings.Contains(f.FetchError, "expired") || f.FailStreak != 1 {
		t.Fatalf("second failure: error %q, streak %d", f.FetchError, f.FailStreak)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 2}) {
		t.Fatalf("attempts %+v, want 2", a)
	}

	next := x.due(1).Format(time.RFC3339)
	for i, at := range []time.Duration{9 * time.Hour, 30*time.Hour + 59*time.Minute} {
		x.clock(at)
		x.cycle(t, dg)
		f := liveFeed(t, dg)
		if f.FailStreak != 2+i || !strings.Contains(f.FetchError, next) {
			t.Errorf("at +%s: streak %d, error %q; want %d and the next due %s", at, f.FailStreak, f.FetchError, 2+i, next)
		}
		if n := x.api.tried(); n != 2 {
			t.Fatalf("at +%s: %d creates, want 2", at, n)
		}
	}

	x.put(t, x.es, 30*time.Hour, "Delta") // the new day's window
	x.clock(31 * time.Hour)
	x.cycle(t, dg)
	if n := x.api.tried(); n != 3 {
		t.Fatalf("%d creates at the next due instant, want a third", n)
	}
	if f := liveFeed(t, dg); f.FetchError != "" || f.FailStreak != 0 {
		t.Errorf("error %q, streak %d after the new day's send", f.FetchError, f.FailStreak)
	}
	if s := specOf(t, openDigestBatches(t)[0]); s.Day != x.day(1) {
		t.Errorf("the third batch is for %s, want %s", s.Day, x.day(1))
	}
}

// A batch built with a digest transform since changed is closed unread when
// it ends: its usage is counted, no attempt and no error; the next cycle
// sends again, under the new transform.
func TestDigestTransformChangedClosesUnread(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	seedDigestTransform(t, "digest", digestAltSpec)
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)

	if eds := editionsOf(t, dg); len(eds) != 0 {
		t.Fatalf("%d editions, want none", len(eds))
	}
	if f := liveFeed(t, dg); f.FetchError != "" {
		t.Errorf("error %q, want none", f.FetchError)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want none", a)
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if st := procDigest.Status(); st.DayTokens != 1200 {
		t.Errorf("day tokens %d, want the unread answer's 1200", st.DayTokens)
	}

	x.cycle(t, dg)
	open := openDigestBatches(t)
	tr, err := aitx.Parse("digest", []byte(digestAltSpec))
	if err != nil {
		t.Fatal(err)
	}
	if n := x.api.tried(); n != 2 || len(open) != 1 || specOf(t, open[0]).T != transformHash(tr) {
		t.Errorf("%d creates, ledger %+v; want a resend under the new transform", n, open)
	}
}

// A batch not received 25 hours after its send is cancelled, closed, its
// reservation counted and one attempt of its day counted; one the API no
// longer knows the same, without the cancel.
func TestDigestStaleAndGone(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	r1 := openDigestBatches(t)[0].Reserved

	x.clock(32 * time.Hour) // the next day, 08:00: 25 hours after the send
	x.cycle(t, dg)
	if !x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
		t.Error("the stale batch was not cancelled")
	}
	f := liveFeed(t, dg)
	if f.FailStreak != 1 || !strings.Contains(f.FetchError, "msgbatch_1") {
		t.Errorf("streak %d, error %q; want a failure naming the batch", f.FailStreak, f.FetchError)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 1}) {
		t.Errorf("attempts %+v, want 1 on %s", a, x.day(0))
	}
	if st := procDigest.Status(); st.DayTokens != r1 || st.Reserved != 0 {
		t.Errorf("day tokens %d, reserved %d; want the reservation %d counted and none held", st.DayTokens, st.Reserved, r1)
	}

	x.put(t, x.es, 31*time.Hour, "Delta") // the next day's window
	x.cycle(t, dg)
	open := openDigestBatches(t)
	if len(open) != 1 || open[0].ID != "msgbatch_2" || specOf(t, open[0]).Day != x.day(1) {
		t.Fatalf("ledger %+v, want msgbatch_2 for %s", open, x.day(1))
	}
	r2 := open[0].Reserved
	x.api.set("msgbatch_2", "gone")
	x.clock(33 * time.Hour)
	x.cycle(t, dg)
	f = liveFeed(t, dg)
	if f.FailStreak != 1 || !strings.Contains(f.FetchError, "gone") {
		t.Errorf("streak %d, error %q; want a failure saying the batch is gone", f.FailStreak, f.FetchError)
	}
	if x.api.asked("/v1/messages/batches/msgbatch_2/cancel") {
		t.Error("the gone batch was cancelled")
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(1), N: 1}) {
		t.Errorf("attempts %+v, want 1 on %s", a, x.day(1))
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if st := procDigest.Status(); st.DayTokens != r1+r2 {
		t.Errorf("day tokens %d, want both reservations %d", st.DayTokens, r1+r2)
	}
	if n := storedDigestTokens(t); n != r1+r2 {
		t.Errorf("stored digest tokens %d, want %d", n, r1+r2)
	}
}

// An empty window is an error, not an attempt: no batch is sent.
func TestDigestEmptyWindowIsError(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.seeded(t, dg)
	x.put(t, x.en, 5*time.Hour, "Gamma")
	x.clock(7 * time.Hour)
	for streak := 1; streak <= 2; streak++ {
		x.cycle(t, dg)
		if f := liveFeed(t, dg); f.FailStreak != streak || !strings.Contains(f.FetchError, "no article") {
			t.Errorf("cycle %d: streak %d, error %q", streak, f.FailStreak, f.FetchError)
		}
	}
	if n := x.api.tried(); n != 0 {
		t.Errorf("%d creates, want none", n)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want none", a)
	}
}

// Review Focus 4: an article of the window deleted between the send and the
// receive still renders its story from the window recorded at the send,
// linked to its id as any story is.
func TestDigestRendersExpiredRef(t *testing.T) {
	x := newDigestFixture(t)
	dos := &Feed{Title: "Dos", URL: "https://example.com/dos.xml", Tag: "spanish"}
	seedFeed(t, x.db, dos)
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.seeded(t, dg)
	alfa := x.put(t, x.es, 5*time.Hour, "Alfa")[0]
	gone := x.put(t, dos, 6*time.Hour, "Efimero")[0]
	x.clock(7 * time.Hour)
	x.cycle(t, dg)

	if _, err := removeFeed(ctx, dos.id, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := articleOf(t, gone); ok {
		t.Fatal("the article is still stored")
	}
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 2, 1), 1000, 200))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)

	eds := editionsOf(t, dg)
	if len(eds) != 1 {
		t.Fatalf("%d editions, want 1", len(eds))
	}
	if !strings.Contains(eds[0].Content, ">Efimero<") || !linksTo(eds[0].Content, gone) || !linksTo(eds[0].Content, alfa) {
		t.Errorf("edition %q: want the deleted article's story, linked to %d, and %d's", eds[0].Content, gone, alfa)
	}
}

// A pipe step that fails on the edition drops it: the batch is closed, one
// attempt counted, the checkpoint stays where it was and a WARN says so; the
// next cycle sends again.
func TestDigestPipeDropCountsAttempt(t *testing.T) {
	x := newDigestFixture(t)
	logs := captureLogs(t)
	dg, _ := x.sent(t, "#default", "#test-mutate-guid")
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)

	if eds := editionsOf(t, dg); len(eds) != 0 {
		t.Fatalf("%d editions, want none", len(eds))
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 1}) {
		t.Errorf("attempts %+v, want 1", a)
	}
	x.stillSeeded(t, dg)
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if logLine(logs, "level=WARN", `msg="digest edition not stored"`, "batch=msgbatch_1", "cause=pipe") == "" {
		t.Errorf("no WARN for the dropped edition:\n%s", logs)
	}
	x.cycle(t, dg)
	if n := x.api.tried(); n != 2 {
		t.Errorf("%d creates, want a second", n)
	}
}

// Outside drr serve a digest feed's fetch is a quiet success that touches
// neither the API nor the ledger, and the process says why once.
func TestDigestOutsideServeDoesNothing(t *testing.T) {
	x := newDigestFixture(t)
	procDigestServe = false
	logs := captureLogs(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	failing := engine.FetchState{FetchError: "digest: the edition failed", FailStreak: 3, LastOK: 12345}
	editFeed(t, dg.id, func(f *Feed) { f.FetchState = failing })
	x.put(t, x.es, 5*time.Hour, "Alfa")
	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	x.cycle(t, dg)

	if reqs := x.api.requests(); len(reqs) != 0 {
		t.Errorf("the API got %d requests, want none", len(reqs))
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if f := liveFeed(t, dg); f.FetchState != failing {
		t.Errorf("fetch state %+v, want %+v unchanged: a cycle outside serve skips the feed", f.FetchState, failing)
	}
	if n := strings.Count(logs.String(), "digest editions are made by drr serve"); n != 1 {
		t.Errorf("the serve-only line logged %d times, want once:\n%s", n, logs)
	}
}

// Three missed days give one edition, the current day's, over (C, L]
// within the last 72 hours: an article after the checkpoint but older than
// that is left out, as is another tag's.
func TestDigestCatchUpWindow(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	c := x.put(t, x.es, 6*time.Hour, "Covered")[0]
	setDigestCheckpoint(t, dg, c, x.due(0))
	x.put(t, x.es, 7*time.Hour+10*time.Minute, "Old")
	a2 := x.put(t, x.es, 32*time.Hour, "Lunes")[0]
	a3 := x.put(t, x.es, 56*time.Hour, "Martes")[0]
	x.put(t, x.en, 57*time.Hour, "Tuesday")
	a5 := x.put(t, x.es, 78*time.Hour, "Jueves")[0]

	x.clock(79*time.Hour + 30*time.Minute) // day 3, 07:30
	x.cycle(t, dg)
	open := openDigestBatches(t)
	if n := x.api.tried(); n != 1 || len(open) != 1 {
		t.Fatalf("%d creates, ledger %+v; want one batch", n, open)
	}
	s := specOf(t, open[0])
	var got []int64
	for _, a := range s.Arts {
		got = append(got, a.ID)
	}
	if !slices.Equal(got, []int64{a2, a3, a5}) || s.After != c || s.Upto != a5 || s.Day != x.day(3) || s.Due != x.due(3).Unix() {
		t.Fatalf("spec %+v, want arts %v over (%d, %d] for %s", s, []int64{a2, a3, a5}, c, a5, x.day(3))
	}
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1, 2, 3), 1000, 200))
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 1 {
		t.Fatalf("%d editions, want 1", len(eds))
	}
	if cp, _ := checkpointOf(t, dg); cp.ID != a5 || cp.At != x.due(3).Unix() {
		t.Errorf("checkpoint %+v, want (%d, %d)", cp, a5, x.due(3).Unix())
	}
	x.cycle(t, dg)
	if n := x.api.tried(); n != 1 {
		t.Errorf("%d creates, want one edition for the three days", n)
	}
}

// A poll the API fails WARNs and leaves the batch open, with no error and no
// attempt; the next poll that sees it ended publishes.
func TestDigestPollErrorWaits(t *testing.T) {
	x := newDigestFixture(t)
	logs := captureLogs(t)
	dg, _ := x.sent(t)
	x.api.set("msgbatch_1", "error")
	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	if f := liveFeed(t, dg); f.FetchError != "" || len(openDigestBatches(t)) != 1 || attemptsOf(t, dg).N != 0 {
		t.Fatalf("error %q, ledger %+v, attempts %+v; want the batch left open quietly",
			f.FetchError, openDigestBatches(t), attemptsOf(t, dg))
	}
	if logLine(logs, "level=WARN", "batch=msgbatch_1") == "" {
		t.Errorf("no WARN for the failed poll:\n%s", logs)
	}
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 1 {
		t.Errorf("%d editions, want 1", len(eds))
	}
}

// A create the API fails is an attempt and an error; the next cycle sends.
func TestDigestSendFailureCountsAttempt(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.seeded(t, dg)
	x.put(t, x.es, 5*time.Hour, "Alfa")
	x.api.failCreates(http.StatusBadRequest)
	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	if f := liveFeed(t, dg); f.FailStreak != 1 || !strings.Contains(f.FetchError, "not sent") {
		t.Errorf("streak %d, error %q", f.FailStreak, f.FetchError)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 1}) {
		t.Errorf("attempts %+v, want 1", a)
	}
	// The create may have succeeded with only its answer lost: its estimate
	// counts.
	if want := x.estimate(t, dg, "Alfa"); procDigest.Status().DayTokens != want || storedDigestTokens(t) != want {
		t.Errorf("day tokens %d, stored %d; want the estimate %d", procDigest.Status().DayTokens, storedDigestTokens(t), want)
	}
	x.api.failCreates(0)
	x.cycle(t, dg)
	if open := openDigestBatches(t); len(open) != 1 {
		t.Errorf("ledger %+v, want the resend open", open)
	}
}

// A send a shutdown cut once the create was on its way may have made a batch
// whose id never came back: its estimate counts, in memory and stored, and so
// does an attempt, and the ledger holds nothing.
func TestDigestSendCutCountsEstimate(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.seeded(t, dg)
	x.put(t, x.es, 5*time.Hour, "Alfa")
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	x.api.mu.Lock()
	x.api.hold = func(r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	x.api.mu.Unlock()
	x.clock(7 * time.Hour)
	o := &FetchCmd{only: []int{dg.id}}
	if _, err := o.runFetch(cut, newFetchClient(2), nil); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("fetch cycle: %v", err)
	}
	if x.api.tried() != 1 {
		t.Fatalf("%d creates, want the one cut", x.api.tried())
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 1}) {
		t.Errorf("attempts %+v, want 1", a)
	}
	if want := x.estimate(t, dg, "Alfa"); procDigest.Status().DayTokens != want || storedDigestTokens(t) != want {
		t.Errorf("day tokens %d, stored %d; want the estimate %d", procDigest.Status().DayTokens, storedDigestTokens(t), want)
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want nothing recorded", open)
	}
}

// A batch the ledger cannot record (its id is taken) is cancelled, its
// estimate counted in memory and stored, and one attempt counted, so the cap
// and the attempts bound a store that keeps refusing.
func TestDigestRecordFailsCancels(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.seeded(t, dg)
	x.put(t, x.es, 5*time.Hour, "Alfa")
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, engine.AIBatch{ID: "msgbatch_1", Kind: "summary", Spec: "x", SentAt: 1}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	if !x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
		t.Error("the unrecorded batch was not cancelled")
	}
	if f := liveFeed(t, dg); f.FailStreak != 1 || !strings.Contains(f.FetchError, "not recorded") {
		t.Errorf("streak %d, error %q", f.FailStreak, f.FetchError)
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{Day: x.day(0), N: 1}) {
		t.Errorf("attempts %+v, want 1", a)
	}
	if want := x.estimate(t, dg, "Alfa"); procDigest.Status().DayTokens != want || storedDigestTokens(t) != want {
		t.Errorf("day tokens %d, stored %d; want the estimate %d", procDigest.Status().DayTokens, storedDigestTokens(t), want)
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("digest ledger %+v, want empty", open)
	}
}

// Fix round 1, Important 1: a batch is polled before its age is judged. One
// that ended while serve was away for 30 hours publishes as its own day's
// edition: no attempt, no cancel, no second send.
func TestDigestEndedWhileAwayPublishes(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.clock(37 * time.Hour) // 30 hours after the send
	x.cycle(t, dg)

	eds := editionsOf(t, dg)
	if len(eds) != 1 || eds[0].Published != x.due(0).Unix() || eds[0].Title != "Digest — "+x.day(0) {
		t.Fatalf("editions %+v, want one of %s", eds, x.day(0))
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want none", a)
	}
	if n := x.api.tried(); n != 1 {
		t.Errorf("%d creates, want the one", n)
	}
	if x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
		t.Error("the ended batch was cancelled")
	}
	if cp, _ := checkpointOf(t, dg); cp.At != x.due(0).Unix() {
		t.Errorf("checkpoint at %d, want the due instant %d", cp.At, x.due(0).Unix())
	}
	if f := liveFeed(t, dg); f.FetchError != "" {
		t.Errorf("error %q", f.FetchError)
	}
}

// A day-D batch still running at D+1's due time is left alone (no second
// send); once it ends it publishes as D, and the next cycle sends D+1's over
// the window after it.
func TestDigestLateBatchPublishesAsItsDay(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	first := specOf(t, openDigestBatches(t)[0])
	x.clock(31*time.Hour + 30*time.Minute) // D+1, 07:30: 24.5 hours after the send
	x.cycle(t, dg)
	if n := x.api.tried(); n != 1 || len(openDigestBatches(t)) != 1 {
		t.Fatalf("%d creates, ledger %+v; want the first batch alone, still open", n, openDigestBatches(t))
	}

	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.cycle(t, dg)
	eds := editionsOf(t, dg)
	if len(eds) != 1 || eds[0].Published != x.due(0).Unix() || eds[0].Title != "Digest — "+x.day(0) {
		t.Fatalf("editions %+v, want one of %s", eds, x.day(0))
	}
	if n := x.api.tried(); n != 1 {
		t.Errorf("%d creates in the publishing cycle, want none new", n)
	}

	delta := x.put(t, x.es, 31*time.Hour, "Delta")[0]
	x.cycle(t, dg)
	open := openDigestBatches(t)
	if len(open) != 1 || open[0].ID != "msgbatch_2" {
		t.Fatalf("ledger %+v, want msgbatch_2", open)
	}
	if s := specOf(t, open[0]); s.Day != x.day(1) || s.After != first.Upto || len(s.Arts) != 1 || s.Arts[0].ID != delta {
		t.Errorf("second spec %+v, want %s over (%d, …] holding %d", s, x.day(1), first.Upto, delta)
	}
}

// A record a guard discards (the feed's URL changed during the fetch) writes
// nothing: the batch stays open, no checkpoint, no attempt; the next cycle
// publishes.
func TestDigestGuardDiscardKeepsBatch(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	var once sync.Once
	x.api.mu.Lock()
	x.api.onPoll = func(string) {
		once.Do(func() {
			editFeed(t, dg.id, func(f *Feed) { f.URL = "digest:spanish?at=07:00&lang=Spanish" })
		})
	}
	x.api.mu.Unlock()
	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 0 {
		t.Fatalf("%d editions from a discarded record", len(eds))
	}
	if ids := openIDs(t); !slices.Equal(ids, []string{"msgbatch_1"}) {
		t.Errorf("ledger %v, want msgbatch_1 still open", ids)
	}
	x.stillSeeded(t, dg)
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want none", a)
	}

	x.cycle(t, liveFeed(t, dg))
	if eds := editionsOf(t, dg); len(eds) != 1 {
		t.Fatalf("%d editions after the next cycle, want 1", len(eds))
	}
	if ids := openIDs(t); len(ids) != 0 {
		t.Errorf("ledger %v, want empty", ids)
	}
}

// The cap holds across two digest feeds of one cycle: with room for one
// batch, one is sent and the other fails on the cap, with no attempt.
func TestDigestCapAcrossFeeds(t *testing.T) {
	x := newDigestFixture(t)
	f := testDigestFlags(x.api.srv.URL)
	f.DigestDailyTokens = 2000 // every estimate is over 2,000: one batch fills the day
	if err := installDigest(testAIFlags(t, x.api.srv.URL), f); err != nil {
		t.Fatal(err)
	}
	es := x.digestFeed(t, "Resumen", "spanish")
	en := x.digestFeed(t, "Summary", "english")
	x.seeded(t, es, en)
	x.put(t, x.es, 5*time.Hour, "Alfa")
	x.put(t, x.en, 5*time.Hour, "Gamma")
	x.clock(7 * time.Hour)
	x.cycle(t, es, en)

	if n := x.api.tried(); n != 1 || len(openDigestBatches(t)) != 1 {
		t.Fatalf("%d creates, ledger %+v; want one batch", n, openDigestBatches(t))
	}
	sent := specOf(t, openDigestBatches(t)[0]).Feed
	refused := es
	if sent == es.id {
		refused = en
	}
	if f := liveFeed(t, refused); !strings.Contains(f.FetchError, "daily-cap") {
		t.Errorf("the other feed's error %q, want the cap", f.FetchError)
	}
	for _, f := range []*Feed{es, en} {
		if a := attemptsOf(t, f); a != (engine.DigestAttempts{}) {
			t.Errorf("feed %d attempts %+v, want none", f.id, a)
		}
	}
}

// A feed converted in place from RSS with drr feed upd -u 'digest:…' -i
// '#digest' starts from a reset fetch state: the watermark its RSS days left,
// later than every due instant, does not drop its first edition. Its first
// fetch seeds its checkpoint (D159): converted at 08:00, after the
// old generator's edition of the day, it sends nothing that day, and its
// first edition is tomorrow's, over what came after today's 07:00.
func TestDigestConvertedFeedPublishes(t *testing.T) {
	x := newDigestFixture(t)
	rss := &Feed{Title: "Antes", URL: "https://example.com/antes.xml", Tag: "digest",
		FetchState: engine.FetchState{Watermark: time.Now().Unix(), LastOK: time.Now().Unix()}}
	seedFeed(t, x.db, rss)
	if w := liveFeed(t, rss).Watermark; w == 0 {
		t.Fatal("the seeded watermark did not stick")
	}
	before := x.put(t, x.es, 5*time.Hour, "Alfa")[0]
	url, in := "digest:spanish?lang=Spanish&at=07:00", ingest.Digest
	if err := (&UpdCmd{ID: rss.id, URL: &url, Ingest: &in}).Run(); err != nil {
		t.Fatalf("feed upd: %v", err)
	}
	if w := liveFeed(t, rss).Watermark; w != 0 {
		t.Fatalf("watermark %d after the conversion, want the reset 0", w)
	}
	x.clock(8 * time.Hour)
	x.cycle(t, rss)
	if n := x.api.tried(); n != 0 {
		t.Fatalf("%d creates at the converted feed's first fetch, want none", n)
	}
	if cp, ok := checkpointOf(t, rss); !ok || cp.ID != before || cp.At != x.due(0).Unix() {
		t.Fatalf("checkpoint %+v (%v), want (%d, %d): today counts as published", cp, ok, before, x.due(0).Unix())
	}

	after := x.put(t, x.es, 20*time.Hour, "Beta")[0]
	x.clock(31 * time.Hour)
	x.cycle(t, rss)
	open := openDigestBatches(t)
	if len(open) != 1 {
		t.Fatalf("ledger %+v, want one batch at tomorrow's 07:00", open)
	}
	if s := specOf(t, open[0]); s.After != before || len(s.Arts) != 1 || s.Arts[0].ID != after {
		t.Fatalf("spec %+v, want (%d, …] holding %d alone", s, before, after)
	}
	x.end("msgbatch_1", digestSucceeded(t, rss, digestAnswer(t, 1), 1000, 200))
	x.clock(32 * time.Hour)
	x.cycle(t, rss)
	if eds := editionsOf(t, rss); len(eds) != 1 || eds[0].Published != x.due(1).Unix() {
		t.Fatalf("editions %+v, want the first edition, published at %d", eds, x.due(1).Unix())
	}
	if a := attemptsOf(t, rss); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want none", a)
	}
}

// Every digest fetch sweeps the ledger: a batch whose spec does not decode is
// cancelled and closed at once; one whose feed is gone or no longer #digest is
// polled first (ended: closed unread, its usage counted; gone: closed; not
// ended and stale: cancelled and closed; not ended and young: left open),
// each closed one's reservation counted when its usage is unknown, and no
// attempt anywhere.
func TestDigestSweepsOrphans(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	setDigestCheckpoint(t, dg, -1, x.due(0)) // published: dg itself sends nothing
	x.clock(8 * time.Hour)
	now := x.base.Add(8 * time.Hour)
	spec := func(feed int) digestBatchSpec {
		return digestBatchSpec{Feed: feed, Day: x.day(0), Due: x.due(0).Unix(), After: -1, Upto: 0, T: "x",
			Transform: "digest", Lang: "Spanish", Arts: []digestArt{{ID: 0, Feed: "Uno", Title: "Alfa"}}}
	}
	plant(t, "msgbatch_71", "not json", 500, now)
	plant(t, "msgbatch_72", spec(999), 600, now) // no such feed, ended
	x.api.set("msgbatch_72", "ended", string(mustJSON(t, map[string]any{"custom_id": "d999",
		"result": map[string]any{"type": "succeeded", "message": batchMessage("end_turn", "{}", 300, 50)}}))+"\n")
	plant(t, "msgbatch_73", spec(x.es.id), 700, now.Add(-time.Hour)) // not #digest, young
	x.api.set("msgbatch_73", "in_progress")
	plant(t, "msgbatch_74", spec(x.en.id), 800, now.Add(-26*time.Hour)) // not #digest, stale
	x.api.set("msgbatch_74", "in_progress")
	plant(t, "msgbatch_75", spec(998), 900, now) // no such feed, unknown to the API

	x.cycle(t, dg)
	if ids := openIDs(t); !slices.Equal(ids, []string{"msgbatch_73"}) {
		t.Errorf("ledger %v, want the young orphan alone", ids)
	}
	if want := int64(500 + 350 + 800 + 900); procDigest.Status().DayTokens != want || storedDigestTokens(t) != want {
		t.Errorf("day tokens %d, stored %d; want %d", procDigest.Status().DayTokens, storedDigestTokens(t), want)
	}
	if got := procDigest.Status().Reserved; got != 700 {
		t.Errorf("reserved %d, want the open orphan's 700", got)
	}
	for id, want := range map[string]bool{"msgbatch_71": true, "msgbatch_72": false, "msgbatch_73": false,
		"msgbatch_74": true, "msgbatch_75": false} {
		if got := x.api.asked("/v1/messages/batches/" + id + "/cancel"); got != want {
			t.Errorf("%s cancelled %v, want %v", id, got, want)
		}
	}
	for _, f := range []*Feed{dg, x.es, x.en} {
		if a := attemptsOf(t, f); a != (engine.DigestAttempts{}) {
			t.Errorf("feed %d attempts %+v, want none", f.id, a)
		}
	}
	if f := liveFeed(t, dg); f.FetchError != "" {
		t.Errorf("dg's error %q, want none", f.FetchError)
	}
}

// A stored transform gone while the feed's batch is open: the sweep still
// runs; the running batch is left open, the ended one closed unread with its
// usage counted and no attempt; the fetch fails naming the transform.
func TestDigestMissingTransformWithOpenBatch(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.Tx().DeleteTransform(ctx, "digest")
	}); err != nil {
		t.Fatal(err)
	}
	plant(t, "msgbatch_71", "not json", 500, x.base.Add(7*time.Hour))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	if f := liveFeed(t, dg); !strings.Contains(f.FetchError, `no stored transform "digest"`) {
		t.Errorf("error %q, want the missing transform", f.FetchError)
	}
	if ids := openIDs(t); !slices.Equal(ids, []string{"msgbatch_1"}) {
		t.Errorf("ledger %v, want the running batch open and the orphan swept", ids)
	}

	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1), 1000, 200))
	x.cycle(t, dg)
	if ids := openIDs(t); len(ids) != 0 {
		t.Errorf("ledger %v, want the ended batch closed", ids)
	}
	if eds := editionsOf(t, dg); len(eds) != 0 {
		t.Errorf("%d editions with no transform", len(eds))
	}
	if a := attemptsOf(t, dg); a != (engine.DigestAttempts{}) {
		t.Errorf("attempts %+v, want none", a)
	}
	if st := procDigest.Status(); st.DayTokens != 500+1200 {
		t.Errorf("day tokens %d, want the orphan's 500 and the answer's 1200", st.DayTokens)
	}
	if f := liveFeed(t, dg); !strings.Contains(f.FetchError, `no stored transform "digest"`) {
		t.Errorf("error %q, want the missing transform", f.FetchError)
	}
}

// D164: every send names the period its window covers, from the
// checkpoint's at (the previous due instant) to the send, and carries the
// feed's previous edition as plain text: none on a first edition, then the
// edition the last batch stored, under its title, its lines indented.
func TestDigestSendCarriesPeriodAndPrevious(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	first := requestText(t, x.api.created()[0])
	if !strings.Contains(first, "Articles: 2\n"+coversLine(x.due(-1), x.due(0))+"\n[1] Uno — Alfa\n") {
		t.Errorf("the first edition's request:\n%s\nwant the period from the seed's at to the send", first)
	}
	if strings.Contains(first, "Previous edition") {
		t.Errorf("a first edition's request carries a previous one:\n%s", first)
	}

	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1, 2), 900, 40))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)
	eds := editionsOf(t, dg)
	if len(eds) != 1 {
		t.Fatalf("%d editions stored, want 1", len(eds))
	}
	x.put(t, x.es, 29*time.Hour, "Gamma")
	x.clock(31 * time.Hour) // the next day's due instant
	x.cycle(t, dg)
	creates := x.api.created()
	if len(creates) != 2 {
		t.Fatalf("%d creates, want the next day's", len(creates))
	}
	next := requestText(t, creates[1])
	want := "Articles: 1\n" + coversLine(x.due(0), x.due(1)) +
		"Previous edition (Digest — " + x.day(0) + "), already published:\n" +
		"  Lo esencial del día\n"
	if !strings.Contains(next, want) || !strings.Contains(next, "\n\n[1] Uno — Gamma\n") {
		t.Errorf("the next day's request:\n%s\nwant it to hold\n%s", next, want)
	}
	for _, line := range strings.Split(strings.TrimSpace(digestPrevText(eds[0].Content)), "\n") {
		if line != "" && !strings.Contains(next, "\n  "+strings.Join(strings.Fields(line), " ")+"\n") {
			t.Errorf("the request lacks the edition's line %q:\n%s", line, next)
		}
	}
}

// D164: the previous edition is the feed's newest article only
// within the 72-hour floor: one fetched a second before it is no previous
// edition, one at it is. A narrated edition (an external step's audio element
// and data-tts attributes) reaches the request as its text alone.
func TestDigestSendPreviousStaleOrNarrated(t *testing.T) {
	for _, c := range []struct {
		name    string
		age     time.Duration // before the send at 07:00
		content string
		want    string // the block, "" for none
	}{
		{"stale", 72*time.Hour + time.Second, "<p>Lo de antes.</p>", ""},
		{"at the floor", 72 * time.Hour, "<p>Lo de antes.</p>", "  Lo de antes.\n"},
		{"narrated", 2 * time.Hour, ttsEdition, "  Top: Lo esencial del día.\n  Tecnología\n" +
			"  El cierre de la planta — Cierra en marzo. (Feed One)\n  También:\n  - Una menor (Feed Two)\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newDigestFixture(t)
			dg := x.digestFeed(t, "Resumen", "spanish")
			x.seeded(t, dg)
			putArticlesAt(t, x.due(0).Add(-c.age).Unix(), &Item{Feed: dg, Title: "Ayer", Content: c.content})
			x.put(t, x.es, 5*time.Hour, "Alfa")
			x.clock(7 * time.Hour)
			x.cycle(t, dg)
			creates := x.api.created()
			if len(creates) != 1 {
				t.Fatalf("%d creates, want 1", len(creates))
			}
			text := requestText(t, creates[0])
			block := ""
			if c.want != "" {
				block = "Previous edition (Ayer), already published:\n" + c.want
			}
			if want := coversLine(x.due(-1), x.due(0)) + block + "\n[1] Uno — Alfa\n"; !strings.Contains(text, want) {
				t.Errorf("request:\n%s\nwant it to hold\n%s", text, want)
			}
			if c.want == "" && strings.Contains(text, "Previous edition") {
				t.Errorf("request carries a previous edition:\n%s", text)
			}
			for _, leak := range []string{"audio", "tts", "assets"} {
				if strings.Contains(text, leak) {
					t.Errorf("request holds %q:\n%s", leak, text)
				}
			}
		})
	}
}

// D164: a checkpoint set by hand at a cutover stamps its at with
// the time of the call, which may be later than the articles its id leaves in
// the next window. The Covers line then starts at the oldest listed
// article's fetched_at (to the minute), never after an article it lists.
func TestDigestSendPeriodHoldsOldestArticle(t *testing.T) {
	x := newDigestFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.put(t, x.es, 5*time.Hour+30*time.Minute+45*time.Second, "Alfa")
	x.put(t, x.es, 6*time.Hour+30*time.Minute, "Beta")
	setDigestCheckpoint(t, dg, -1, x.base.Add(6*time.Hour)) // after Alfa, before the due instant
	x.clock(7 * time.Hour)
	x.cycle(t, dg)
	creates := x.api.created()
	if len(creates) != 1 {
		t.Fatalf("%d creates, want 1", len(creates))
	}
	text := requestText(t, creates[0])
	if want := "Articles: 2\n" + coversLine(x.base.Add(5*time.Hour+30*time.Minute), x.due(0)) + "\n[1] Uno — Alfa\n"; !strings.Contains(text, want) {
		t.Errorf("request:\n%s\nwant it to hold\n%s", text, want)
	}
}

// D189: the stored edition is tier 3 by rule, no model call, so its
// feed's must bucket counts it while it is unread.
func TestDigestEditionStoredAsMust(t *testing.T) {
	x := newDigestFixture(t)
	dg, _ := x.sent(t)
	x.clock(7*time.Hour + 5*time.Minute)
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 2, 1), 1000, 200))
	x.clock(7*time.Hour + 10*time.Minute)
	x.cycle(t, dg)
	if eds := editionsOf(t, dg); len(eds) != 1 {
		t.Fatalf("%d editions, want 1", len(eds))
	}
	var tiers []int
	var ut engine.Buckets
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{dg.id}, Limit: 10})
		if err != nil {
			return err
		}
		for _, a := range page.Articles {
			if a.Tier == nil {
				return fmt.Errorf("edition %d unscored", a.ID)
			}
			tiers = append(tiers, *a.Tier)
		}
		st, err := db.Tx().State(ctx)
		if err != nil {
			return err
		}
		for _, f := range st.Feeds {
			if f.ID == dg.id {
				ut = f.UT
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(tiers) != "[3]" {
		t.Errorf("edition tiers %v, want [3]", tiers)
	}
	if want := (engine.Buckets{0, 0, 0, 0, 1}); ut != want {
		t.Errorf("digest feed ut %v, want %v", ut, want)
	}
}
