package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/internal/jsonx"
)

// TestCategorizeEffortProbe measures the categorize efforts against the
// Claude API (D136): a measurement, never a gate, skipped unless
// DRR_CATEGORIZE_PROBE names a key file, since it spends real money (about
// $0.15 an effort). It classifies the spike's sample (sample.json, the
// tree of tree-and-prompt.txt) at each effort of DRR_CATEGORIZE_PROBE_EFFORTS
// (default "low,medium"; "none" is low with thinking off) through classifier.classify in batches of
// sortBatch, and logs per effort the agreement with labels-medium.json per
// top-level branch, the articles whose branches differ, and the tokens and
// their cost at Haiku 5.5's rates. The spike's files are git-ignored
// planning material: DRR_CATEGORIZE_PROBE_DIR names their directory,
// defaulting to the main checkout's docs/superpowers/plans/2026-10-23-categories-spike.
//
//	cd backend && DRR_CATEGORIZE_PROBE=/path/to/key go test -run TestCategorizeEffortProbe -v -timeout 30m .
func TestCategorizeEffortProbe(t *testing.T) {
	key := os.Getenv("DRR_CATEGORIZE_PROBE")
	if key == "" {
		t.Skip("DRR_CATEGORIZE_PROBE names no key file: the probe spends real money")
	}
	dir := os.Getenv("DRR_CATEGORIZE_PROBE_DIR")
	if dir == "" {
		out, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
		if err != nil {
			t.Fatalf("no DRR_CATEGORIZE_PROBE_DIR and no git checkout to find the spike in: %v", err)
		}
		dir = filepath.Join(strings.TrimSpace(string(out)), "..", "docs", "superpowers", "plans", "2026-10-23-categories-spike")
	}
	efforts := strings.Split(cmpOr(os.Getenv("DRR_CATEGORIZE_PROBE_EFFORTS"), "low,medium"), ",")

	var arts []sortArticle
	readProbeJSON(t, filepath.Join(dir, "sample.json"), &arts)
	var labels map[string][]string
	readProbeJSON(t, filepath.Join(dir, "labels-medium.json"), &labels)
	tree := readProbeTree(t, filepath.Join(dir, "tree-and-prompt.txt"))
	pathOf := make(map[int64]string, len(tree))
	for _, b := range tree {
		pathOf[b.ID] = b.Path
	}
	t.Logf("sample: %d articles, %d labelled, %d branches", len(arts), len(labels), len(tree))

	for _, effort := range efforts {
		effort = strings.TrimSpace(effort)
		// "none" is effort low with thinking off.
		level := effort
		if effort == "none" {
			level = "low"
		}
		c, err := newClassifier(categorizeFlags{
			CategorizeKeyFile: key,
			CategorizeModel:   "claude-haiku-5-5",
			CategorizeEffort:  level,
			CategorizeTimeout: 5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		c.noThinking = effort == "none"
		start := time.Now()
		got, use, failed := probeClassify(c, tree, arts)
		took := time.Since(start)
		// Haiku 5.5 at a prompt of 100K tokens or fewer: $0.10 / $0.50 per
		// million input / output; cache reads 0.1x, 5-minute cache writes 1.25x.
		cost := (float64(use.Input)*0.10 + float64(use.CacheCreation)*0.125 + float64(use.CacheRead)*0.01 + float64(use.Output)*0.50) / 1e6
		t.Logf("effort %s: %d of %d articles answered, %d batches failed, %s; tokens in %d (cache write %d, read %d), out %d; cost $%.4f",
			effort, len(got), len(arts), failed, took.Round(time.Second), use.Input, use.CacheCreation, use.CacheRead, use.Output, cost)
		logProbeAgreement(t, effort, arts, labels, got, pathOf)
	}
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func readProbeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := jsonx.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// readProbeTree reads the spike's tree: the "path: description" lines
// between the prompt's first and second blank lines.
func readProbeTree(t *testing.T, path string) []treePath {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var tree []treePath
	blanks := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			if blanks++; blanks == 2 {
				break
			}
			continue
		}
		if blanks != 1 {
			continue
		}
		p, desc, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("%s: tree line %q has no description", path, line)
		}
		tree = append(tree, treePath{ID: int64(len(tree)), Path: p, Description: desc})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tree) == 0 {
		t.Fatalf("%s: no tree lines", path)
	}
	return tree
}

// probeClassify sorts arts in batches of sortBatch, four calls at a time,
// and returns the verdicts, the summed usage and the failed batches.
func probeClassify(c *classifier, tree []treePath, arts []sortArticle) (map[int64][]int64, classifyUsage, int) {
	var (
		mu     sync.Mutex
		got    = map[int64][]int64{}
		use    classifyUsage
		failed int
		wg     sync.WaitGroup
	)
	sem := make(chan struct{}, 4)
	for batch := range slices.Chunk(arts, sortBatch) {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			v, u, err := c.classify(context.Background(), tree, nil, batch)
			mu.Lock()
			defer mu.Unlock()
			use.Input += u.Input
			use.Output += u.Output
			use.CacheCreation += u.CacheCreation
			use.CacheRead += u.CacheRead
			if err != nil {
				failed++
				fmt.Fprintf(os.Stderr, "batch from id %d failed: %v\n", batch[0].ID, err)
				return
			}
			for id, cats := range v {
				got[id] = cats
			}
		}()
	}
	wg.Wait()
	return got, use, failed
}

// probeLabel normalises a spike label: a proposed sub-branch ("a/+b")
// counts as its parent, since the article belongs there.
func probeLabel(p string) string {
	if i := strings.Index(p, "/+"); i >= 0 {
		return p[:i]
	}
	return p
}

func probeTop(p string) string {
	top, _, _ := strings.Cut(p, "/")
	return top
}

// logProbeAgreement logs, per top-level branch, the articles both put
// there, the labels' alone and the probe's alone; then the articles whose
// full path sets differ, at most 60 of them.
func logProbeAgreement(t *testing.T, effort string, arts []sortArticle, labels map[string][]string, got map[int64][]int64, pathOf map[int64]string) {
	t.Helper()
	type counts struct{ both, labelOnly, probeOnly int }
	tops := map[string]*counts{}
	topOf := func(name string) *counts {
		if tops[name] == nil {
			tops[name] = &counts{}
		}
		return tops[name]
	}
	same, missing := 0, 0
	var diffs []string
	for _, a := range arts {
		want := map[string]bool{}
		for _, p := range labels[fmt.Sprint(a.ID)] {
			want[probeLabel(p)] = true
		}
		cats, ok := got[a.ID]
		if !ok {
			missing++
			continue
		}
		have := map[string]bool{}
		for _, id := range cats {
			have[pathOf[id]] = true
		}
		wantTop, haveTop := map[string]bool{}, map[string]bool{}
		for p := range want {
			wantTop[probeTop(p)] = true
		}
		for p := range have {
			haveTop[probeTop(p)] = true
		}
		for name := range wantTop {
			if haveTop[name] {
				topOf(name).both++
			} else {
				topOf(name).labelOnly++
			}
		}
		for name := range haveTop {
			if !wantTop[name] {
				topOf(name).probeOnly++
			}
		}
		if equalSets(want, have) {
			same++
			continue
		}
		diffs = append(diffs, fmt.Sprintf("  %d %q [%s] labels %v, %s %v", a.ID, a.Title, a.Feed, sortedKeys(want), effort, sortedKeys(have)))
	}
	t.Logf("effort %s: %d of %d answered articles have the labels' exact paths; %d unanswered", effort, same, len(arts)-missing, missing)
	names := make([]string, 0, len(tops))
	for name := range tops {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		c := tops[name]
		t.Logf("effort %s: %-12s both %4d, labels only %4d, %s only %4d", effort, name, c.both, c.labelOnly, effort, c.probeOnly)
	}
	if len(diffs) > 60 {
		t.Logf("effort %s: first 60 of %d articles whose paths differ:\n%s", effort, len(diffs), strings.Join(diffs[:60], "\n"))
	} else if len(diffs) > 0 {
		t.Logf("effort %s: %d articles whose paths differ:\n%s", effort, len(diffs), strings.Join(diffs, "\n"))
	}
}

func equalSets(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
