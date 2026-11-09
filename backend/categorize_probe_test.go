package main

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/engine"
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
// their cost at the model's rates (D158). The spike's files are git-ignored
// planning material: DRR_CATEGORIZE_PROBE_DIR names their directory,
// defaulting to the main checkout's docs/superpowers/plans/2026-10-23-categories-spike.
//
// DRR_CATEGORIZE_PROBE_MODEL names the model (default claude-haiku-5-5; the
// price table knows it and claude-sonnet-5-5).
//
// DRR_CATEGORIZE_PROBE_CLOSED, <branch path>=<tag> (offers=ofertas, say),
// simulates that branch closed with the tag as its source (D141):
// the tag's articles go in calls scoped to the branch, over its subtree,
// where an empty answer counts as the branch itself; every other article goes
// over the whole tree less the branch's subtree (callableTree, as a round
// would send them). The agreement is logged as without it.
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
	model := cmpOr(os.Getenv("DRR_CATEGORIZE_PROBE_MODEL"), "claude-haiku-5-5")
	// $ per million input / output tokens at a prompt of 100K tokens or fewer.
	prices := map[string][2]float64{"claude-haiku-5-5": {0.10, 0.50}, "claude-sonnet-5-5": {2, 10}}
	price, ok := prices[model]
	if !ok {
		t.Fatalf("DRR_CATEGORIZE_PROBE_MODEL %q has no price in the probe's table", model)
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
	var closed *probeClosed
	if spec := os.Getenv("DRR_CATEGORIZE_PROBE_CLOSED"); spec != "" {
		closed = newProbeClosed(t, spec, tree, arts)
	}

	for _, effort := range efforts {
		effort = strings.TrimSpace(effort)
		// "none" is effort low with thinking off.
		level := effort
		if effort == "none" {
			level = "low"
		}
		c, err := newClassifier(categorizeFlags{
			CategorizeKeyFile: key,
			CategorizeModel:   model,
			CategorizeEffort:  level,
			CategorizeTimeout: 5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		c.noThinking = effort == "none"
		start := time.Now()
		var got map[int64][]int64
		var use classifyUsage
		var failed int
		if closed == nil {
			got, use, failed = probeClassify(c, tree, nil, arts)
		} else {
			got, use, failed = closed.classify(c, arts)
		}
		took := time.Since(start)
		// Cache reads 0.1x input, 1-hour cache writes 2x (the sorter's
		// system block is cached for an hour, D189).
		cost := (float64(use.Input)*price[0] + float64(use.CacheCreation)*price[0]*2 + float64(use.CacheRead)*price[0]*0.1 + float64(use.Output)*price[1]) / 1e6
		t.Logf("model %s effort %s: %d of %d articles answered, %d batches failed, %s; tokens in %d (cache write %d, read %d), out %d; cost $%.4f",
			model, effort, len(got), len(arts), failed, took.Round(time.Second), use.Input, use.CacheCreation, use.CacheRead, use.Output, cost)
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

// probeClosed is DRR_CATEGORIZE_PROBE_CLOSED's closed branch (D141):
// the branch scope, closed, whose own source is tag; scoped is what its
// calls offer, and open what the whole tree's calls offer.
type probeClosed struct {
	scope        treePath
	tag          string
	scoped, open []treePath
}

// newProbeClosed reads spec, <branch path>=<tag>, against the spike's tree,
// whose parents are its paths' heads, and logs the split arts will take.
func newProbeClosed(t *testing.T, spec string, tree []treePath, arts []sortArticle) *probeClosed {
	t.Helper()
	path, tag, ok := strings.Cut(spec, "=")
	if !ok || path == "" || tag == "" {
		t.Fatalf("DRR_CATEGORIZE_PROBE_CLOSED %q: want <branch path>=<tag>", spec)
	}
	byPath := make(map[string]treePath, len(tree))
	for _, b := range tree {
		byPath[b.Path] = b
	}
	cats := make([]engine.Category, 0, len(tree))
	for _, b := range tree {
		c := engine.Category{ID: b.ID, Parent: engine.TopLevel}
		if i := strings.LastIndex(b.Path, "/"); i >= 0 {
			p, ok := byPath[b.Path[:i]]
			if !ok {
				t.Fatalf("the spike's branch %q has no parent %q in the tree", b.Path, b.Path[:i])
			}
			c.Parent = p.ID
		}
		cats = append(cats, c)
	}
	anc := engine.CategoryAncestors(cats)
	scope, ok := byPath[path]
	if !ok {
		t.Fatalf("DRR_CATEGORIZE_PROBE_CLOSED %q: the spike's tree has no branch %q", spec, path)
	}
	closed := map[int64]bool{scope.ID: true}
	p := &probeClosed{
		scope:  scope,
		tag:    tag,
		scoped: callableTree(tree, closed, anc, scope.ID),
		open:   callableTree(tree, closed, anc, engine.NoCategory),
	}
	mine := 0
	for _, a := range arts {
		if a.Tag == tag {
			mine++
		}
	}
	t.Logf("closed %s: %d articles of tag %q in calls scoped to it over %d branches; the other %d over the whole tree less it, %d branches",
		path, mine, tag, len(p.scoped), len(arts)-mine, len(p.open))
	return p
}

// classify sorts arts as a round would with the branch closed: the tag's
// articles in calls scoped to it (placed at it with no call when its
// subtree is empty), the others over the open tree (on No category with no
// call when it is empty). It returns what probeClassify returns, summed.
func (p *probeClosed) classify(c *classifier, arts []sortArticle) (map[int64][]int64, classifyUsage, int) {
	var mine, rest []sortArticle
	for _, a := range arts {
		if a.Tag == p.tag {
			mine = append(mine, a)
		} else {
			rest = append(rest, a)
		}
	}
	got := map[int64][]int64{}
	var use classifyUsage
	failed := 0
	run := func(tree []treePath, scope *treePath, arts []sortArticle, none []int64) {
		if len(tree) == 0 {
			for _, a := range arts {
				got[a.ID] = none
			}
			return
		}
		g, u, f := probeClassify(c, tree, scope, arts)
		maps.Copy(got, g)
		addUsage(&use, u)
		failed += f
	}
	run(p.scoped, &p.scope, mine, []int64{p.scope.ID})
	run(p.open, nil, rest, []int64{})
	return got, use, failed
}

func addUsage(sum *classifyUsage, u classifyUsage) {
	sum.Input += u.Input
	sum.Output += u.Output
	sum.CacheCreation += u.CacheCreation
	sum.CacheRead += u.CacheRead
}

// probeClassify sorts arts in batches of sortBatch, four calls at a time,
// and returns the verdicts, the summed usage and the failed batches. A
// non-nil scope makes each call scoped to it (tree being what it offers),
// where an empty answer counts as the scope, as a round's write reads it
// (D137).
func probeClassify(c *classifier, tree []treePath, scope *treePath, arts []sortArticle) (map[int64][]int64, classifyUsage, int) {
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
			v, u, err := c.classify(context.Background(), tree, scope, "", batch)
			mu.Lock()
			defer mu.Unlock()
			addUsage(&use, u)
			if err != nil {
				failed++
				fmt.Fprintf(os.Stderr, "batch from id %d failed: %v\n", batch[0].ID, err)
				return
			}
			for id, cv := range v {
				cats := cv.Cats
				if len(cats) == 0 && scope != nil {
					cats = []int64{scope.ID}
				}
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
