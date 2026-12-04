package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"drr/engine"
)

// `drr category` (D136, the categories design §6.2): the topic
// tree's verbs, shaped like `drr watch`. Every mutation validates before it
// takes the write lock (validateCategory), and a deletion runs in budgeted
// sessions of its own (removeCategory), so it holds no session around it.
type CategoryGroup struct {
	Ls      CategoryLsCmd      `cmd:"" help:"List the category branches depth first, with their article counts."`
	Add     CategoryAddCmd     `cmd:"" help:"Add a branch (appended after its siblings). Prints its id."`
	Set     CategorySetCmd     `cmd:"" help:"Rename, re-describe, change the sources of, or open or close a branch (siblings are alphabetical)."`
	Rm      CategoryRmCmd      `cmd:"" help:"Delete a branch, its sub-branches and all of their hits."`
	Profile CategoryProfileCmd `cmd:"" help:"Print the relevance profile, or set it (profile set <text> | profile set --file PATH) or clear it (profile --clear)."`
	Sources CategorySourcesCmd `cmd:"" help:"Print the tree's own sources (tags and feeds sorted over the whole tree), or set them with --tags/--feeds."`
	Sort    CategorySortCmd    `cmd:"" help:"Sort (or re-sort) the articles fetched in a time range, from this process. Needs --categorize-key-file."`
}

// categoryView is one branch as the overview and `drr category ls` print it
// (id, parent -1 for a top-level one, and the counters).
type categoryView struct {
	ID          int64  `json:"id" yaml:"id"`
	Parent      int64  `json:"parent" yaml:"parent"`
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description" yaml:"description"`
	Pos         int    `json:"pos" yaml:"pos"`
	Total       int64  `json:"total" yaml:"total"`
	Unread      int64  `json:"unread" yaml:"unread"`
	// Tags and Feeds are the sources the branch claims (D137), always
	// present, [] when none.
	Tags  []string `json:"tags" yaml:"tags"`
	Feeds []int64  `json:"feeds" yaml:"feeds"`
	// Closed: only the branch's own sources' articles are sorted into its
	// subtree (D141), always present.
	Closed bool `json:"closed" yaml:"closed"`
	// Tier is the branch's fixed relevance tier as a name, null when none
	// (D189).
	Tier *string `json:"tier" yaml:"tier"`
}

// viewOfCategory is c as the overview and ls print it; c's Tags and Feeds
// are never nil (engine.Category), so each prints [] when empty.
func viewOfCategory(c engine.Category) categoryView {
	return categoryView{ID: c.ID, Parent: c.Parent, Name: c.Name, Description: c.Description, Pos: c.Pos, Total: c.Total, Unread: c.Unread,
		Tags: c.Tags, Feeds: c.Feeds, Closed: c.Closed, Tier: tierView(c.Tier)}
}

// treeSourcesView is the tree's own sources as the overview, `drr category
// sources` and MCP print them (D138), always present, [] when none.
type treeSourcesView struct {
	Tags  []string `json:"tags" yaml:"tags"`
	Feeds []int64  `json:"feeds" yaml:"feeds"`
}

// treeSources reads the tree's own sources in db's session: RootSources'
// lists are never nil, so each prints [] when empty.
func (db *DB) treeSources(ctx context.Context) (treeSourcesView, error) {
	tags, feeds, err := db.Tx().RootSources(ctx)
	return treeSourcesView{Tags: tags, Feeds: feeds}, err
}

// categoryLsView is a branch with its a/b/c path, what ls prints.
type categoryLsView struct {
	categoryView `yaml:",inline"`
	Path         string `json:"path" yaml:"path"`
}

// CategoryLsCmd lists the live branches, depth first, then the relevance
// line on stderr (D189), so stdout stays the bare document.
type CategoryLsCmd struct {
	formatFlag
}

func (o *CategoryLsCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		cats, err := db.Tx().Categories(ctx)
		if err != nil {
			return err
		}
		paths := engine.CategoryPaths(cats)
		out := make([]categoryLsView, 0, len(cats))
		for _, c := range cats {
			out = append(out, categoryLsView{categoryView: viewOfCategory(c), Path: paths[c.ID]})
		}
		var rel relevanceView
		if rel.Profile, err = db.Tx().Profile(ctx); err != nil {
			return err
		}
		if rel.Breakdown, err = db.Tx().TierBreakdown(ctx, time.Now().Add(-sortWindow).Unix()); err != nil {
			return err
		}
		if err := printFormatted(o.Format, out); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stderr, "relevance: "+relevanceSummary(rel))
		return err
	})
}

// relevanceSummary is the overview's relevance block as one line, worded as
// the reader's Categories status tail (D189): "no profile" when it
// is empty; else each tier's share of the scored articles, most relevant
// first, and " · N unscored" when there are any; with nothing scored, the
// unscored count alone — "0 unscored" for an empty window, where the reader
// shows no tail, so the line never ends at "relevance: ".
func relevanceSummary(rel relevanceView) string {
	if rel.Profile == "" {
		return "no profile"
	}
	b := rel.Breakdown
	unscored := fmt.Sprintf("%d unscored", b[0])
	scored := b.AtOrAbove(engine.TierSkip) - b[0] // every bucket but the unscored
	if scored == 0 {
		return unscored
	}
	parts := make([]string, 0, engine.TierBuckets)
	for t := engine.TierMust; t >= engine.TierSkip; t-- {
		// The share in whole percent, half up, as the reader's Math.round.
		pct := (b[engine.TierBucket(&t)]*200 + scored) / (2 * scored)
		parts = append(parts, fmt.Sprintf("%s %d %%", engine.TierName(t), pct))
	}
	if b[0] > 0 {
		parts = append(parts, unscored)
	}
	return strings.Join(parts, " · ")
}

// CategoryAddCmd adds a branch. The description is the remaining positional
// arguments joined with spaces, as `drr watch set`'s match is.
type CategoryAddCmd struct {
	Parent      int64    `help:"Parent branch id (-1, the default, is the top level)." default:"-1"`
	Name        string   `arg:"" help:"Branch name: 1 to 64 bytes, no '/' or control characters, unique among its siblings."`
	Description []string `arg:"" optional:"" help:"What belongs in this branch: the instructions the model follows (at most 600 characters)."`
	Tags        *string  `help:"Tags the branch claims as sources, comma separated: its articles are sorted only within its subtree."`
	Feeds       *string  `help:"Feed ids the branch claims as sources, comma separated."`
	Tier        *string  `help:"Fixed relevance tier of the branch's articles: skip, maybe, read, must or none."`
}

func (o *CategoryAddCmd) Run() error {
	tp, fp, err := parseSources(o.Tags, o.Feeds)
	if err != nil {
		return err
	}
	tier, err := tierNew(o.Tier)
	if err != nil {
		return err
	}
	nc := engine.NewCategory{Parent: o.Parent, Name: o.Name, Description: strings.Join(o.Description, " "),
		Tags: orZero(tp), Feeds: orZero(fp), Tier: tier}
	id, err := addCategory(context.Background(), nc)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, id)
	return err
}

// parseSources reads the --tags and --feeds flags: nil for an absent flag, a
// pointer to an empty list for an empty one (which clears on set).
func parseSources(tags, feeds *string) (ts *[]string, fs *[]int64, err error) {
	if tags != nil {
		ts = &[]string{}
		if *tags != "" {
			for _, t := range strings.Split(*tags, ",") {
				*ts = append(*ts, strings.TrimSpace(t))
			}
		}
	}
	if feeds != nil {
		fs = &[]int64{}
		if *feeds != "" {
			for _, f := range strings.Split(*feeds, ",") {
				n, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64)
				if err != nil {
					return nil, nil, fmt.Errorf("--feeds: %q is not a feed id", f)
				}
				*fs = append(*fs, n)
			}
		}
	}
	return ts, fs, nil
}

// CategorySetCmd changes the fields it is given. --closed is
// --closed=true|false (D141; kong reads a *bool as a switch, so a
// bare --closed is true), and an absent flag leaves the branch as it is.
type CategorySetCmd struct {
	ID          int64   `arg:"" help:"Branch id."`
	Name        *string `help:"New name."`
	Description *string `help:"New description."`
	Tags        *string `help:"Replace the tag sources, comma separated; --tags= clears them, an absent flag leaves them."`
	Feeds       *string `help:"Replace the feed sources (ids), comma separated; --feeds= clears them, an absent flag leaves them."`
	Tier        *string `help:"Fixed relevance tier: skip, maybe, read, must; none clears it, an absent flag leaves it. Changing it makes the sorter re-judge articles."`
	Closed      *bool   `help:"--closed=true (or --closed) sorts only the articles of the branch's own sources, and its sub-branches', into its subtree: no other article is filed there. --closed=false opens it again; an absent flag leaves it."`
}

func (o *CategorySetCmd) Run() error {
	if o.Name == nil && o.Description == nil && o.Tags == nil && o.Feeds == nil && o.Closed == nil && o.Tier == nil {
		return errors.New("category set: nothing to change; give --name, --description, --tags, --feeds, --closed or --tier")
	}
	p := engine.CategoryPatch{Name: o.Name, Description: o.Description, Closed: o.Closed}
	var err error
	if p.Tags, p.Feeds, err = parseSources(o.Tags, o.Feeds); err != nil {
		return err
	}
	if p.Tier, err = tierPatch(o.Tier); err != nil {
		return err
	}
	return updateCategory(context.Background(), o.ID, p)
}

// CategoryProfileCmd prints the relevance profile ("(none)" when empty),
// sets it (`profile set <text...>` or `profile set --file PATH`) or clears it
// (`profile --clear`) (D189).
type CategoryProfileCmd struct {
	Args  []string `arg:"" optional:"" help:"set followed by the profile text."`
	File  string   `type:"path" help:"With set: read the profile from this file."`
	Clear bool     `help:"Clear the profile."`
}

func (o *CategoryProfileCmd) Run() error {
	ctx := context.Background()
	switch {
	case o.Clear:
		if len(o.Args) > 0 || o.File != "" {
			return errors.New("category profile: --clear takes nothing else")
		}
		_, _, err := storeProfile(ctx, "")
		return err
	case len(o.Args) == 0 && o.File == "":
		var p string
		if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
			p, err = db.Tx().Profile(ctx)
			return err
		}); err != nil {
			return err
		}
		if p == "" {
			p = "(none)"
		}
		_, err := fmt.Fprintln(stdout, p)
		return err
	case len(o.Args) == 0 || o.Args[0] != "set":
		return errors.New("category profile: give set <text>, set --file PATH or --clear")
	}
	text := strings.Join(o.Args[1:], " ")
	if o.File != "" {
		if text != "" {
			return errors.New("category profile: give the text or --file, not both")
		}
		b, err := os.ReadFile(o.File)
		if err != nil {
			return err
		}
		text = string(b)
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("category profile set: give the profile text or --file PATH (--clear empties it)")
	}
	_, _, err := storeProfile(ctx, text)
	return err
}

// CategorySourcesCmd prints the tree's own sources, or with --tags and/or
// --feeds sets them (D138): elements trimmed, an empty value clears, an
// absent flag leaves its list.
type CategorySourcesCmd struct {
	formatFlag
	Tags  *string `help:"Replace the tags the whole tree claims, comma separated; --tags= clears them, an absent flag leaves them."`
	Feeds *string `help:"Replace the feeds (ids) the whole tree claims, comma separated; --feeds= clears them, an absent flag leaves them."`
}

func (o *CategorySourcesCmd) Run() error {
	if o.Tags != nil || o.Feeds != nil {
		tp, fp, err := parseSources(o.Tags, o.Feeds)
		if err != nil {
			return err
		}
		return setTreeSources(context.Background(), tp, fp)
	}
	return withDB(false, func(ctx context.Context, db *DB) error {
		ts, err := db.treeSources(ctx)
		if err != nil {
			return err
		}
		return printFormatted(o.Format, ts)
	})
}

// CategoryRmCmd deletes a branch and its subtree.
type CategoryRmCmd struct {
	ID int64 `arg:"" help:"Branch id."`
}

func (o *CategoryRmCmd) Run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	hits, err := removeCategory(ctx, o.ID, nil)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "deleted category %d and %d hits\n", o.ID, hits)
	return err
}

// CategorySortCmd sorts a time range with a sorter of its own (the design's
// §5.4): articles fetched in [--since, --until), in rounds, until none in the
// range is left unsorted; with --again (D136), every article in
// the range once, whatever its sorts row says, so a re-sort needs no tree
// edit and an unsortable article gets its SortMissLimit tries again (spec
// §4): each article's first miss of the run restarts its count.
type CategorySortCmd struct {
	Since string `short:"s" required:"" help:"Sort articles fetched at or after this time: a duration before now (24h, 7d, 2w), a date (2026-07-15), or an RFC3339 instant."`
	Until string `short:"u" optional:"" help:"Only articles fetched before this time (exclusive); default now."`
	Calls int    `optional:"" help:"Claude API calls per round (at least 3); default --categorize-calls."`
	Again bool   `help:"Re-sort every article in the range whatever its sorting says (sorted, unsortable or pending), each sent once under the current tree, with its three tries afresh: one left out of an answer is sent again until it is sorted or unsortable once more. Without it only the articles not sorted under the current tree are sent."`

	Categorize categorizeFlags `embed:"" group:"Category sorting flags:"`
}

func (o *CategorySortCmd) Run() error {
	if o.Categorize.CategorizeKeyFile == "" {
		return errors.New("category sort: --categorize-key-file is required (the Claude API key that sorts articles)")
	}
	s, err := newSorter(o.Categorize)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	n, err := sortRange(ctx, s, o.Since, o.Until, o.Calls, o.Again)
	_, perr := fmt.Fprintf(stdout, "sorted %d articles\n", n)
	return errors.Join(err, perr)
}

// categorySortStagnant is how many rounds in a row may sort nothing while
// unsorted articles remain before sortRange gives up (a round makes progress
// by sorting, or by marking an article unsortable, which ends its candidacy).
const categorySortStagnant = 3

// sortRange resolves the window with `drr art`'s parser, maps it to an
// article-id range, and runs s's rounds over it until no article in it is
// left unsorted under the current tree; with again, until every article in
// it has been sent once and none it sent is left unsorted (sortScope). calls
// is the budget of one round (0 is the sorter's own). It returns how many
// articles it sorted, with the error that stopped it: a failed round, an
// outage or a configuration error.
func sortRange(ctx context.Context, s *sorter, sinceStr, untilStr string, calls int, again bool) (int, error) {
	since, until, err := parseWindow(sinceStr, untilStr, time.Now(), "--since", "--until")
	if err != nil {
		return 0, err
	}
	if since == nil {
		return 0, errors.New("category sort: --since is required")
	}
	if calls == 0 {
		calls = s.calls
	}
	if calls < sortMinCalls {
		return 0, fmt.Errorf("category sort: --calls %d: want at least %d", calls, sortMinCalls)
	}
	var from, upto int64 = 0, math.MaxInt64
	var found bool
	err = withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var ok bool
		var err error
		if from, ok, err = db.Tx().SortWindowStart(ctx, *since); err != nil || !ok {
			return err
		}
		found = true
		if until != nil {
			// The first article fetched at or after until ends the range.
			end, ok, err := db.Tx().SortWindowStart(ctx, *until)
			if err != nil {
				return err
			}
			if ok {
				upto = end - 1
			}
		}
		return nil
	})
	if err != nil || !found || from > upto {
		return 0, err
	}
	sc := &sortScope{from: from, upto: upto}
	if again {
		sc = againScope(from, upto)
	}
	total, stagnant := 0, 0
	for {
		n, err := s.roundOver(ctx, sc, calls)
		total += n
		if err != nil {
			return total, err
		}
		// What is left is judged under the real tree and claims: the
		// claimed articles not settled under it and, again, those the run has
		// not sent yet or still carries (an article settled before the run
		// may be one). An owed id whose claim went after the last plan is left
		// for one more round (D138).
		var left []int64
		if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
			left, err = sc.unsettled(ctx, db, 1)
			return err
		}); err != nil {
			return total, err
		}
		if len(left) == 0 && (!again || !s.carrying()) {
			return total, nil
		}
		if n > 0 {
			stagnant = 0
		} else if stagnant++; stagnant >= categorySortStagnant {
			if len(left) == 0 {
				return total, fmt.Errorf("category sort: %d rounds in a row sorted nothing and articles whose calls failed remain", stagnant)
			}
			return total, fmt.Errorf("category sort: %d rounds in a row sorted nothing and articles remain (the first is %d)", stagnant, left[0])
		}
	}
}
