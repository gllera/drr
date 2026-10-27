package mod_test

import (
	"cmp"
	"database/sql"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/mod"
)

// TestHTMLAmplifyProbe is D110's measurement harness, skipped unless
// DRR_HTML_PROBE names a directory: the drr.db in it, a copy of a data dir's
// (opened read-only and immutable, never written), has every stored body
// scanned; every .body file under it is scanned as an item's content as it
// reaches the pipeline, and every .html file as a page #readability fetched.
// It prints the most formatting elements each document holds active at once
// and the clone units it spends per byte, both over the whole document, as
// quantiles and maxima, how many each candidate limit would flag, and the
// current guard's verdicts (mod.Amplifies; a page is measured as the text
// mod.ParsePage scans, read without a header). Bodies are named by article id, files by name, never by link. It is
// a measurement, never a gate.
func TestHTMLAmplifyProbe(t *testing.T) {
	dir := os.Getenv("DRR_HTML_PROBE")
	if dir == "" {
		t.Skip("DRR_HTML_PROBE names a copy of a data dir and/or a directory of .body and .html files; the D110 probe is a measurement, not a gate")
	}
	if db := filepath.Join(dir, engine.FileName); fileExists(db) {
		probeReport(t, "stored bodies", storedBodies(t, db), false)
	}
	probeReport(t, "item contents (.body)", probeFiles(t, dir, ".body"), false)
	probeReport(t, "pages (.html)", probeFiles(t, dir, ".html"), true)
}

// The documents stream past the probe, one at a time: a production store's
// bodies would not fit in memory at once.

type probeDoc struct {
	name string
	src  []byte
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// storedBodies yields every article's content from the drr.db at path.
func storedBodies(t *testing.T, path string) iter.Seq[probeDoc] {
	return func(yield func(probeDoc) bool) {
		db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer db.Close()
		rows, err := db.Query(`SELECT id, body FROM bodies`)
		if err != nil {
			t.Fatalf("read bodies: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var member []byte
			if err := rows.Scan(&id, &member); err != nil {
				t.Fatalf("scan: %v", err)
			}
			js, err := engine.MemberJSON(member)
			if err != nil {
				t.Fatalf("article %d: %v", id, err)
			}
			var ad engine.ArticleData
			if err := jsonx.Unmarshal(js, &ad); err != nil {
				t.Fatalf("article %d: %v", id, err)
			}
			if !yield(probeDoc{name: fmt.Sprintf("article %d", id), src: []byte(ad.Content)}) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read bodies: %v", err)
		}
	}
}

// probeFiles yields every file under dir named with ext.
func probeFiles(t *testing.T, dir, ext string) iter.Seq[probeDoc] {
	return func(yield func(probeDoc) bool) {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ext {
				return err
			}
			src, err := os.ReadFile(path) //nolint:gosec // G122: the operator's own corpus, read once
			if err != nil {
				return err
			}
			if !yield(probeDoc{name: d.Name(), src: src}) {
				return filepath.SkipAll
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read %s files: %v", ext, err)
		}
	}
}

type probeRow struct {
	name           string
	size           int
	reason         string
	active, clones int64
	ratio          float64 // clones per byte
	flagged        bool    // the guard's verdict as built
}

func probeReport(t *testing.T, what string, docs iter.Seq[probeDoc], pages bool) {
	t.Helper()
	var rows []probeRow
	total := 0
	for d := range docs {
		src := d.src
		if pages { // the text ParsePage scans, read without a header
			var err error
			if src, err = mod.DecodePage(d.src, ""); err != nil {
				t.Logf("%s: decode: %v; left out", d.name, err)
				continue
			}
		}
		reason, active, clones := mod.ProbeTree(src)
		r := probeRow{name: d.name, size: len(src), reason: reason, active: active, clones: clones,
			ratio: float64(clones) / float64(max(len(src), 1)), flagged: mod.Amplifies(string(src))}
		rows = append(rows, r)
		total += len(src)
	}
	if len(rows) == 0 {
		t.Logf("%s: none", what)
		return
	}
	t.Logf("%s: %d documents, %d bytes; limits: active > %d, clones > %d per byte + %d",
		what, len(rows), total, mod.MaxActiveFormatting, mod.CloneBudgetPerByte, mod.CloneBudgetBase)

	actives := make([]int64, len(rows))
	ratios := make([]float64, len(rows))
	for i, r := range rows {
		actives[i], ratios[i] = r.active, r.ratio
	}
	slices.Sort(actives)
	slices.Sort(ratios)
	var aq, rq []string
	for _, q := range []float64{0.5, 0.9, 0.99, 0.999, 0.9999, 1} {
		i := min(int(q*float64(len(rows))), len(rows)-1)
		aq = append(aq, fmt.Sprintf("p%g=%d", q*100, actives[i]))
		rq = append(rq, fmt.Sprintf("p%g=%.3f", q*100, ratios[i]))
	}
	t.Logf("  active formatting elements: %s", strings.Join(aq, " "))
	t.Logf("  clones per byte: %s", strings.Join(rq, " "))

	var ac []string
	for _, limit := range []int64{8, 12, 16, 24, 32, 48, 64} {
		n := 0
		for _, r := range rows {
			if r.active > limit {
				n++
			}
		}
		ac = append(ac, fmt.Sprintf(">%d: %d", limit, n))
	}
	t.Logf("  active over: %s", strings.Join(ac, ", "))
	var bc []string
	for _, perByte := range []int64{1, 2, 4} {
		n := 0
		for _, r := range rows {
			if r.clones > perByte*int64(r.size)+mod.CloneBudgetBase {
				n++
			}
		}
		bc = append(bc, fmt.Sprintf("%d/byte: %d", perByte, n))
	}
	t.Logf("  clones over the budget at: %s", strings.Join(bc, ", "))

	reasons := map[string]int{}
	flagged := 0
	for _, r := range rows {
		if r.reason != "" {
			reasons[r.reason]++
		}
		if r.flagged {
			flagged++
		}
	}
	t.Logf("  refused outright: %v; flagged by the guard as built: %d", reasons, flagged)

	slices.SortFunc(rows, func(a, b probeRow) int { return cmp.Compare(b.active, a.active) })
	for _, r := range rows[:min(10, len(rows))] {
		t.Logf("  most active: %s, %d bytes, active %d, %.3f clones/byte, flagged %v %s", r.name, r.size, r.active, r.ratio, r.flagged, r.reason)
	}
	slices.SortFunc(rows, func(a, b probeRow) int { return cmp.Compare(b.ratio, a.ratio) })
	for _, r := range rows[:min(5, len(rows))] {
		t.Logf("  most clones per byte: %s, %d bytes, active %d, %.3f clones/byte", r.name, r.size, r.active, r.ratio)
	}
	for _, r := range rows {
		if r.flagged {
			t.Logf("  flagged: %s, %d bytes, active %d, %.3f clones/byte %s", r.name, r.size, r.active, r.ratio, r.reason)
		}
	}
}
