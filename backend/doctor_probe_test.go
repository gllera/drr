package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"drr/doctor"
	"drr/engine"
	"drr/mod"
)

// TestDoctorProbe is the feed doctor's corpus run (D173, spec §11),
// skipped unless DRR_DOCTOR_PROBE names a data dir: a COPY of production's
// drr.db (a daily backup's VACUUM INTO), never the live one. The copy must be
// WRITABLE: the probe opens it through the ordinary store open (SQLite wants
// to write its -wal and -shm files, and a 0444 file fails with "attempt to
// write a readonly database"), though it only runs read sessions and changes
// no row. For every Summarize feed it prints the content findings over the
// feed's newest 10 articles; with DRR_DOCTOR_PROBE_BEFORE (a UTC date,
// YYYY-MM-DD) also over its 10 newest fetched before that date. For each
// DRR_DOCTOR_PROBE_STRIP entry, `<feed id>=<#strip token>` joined by commas
// (a token may itself hold commas, in a selector group or a regex: an entry
// starts only at a comma followed by `<digits>=#strip`), it applies the token
// to the feed's newest 10 articles and prints the guard's verdict per article
// and the checks over what is left. The stored text is post-pipe: a selector
// that needs classes the sanitizer removed matches nothing here, which a
// preview shows live. A measurement, never a gate (as TestFTSMergeProbe).
func TestDoctorProbe(t *testing.T) {
	src := os.Getenv("DRR_DOCTOR_PROBE")
	if src == "" {
		t.Skip("DRR_DOCTOR_PROBE names a copy of a data dir; the feed doctor's corpus probe is a measurement, not a gate")
	}
	var before *int64
	if s := os.Getenv("DRR_DOCTOR_PROBE_BEFORE"); s != "" {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatalf("DRR_DOCTOR_PROBE_BEFORE=%q: a UTC date YYYY-MM-DD: %v", s, err)
		}
		u := d.Unix()
		before = &u
	}
	strips, err := parseProbeStrips(os.Getenv("DRR_DOCTOR_PROBE_STRIP"))
	if err != nil {
		t.Fatal(err)
	}

	t.Log(runDoctorProbe(t, src, before, strips))
}

// runDoctorProbe opens the data dir src and returns the probe's report.
func runDoctorProbe(t *testing.T, src string, before *int64, strips map[int]string) string {
	t.Helper()
	saved := globals
	globals = &Globals{Store: src, Workers: 1, MaxFeedSize: defaultMaxFeedSize, CacheDir: t.TempDir()}
	t.Cleanup(func() { closeStore(); globals = saved })

	var out strings.Builder
	err := withDB(false, func(ctx context.Context, db *DB) error {
		feeds, err := db.Feeds(ctx)
		if err != nil {
			return err
		}
		ids := make([]int, 0, len(feeds))
		for id := range feeds {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		now := time.Now().Unix()
		// The copy's traces.db, read-only, when present: checks 4 and 5 (D176).
		tr, _ := doctorTraces(ctx, src)
		if tr != nil {
			defer func() { _ = tr.Close() }()
		}
		for _, id := range ids {
			f := feeds[id]
			_, stripped := strips[id]
			fc, err := feedContentFindings(ctx, db, tr, f, now)
			if err != nil {
				return err
			}
			// A feed that is not Summarize is shown for check 4 alone.
			if !f.Summarize && !stripped && len(fc.Findings) == 0 {
				continue
			}
			fmt.Fprintf(&out, "\n=== feed %d %q (summarize %v) ===\n", id, f.Title, f.Summarize)
			if !f.Summarize {
				writeProbeBlock(&out, "recordings", fc)
			}
			if f.Summarize {
				writeProbeBlock(&out, "newest 10", fc)
				if before != nil {
					arts, titles, err := probeSampleBefore(ctx, db, id, *before)
					if err != nil {
						return err
					}
					writeProbeFindings(&out, "10 newest before "+time.Unix(*before, 0).UTC().Format(time.DateOnly), len(arts), probeFindings(arts, titles))
				}
			}
			if tok, ok := strips[id]; ok {
				if err := probeStrip(ctx, db, &out, id, tok); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

var probeStripStart = regexp.MustCompile(`(?:^|,)\s*(\d+)=#strip`)

// parseProbeStrips splits DRR_DOCTOR_PROBE_STRIP into feed id -> token.
func parseProbeStrips(s string) (map[int]string, error) {
	out := map[int]string{}
	s = strings.TrimSpace(s)
	if s == "" {
		return out, nil
	}
	locs := probeStripStart.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 || locs[0][0] != 0 {
		return nil, fmt.Errorf("DRR_DOCTOR_PROBE_STRIP=%q: want <feed id>=#strip …[,<feed id>=#strip …]", s)
	}
	for i, l := range locs {
		id, _ := strconv.Atoi(s[l[2]:l[3]])
		tok := l[3] + 1 // after the '='
		end := len(s)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		out[id] = strings.TrimSpace(s[tok:end])
	}
	return out, nil
}

func writeProbeBlock(out *strings.Builder, label string, fc feedContent) {
	switch {
	case fc.WaitingSince != 0:
		fmt.Fprintf(out, "[%s] waiting for new articles since %s\n", label, time.Unix(fc.WaitingSince, 0).UTC().Format(time.DateOnly))
		return
	case fc.Sample[1] != 0:
		label += fmt.Sprintf(" (fetched %s .. %s)", time.Unix(fc.Sample[0], 0).UTC().Format(time.DateOnly), time.Unix(fc.Sample[1], 0).UTC().Format(time.DateOnly))
	}
	writeProbeFindings(out, label, -1, fc.Findings)
}

func writeProbeFindings(out *strings.Builder, label string, n int, fs []doctor.Finding) {
	if n >= 0 {
		label += fmt.Sprintf(", %d articles", n)
	}
	if len(fs) == 0 {
		fmt.Fprintf(out, "[%s] no finding\n", label)
		return
	}
	fmt.Fprintf(out, "[%s]\n", label)
	for _, f := range fs {
		fmt.Fprintf(out, "  - %s: count %d", f.Check, f.Count)
		if f.Of != 0 {
			fmt.Fprintf(out, " of %d", f.Of)
		}
		if f.MedianWords != 0 {
			fmt.Fprintf(out, ", median %d words", f.MedianWords)
		}
		if f.Where != "" {
			fmt.Fprintf(out, ", at the %s", f.Where)
		}
		fmt.Fprintf(out, ", samples %v\n", f.Samples)
		if f.Block != "" {
			fmt.Fprintf(out, "    block: %q\n", f.Block)
		}
	}
}

// probeFindings is checks 1-3 over an explicit sample, as feedContentFindings
// runs them without a cfg checkpoint.
func probeFindings(arts []doctor.Article, titles []doctor.Title) []doctor.Finding {
	var fs []doctor.Finding
	if f := doctor.Thin(arts); f != nil {
		fs = append(fs, *f)
	}
	fs = append(fs, doctor.Repeated(context.Background(), arts)...)
	return append(fs, doctor.Duplicates(titles)...)
}

func probeArticles(ctx context.Context, db *DB, id int, until *int64) ([]doctor.Article, error) {
	page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{id}, Limit: sampleSize, Until: until})
	if err != nil {
		return nil, err
	}
	arts := make([]doctor.Article, len(page.Articles))
	for i, a := range page.Articles {
		arts[i] = doctor.Article{ID: a.ID, Title: a.Title, Link: a.Link, Content: a.Content, FetchedAt: a.FetchedAt}
	}
	return arts, nil
}

func probeSampleBefore(ctx context.Context, db *DB, id int, before int64) ([]doctor.Article, []doctor.Title, error) {
	arts, err := probeArticles(ctx, db, id, &before)
	if err != nil {
		return nil, nil, err
	}
	rows, err := db.Tx().FeedTitlesSince(ctx, id, before-doctor.DuplicateDays*86400)
	if err != nil {
		return nil, nil, err
	}
	var titles []doctor.Title
	for _, r := range rows {
		if r.FetchedAt < before {
			titles = append(titles, doctor.Title{ID: r.ID, Title: r.Title, FetchedAt: r.FetchedAt})
		}
	}
	return arts, titles, nil
}

// probeStrip applies one #strip token to feed id's newest 10 articles.
func probeStrip(ctx context.Context, db *DB, out *strings.Builder, id int, token string) error {
	arts, err := probeArticles(ctx, db, id, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "[%s on the newest %d]\n", token, len(arts))
	after := slices.Clone(arts)
	held := 0
	for i, a := range arts {
		item := &mod.RawItem{Content: a.Content, Title: a.Title}
		if err := mod.Process(ctx, token, item); err != nil {
			return fmt.Errorf("feed %d: %s: %w", id, token, err)
		}
		w0, w1 := mod.Words(doctor.ThinText(a.Content)), mod.Words(doctor.ThinText(item.Content))
		verdict := "no match"
		switch n := item.Notes; {
		case len(n) > 0 && n[0].Kind == mod.NoteStripHeld:
			verdict = "HELD: " + n[0].Reason
			held++
		case w1 < w0:
			verdict = fmt.Sprintf("removed %d of %d words", w0-w1, w0)
		case item.Content != a.Content:
			verdict = "removed media or markup only (0 words)"
		}
		fmt.Fprintf(out, "  article %d: %s\n", a.ID, verdict)
		after[i].Content = item.Content
	}
	fmt.Fprintf(out, "  guard held %d of %d\n", held, len(arts))
	writeProbeFindings(out, "after the strip", len(after), probeFindings(after, nil))
	return nil
}

func TestDoctorProbeParsesStrips(t *testing.T) {
	got, err := parseProbeStrips(`30=#strip select="div.a, div.b",49=#strip block="/^x, y 3=#strip z$/i", 44=#strip block=/^q$/`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{
		30: `#strip select="div.a, div.b"`,
		49: `#strip block="/^x, y 3=#strip z$/i"`,
		44: `#strip block=/^q$/`,
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("feed %d: got %q, want %q", id, got[id], w)
		}
	}
	// The corpus run's exact value (the brief's step 5).
	got, err = parseProbeStrips(`30=#strip select="div.note-b",49=#strip block="/^la noticia .* fue publicada originalmente en .* por .*$/i",44=#strip block="/^the post .* first appeared on .*$/i"`)
	if err != nil {
		t.Fatal(err)
	}
	want = map[int]string{
		30: `#strip select="div.note-b"`,
		49: `#strip block="/^la noticia .* fue publicada originalmente en .* por .*$/i"`,
		44: `#strip block="/^the post .* first appeared on .*$/i"`,
	}
	if len(got) != len(want) {
		t.Fatalf("corpus value: got %v", got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("corpus value, feed %d: got %q, want %q", id, got[id], w)
		}
	}
	for _, bad := range []string{"x", "30=select=a"} {
		if _, err := parseProbeStrips(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// The probe's report runs end to end over a store of this test's own.
func TestDoctorProbeReport(t *testing.T) {
	db, dir := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 65, "Credit line goes here")
	closeStore()
	before := time.Now().Add(time.Hour).Unix()
	out := runDoctorProbe(t, dir, &before, map[int]string{f.id: `#strip block="/^credit line goes here$/i"`})
	for _, want := range []string{"=== feed", "[newest 10", "thin", "repeated", "removed 4 of", "after the strip", "10 newest before"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}
