package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"drr/aitx"
	"drr/doctor"
	"drr/engine"
	"drr/ingest"
	"drr/internal/jsonx"
	"drr/mod"
	"drr/trace"
)

// Replay (D176, spec part F §9.1): a recorded fetch's outside inputs
// run again through the recorded pipe, or through a candidate recipe, pipe or
// ingest, so an agent sees what a change would do to real articles before
// anyone applies it. It is the preview's code path (mod.Compile, the ingest,
// processItemBy) with every outside answer taken from the recording:
//
//   - HTTP (#feed's response, #readability's pages) through
//     trace.ReplayingTransportWith, on the context's client and the ingest's;
//     a GET of an item's link the exchanges do not hold is answered from the
//     item's reference page, when the writer sampled one (replayTape.reference);
//   - #selfhost's outcome per media URL, a shell step's stdout by its token
//     and stdin hash, an ingest command's stdout by its command, through the
//     replayTape (mod.Tape);
//   - an #ai answer by its name, spec digest and input hash, through the
//     tapeRewriter, which calls the API only when asked to (ai "live").
//
// It never makes a network request but that one, never runs a command, and
// writes nothing to drr.db, traces.db or the asset cache. A request, command
// or AI answer the recording does not hold ends that item's replay with
// "not recorded: ‹what›", whatever a fail-open step made of it; a media URL
// with no recorded outcome stays remote and is reported (Unrecorded). The
// steps' fallbacks, which a fetch WARNs about, are logged at DEBUG under the
// label "replay of fetch ‹id›" (mod.WithLogLevel): they are the recording's,
// not news for the operator.

// replayCandidate is what a replay runs instead of the recording's own ingest
// and pipe. Set false replays the recorded ones. Set, it resolves exactly as
// drr_update_feed (and drr feed upd) with the same fields would apply it to
// the recording's feed as drr.db holds it now (D176, replay I1): the
// feed's new recipe, own pipe and own ingest are the candidate's where set,
// else the feed's (FeedRecipe, FeedPipe, FeedIngest), and the ingest and pipe
// it runs are effectiveRecipe's over them, as the fetch after the update
// would run them:
//
//   - a Pipe alone becomes the feed's own pipe over its current recipe, which
//     {pipe} keeps: on a feed whose recipe holds #strip, a candidate
//     ["#strip select=p", "#default"] holds #strip twice, which the
//     update refuses, and so does a run of recordings (checkCandidate);
//   - a Recipe alone runs under the feed's own pipe, which {recipe} keeps: a
//     feed's own ["#embed", "#enclosure", "#default"] replays over the
//     recipe's effective pipe, and an own pipe without #default replays as it
//     was, since the update would change nothing;
//   - both are the Pipe over the Recipe, as given;
//   - the ingest is Ingest, else the feed's own, else the recipe's, else
//     default's: a recipe carries its ingest, or drops the old recipe's;
//   - a field named empty clears, as the update reads it (ClearRecipe,
//     ClearPipe, ClearIngest; candidateOf): recipe "" is the default recipe,
//     and an empty pipe or ingest drops the feed's own for the recipe's.
//
// A recording holds only the ingest its fetch ran, so a candidate whose
// ingest is another ends every item "not recorded: ingest ‹ingest›"
// (replayFetch), never answered with the recorded input.
type replayCandidate struct {
	Recipe string
	Pipe   []string
	Ingest string
	// ClearRecipe, ClearPipe and ClearIngest say the field was named empty,
	// which the update reads as a clear, not as absent (D176).
	ClearRecipe, ClearPipe, ClearIngest bool
	Set                                 bool
	// FeedRecipe, FeedPipe and FeedIngest are the recording's feed as drr.db
	// holds it now, which the caller sets per recording (forFeed): its recipe
	// ("" for none, which runs on default, resolved leniently as a fetch
	// resolves it, recipeFor), its own pipe (nil for none) and its own ingest
	// ("" for none). A feed deleted since (FeedGone) has none of them and
	// resolves over default, its ingest the recorded one unless the
	// candidate names an ingest or a recipe (keepsRecordedIngest): no update
	// can apply to it, and a named recipe's ingest applies as for any feed.
	FeedRecipe string
	FeedPipe   []string
	FeedIngest string
	FeedGone   bool
	// NoCoverage leaves every result's Coverage nil, for a caller that reads
	// none: traceStep replays its item up to twice per step view, and each
	// score runs go-readability over the page (D176).
	NoCoverage bool
}

// candidateOf is the candidate a replay names, its fields read as
// drr_update_feed and drr feed upd read theirs (updateFeedIn, normalizeFeed):
// nil is absent and keeps the feed's; a recipe "" is the default recipe; a
// pipe with no step left (filterPipe) and an ingest "" once trimmed clear the
// feed's own, for the recipe's. Set is whether any field was named.
func candidateOf(recipe *string, pipe *[]string, ingest *string) replayCandidate {
	var c replayCandidate
	if recipe != nil {
		c.Recipe, c.ClearRecipe = *recipe, *recipe == ""
	}
	if pipe != nil {
		c.Pipe = filterPipe(*pipe)
		c.ClearPipe = len(c.Pipe) == 0
	}
	if ingest != nil {
		c.Ingest = strings.TrimSpace(*ingest)
		c.ClearIngest = c.Ingest == ""
	}
	c.Set = recipe != nil || pipe != nil || ingest != nil
	return c
}

// replayFeed is a feed's recipe, own pipe and own ingest, as a candidate
// resolves over them (replayCandidate); Gone is a feed drr.db no longer
// holds (replayFeedOf).
type replayFeed struct {
	Recipe string
	Pipe   []string
	Ingest string
	Gone   bool
}

// replayFeedOf is feeds' entry for feed (replayFeeds), Gone when there is none.
func replayFeedOf(feeds map[int]replayFeed, feed int) replayFeed {
	f, ok := feeds[feed]
	f.Gone = !ok
	return f
}

// over is c resolved over the feed f: FeedRecipe, FeedPipe, FeedIngest and
// FeedGone set from it.
func (c replayCandidate) over(f replayFeed) replayCandidate {
	c.FeedRecipe, c.FeedPipe, c.FeedIngest, c.FeedGone = f.Recipe, f.Pipe, f.Ingest, f.Gone
	return c
}

// forFeed is c for a recording of feed, over feeds' entry for it (replayFeedOf).
func (c replayCandidate) forFeed(feeds map[int]replayFeed, feed int) replayCandidate {
	return c.over(replayFeedOf(feeds, feed))
}

// replayFeeds is every feed's recipe, own pipe and own ingest by id, read in
// the caller's session: what a candidate resolves over (replayCandidate).
func replayFeeds(ctx context.Context, db *DB) (map[int]replayFeed, error) {
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]replayFeed, len(feeds))
	for id, f := range feeds {
		out[id] = replayFeed{Recipe: f.Recipe, Pipe: f.Pipe, Ingest: f.Ingest}
	}
	return out, nil
}

// replayResult is one item's replay. Title, Content, Notes, Dropped and Hash
// are as the recording keeps them (itemOutcome); Content is "" for an item
// the pipe failed on or the replay could not finish. Same compares Hash and
// Dropped with the recording's, only for the recorded pipe on the binary that
// recorded it and with recorded inputs only (nil otherwise, and for an item
// that did not finish, read a page under other request settings or had an AI
// answer from the live engine): false there is a step with hidden randomness,
// a bug. Reference says the item's page was its reference page, which the
// writer fetched after the recording, so Same is nil. Coverage is the content
// against the item's recorded page (its #readability exchange, else its
// reference page; spec §9.4). Err is "not recorded: ‹what›" (the first input
// the recording lacked), the pipe's error, or why the item is not replayed.
// Stripped is what #strip removed from it (mod.RawItem.Stripped: the most-worded
// removals, rendered without inline SVG, scripts, styles or attributes but href
// and alt).
type replayResult struct {
	FetchID    int64            `json:"fetch_id"`
	GUID       uint32           `json:"guid"`
	Article    *int64           `json:"article_id,omitzero"`
	Title      string           `json:"title"`
	Content    string           `json:"content"`
	Notes      []mod.Note       `json:"notes,omitempty"`
	Dropped    string           `json:"dropped,omitempty"`
	Hash       string           `json:"hash,omitempty"`
	Same       *bool            `json:"same,omitzero"`
	Reference  bool             `json:"reference,omitzero"`
	Coverage   *doctor.Coverage `json:"coverage,omitzero"`
	Err        string           `json:"error,omitempty"`
	Unrecorded []string         `json:"unrecorded,omitempty"`
	Stripped   []string         `json:"stripped,omitempty"`
}

// The ai modes of a replay: recorded answers only (the default), or a call
// to the API for an input the recording has no answer for.
const (
	replayAIRecorded = "recorded"
	replayAILive     = "live"
)

// effective is the ingest and pipe the replay runs (replayCandidate): the
// feed as the update would leave it, through effectiveRecipe, which resolves
// a feed's recipe the store no longer holds to default, as the fetch would.
func (c replayCandidate) effective(rec *trace.Recording, recipes map[string]Recipe) (Recipe, error) {
	if !c.Set {
		return Recipe{Ingest: rec.Ingest, Pipe: rec.Pipe}, nil
	}
	if c.Recipe != "" {
		if _, ok := recipes[c.Recipe]; !ok {
			return Recipe{}, refuse("unknown recipe %q", c.Recipe)
		}
	}
	eff := c.applied().effective(recipes)
	if c.keepsRecordedIngest() {
		// The recording's own, not default's, which a fetch of the feed never
		// ran. The up-front check's empty recording has "", which nothing
		// refuses, as nothing refuses a recorded ingest (checkCandidate).
		eff.Ingest = rec.Ingest
	}
	return Recipe{Ingest: eff.Ingest, Pipe: eff.Pipe}, nil
}

// applied is the feed as drr_update_feed would leave it with c's fields: the
// candidate's recipe, own pipe and own ingest where named, else the feed's
// (FeedRecipe, FeedPipe, FeedIngest; a deleted feed has none).
func (c replayCandidate) applied() *Feed {
	f := &Feed{Recipe: c.FeedRecipe, Pipe: c.FeedPipe, Ingest: c.FeedIngest}
	if c.Recipe != "" || c.ClearRecipe {
		f.Recipe = c.Recipe
	}
	if c.Ingest != "" || c.ClearIngest {
		f.Ingest = c.Ingest
	}
	if len(c.Pipe) > 0 || c.ClearPipe {
		f.Pipe = c.Pipe
	}
	return f
}

// keepsRecordedIngest reports whether c replays the recording's ingest over a
// feed drr.db no longer holds (D176): it names neither an ingest nor a
// recipe ("" included, the default recipe). A named recipe's ingest, else
// default's, applies as for any feed.
func (c replayCandidate) keepsRecordedIngest() bool {
	return c.FeedGone && c.Ingest == "" && !c.ClearIngest && c.Recipe == "" && !c.ClearRecipe
}

// updateRefusal is what the write applying c would refuse of the pipe it
// leaves: a second #strip in the feed's effective pipe, by
// the write's own check and message (stripOnePerFeed, which drr_update_feed
// runs, and drr_add_feed for a deleted feed written again; D176). A
// recipe that does not exist is effective's refusal, as it is the write's
// before this one.
func (c replayCandidate) updateRefusal(recipes map[string]Recipe) error {
	if _, ok := recipes[c.Recipe]; c.Recipe != "" && !ok {
		return nil
	}
	if err := stripOnePerFeed(c.applied(), recipes); err != nil {
		return badRequest{err}
	}
	return nil
}

// preparedReplay is a candidate resolved against the store: the ingest and
// pipe it runs, compiled, the AI run its #ai steps use (nil with none), and
// whether its #readability asks for pages otherwise than the recording did
// (readabilityAsksOtherwise).
type preparedReplay struct {
	eff       Recipe
	pipe      *mod.Pipeline
	live      bool
	run       *aiRun
	otherwise bool
}

// readabilityRequest is what a #readability step's request depends on
// besides its URL: the parameters it fetches with, defaulted as the step
// defaults them. Of mod.ReadabilityParams, maxbody is not here: a recorded
// exchange holds the body as the fetch read it, so a smaller maxbody reads
// less of it as a fetch would, and a read past a recorded cut is the
// partial-page report (partialPages); selector picks from the page and asks
// nothing of the origin.
type readabilityRequest struct {
	ua      string
	timeout time.Duration
}

// readabilityRequests is the request settings of each #readability step of
// pipe that fetches its item's page, in order: one with source=content asks
// for none (D179). A step that does not parse is left out: the
// pipe it is in does not compile.
func readabilityRequests(pipe []string) []readabilityRequest {
	var out []readabilityRequest
	for _, tok := range pipe {
		if !mod.ReadabilityReadsLink(tok) {
			continue
		}
		_, p, _ := mod.ParseStep(tok)
		ua, uerr := p.String("ua", mod.ReadabilityUserAgent)
		timeout, terr := p.Duration("timeout", mod.ReadabilityTimeout)
		if uerr != nil || terr != nil {
			continue
		}
		out = append(out, readabilityRequest{ua: ua, timeout: timeout})
	}
	return out
}

// readabilityAsksOtherwise reports whether a #readability of pipe asks for
// its pages with other request settings (ua, timeout) than the
// recorded run's step at the same position: its n-th fetching #readability
// against the recorded pipe's n-th, so a step moved by one put before it is
// the same step (D176, replay M1). An exchange is recorded by method and URL
// alone, so its answer is the old request's: a timeout that a longer one would
// not have hit, a refusal another ua might not have met. A step with no
// recorded counterpart is not compared: what it reads is not recorded, or is
// a reference page.
func readabilityAsksOtherwise(pipe, recorded []string) bool {
	was := readabilityRequests(recorded)
	for n, r := range readabilityRequests(pipe) {
		if n < len(was) && r != was[n] {
			return true
		}
	}
	return false
}

// prepareReplay is every check of a replay that needs no network and no
// recording's inputs: the ai mode, the ingests, the candidate's recipe, the
// pipe's compilation, its transforms and the live engine. replayFetch calls
// it per recording; a run of several calls it once first with an empty
// recording (checkCandidate), so a typo is one refusal, not one failure per
// recording.
func prepareReplay(rec *trace.Recording, fetchID int64, cand replayCandidate, recipes map[string]Recipe,
	transforms map[string]*aitx.Transform, ai string,
) (preparedReplay, error) {
	var live bool
	switch ai {
	case "", replayAIRecorded:
	case replayAILive:
		live = true
	default:
		return preparedReplay{}, refuse("ai must be %q or %q, got %q", replayAIRecorded, replayAILive, ai)
	}
	if !capturable(rec.Ingest) {
		return preparedReplay{}, refuse("fetch %d has the %s ingest, which reads the store: it is never recorded", fetchID, rec.Ingest)
	}
	eff, err := cand.effective(rec, recipes)
	if err != nil {
		return preparedReplay{}, err
	}
	if !capturable(eff.Ingest) {
		return preparedReplay{}, refuse("a replay cannot run the %s ingest: it reads the store", eff.Ingest)
	}
	pipe, err := mod.Compile(eff.Pipe)
	if err != nil {
		err = fmt.Errorf("invalid pipeline %v: %w", eff.Pipe, err)
		if cand.Set {
			err = badRequest{err}
		}
		return preparedReplay{}, err
	}

	var run *aiRun
	if names := mod.AITransforms(eff.Pipe); len(names) > 0 {
		run = &aiRun{transforms: transforms}
		// As a fetch and a preview refuse them, before any answer is
		// looked up or any call made.
		if err := run.unknownTransform(names); err != nil {
			return preparedReplay{}, badRequest{err}
		}
		if live {
			eng, why := usableAI()
			if eng == nil {
				return preparedReplay{}, refuse("ai live: %s", why)
			}
			run.engine = eng
		}
	}
	return preparedReplay{eff: eff, pipe: pipe, live: live, run: run, otherwise: readabilityAsksOtherwise(eff.Pipe, rec.Pipe)}, nil
}

// checkCandidate refuses a candidate before any recording runs: what the
// update applying it would refuse of its pipe (updateRefusal: a second
// #strip, with the update's message), and what the run would
// refuse: an unknown recipe, a pipe that does not compile, a transform it
// names that does not exist, a store-reading ingest, a bad ai mode or an
// unusable live engine. The pipe depends on the feed it resolves over, so the
// check runs once per distinct feed of the planned fetches (feeds, as forFeed
// sets them), and refuses exactly what the run would (D176), the
// update's refusal besides; with none planned, over a feed with no recipe,
// pipe or ingest of its own. It resolves over an empty recording: the one
// part of a recording a candidate's resolution reads is a deleted feed's
// ingest (keepsRecordedIngest), which no check refuses, since a recording of a
// store-reading ingest is the recording's fault, refused per recording, and
// the ingest decides nothing else checked here. A recorded replay (not Set)
// has only the ai mode to check.
func checkCandidate(cand replayCandidate, feeds []replayFeed, recipes map[string]Recipe, transforms map[string]*aitx.Transform, ai string) error {
	if !cand.Set {
		_, err := prepareReplay(&trace.Recording{}, 0, replayCandidate{}, recipes, transforms, ai)
		return err
	}
	if len(feeds) == 0 {
		feeds = []replayFeed{{}}
	}
	seen := map[string]bool{}
	for _, f := range feeds {
		key := fmt.Sprintf("%q %q %q %t", f.Recipe, f.Pipe, f.Ingest, f.Gone)
		if seen[key] {
			continue
		}
		seen[key] = true
		c := cand.over(f)
		if err := c.updateRefusal(recipes); err != nil {
			return err
		}
		if _, err := prepareReplay(&trace.Recording{}, 0, c, recipes, transforms, ai); err != nil {
			return err
		}
	}
	return nil
}

// replayFetch replays the recording rec (fetch fetchID) through cand: every
// recorded item, or those of guids, picked by GUID from what the replayed
// ingest yields, whatever the dedup pool and the seen window say today. The
// results follow the ingest's order; a GUID asked for that the recording does
// not hold, or that the replayed ingest did not yield, closes the list with
// an Err. A candidate whose ingest is not the recorded one ends every item
// "not recorded: ingest ‹ingest›" with nothing run (replay I1); the recorded
// ingest's input missing fails the whole replay (errors.Is
// mod.ErrNotRecorded). recipes and transforms are the store's,
// read by the caller; ai is "recorded" (or empty) or "live", which needs the
// process's AI engine. A #digest ingest reads the store and is
// never recorded, and a pipe naming an unknown transform is refused, as a
// fetch and a preview refuse it.
//
// The recorded answers are served per key in the order recorded (an
// exchange per URL, an outcome per media URL, a stdout per shell input, an
// AI answer per input). So when only some GUIDs are replayed, an item can be
// handed the exchange or outcome another item had for a URL or an input they
// share: the items that took theirs first in the fetch are not replayed to
// take them. A replay of every item keeps the order exact.
func replayFetch(ctx context.Context, rec *trace.Recording, fetchID int64, cand replayCandidate, recipes map[string]Recipe,
	transforms map[string]*aitx.Transform, ai string, guids []uint32,
) ([]replayResult, error) {
	prep, err := prepareReplay(rec, fetchID, cand, recipes, transforms, ai)
	if err != nil {
		return nil, err
	}
	eff, pipe, live := prep.eff, prep.pipe, prep.live

	recorded := make(map[uint32]*trace.ItemRec, len(rec.Items))
	for k := range rec.Items {
		recorded[rec.Items[k].GUID] = &rec.Items[k]
	}
	want := guids
	if len(want) == 0 {
		want = make([]uint32, len(rec.Items))
		for k, it := range rec.Items {
			want[k] = it.GUID
		}
	}
	if eff.Ingest != rec.Ingest {
		// The recording holds the output of the ingest its fetch ran, and
		// nothing of another (replay I1): the candidate's items are unknown.
		return unreplayed(recorded, fetchID, want, map[uint32]bool{}, mod.NotRecorded("ingest "+eff.Ingest).Error()), nil
	}

	label := fmt.Sprintf("replay of fetch %d", fetchID)
	tape := newReplayTape(rec, eff.Ingest)
	client := *mod.SafeClient() // its settings; never its transport
	rt := trace.ReplayingTransportWith(rec, tape.Missing, tape.reference)
	if partial := partialPages(rec); len(partial) > 0 {
		rt = &partialPageTransport{base: rt, partial: partial, past: tape.pastPage, asked: map[string]bool{}}
	}
	if prep.otherwise {
		rt = settingsTransport{base: rt, mark: tape.otherSettings}
	}
	client.Transport = rt
	ctx = mod.WithTape(ctx, tape)
	ctx = mod.WithHTTPClient(ctx, &client)
	ctx = mod.WithLogFeed(ctx, label)
	ctx = mod.WithLogLevel(ctx, slog.LevelDebug)
	if prep.run != nil {
		ctx = mod.WithRewriter(ctx, tapeRewriter{rec: rec, run: prep.run, live: live, missing: tape.Missing, answer: tape.aiAnswer,
			asked: tape.liveAnswer, label: label})
	}

	tape.begin()
	buf, release := ingest.ProbeBuf(globals.MaxFeedSize * (1 << 10))
	result, err := ingest.Fetch(ctx, eff.Ingest, &client, buf, ingest.Request{URL: rec.URL, MaxSize: len(buf) - 1})
	release()
	acct := tape.end()
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case acct.missing != "":
		return nil, fmt.Errorf("replay of fetch %d: %w", fetchID, mod.NotRecorded(acct.missing))
	case err != nil:
		return nil, fmt.Errorf("replay of fetch %d: ingest %q: %w", fetchID, eff.Ingest, err)
	case result.NotModified:
		return nil, fmt.Errorf("replay of fetch %d: the replayed ingest answered not modified", fetchID)
	}

	asked := make(map[uint32]bool, len(want))
	for _, g := range want {
		asked[g] = true
	}
	compare := !cand.Set && rec.Version == version
	var out []replayResult
	done := map[uint32]bool{}
	for _, i := range result.Items {
		ri := recorded[i.GUID]
		if ri == nil || !asked[i.GUID] || done[i.GUID] {
			continue // the first occurrence only, as the fetch's boundary
		}
		done[i.GUID] = true
		r, err := replayItem(ctx, tape, rec, ri, i, pipe, result.Lang, compare, !cand.NoCoverage)
		if err != nil {
			return nil, err
		}
		r.FetchID = fetchID
		out = append(out, r)
	}
	return append(out, unreplayed(recorded, fetchID, want, done, "the replayed ingest did not yield this item")...), nil
}

// unreplayed is the results of want's GUIDs that done does not hold, each
// once and in want's order: why for an item the recording holds, with its
// recorded title and article, and "the recording holds no such item" for any
// other.
func unreplayed(recorded map[uint32]*trace.ItemRec, fetchID int64, want []uint32, done map[uint32]bool, why string) []replayResult {
	var out []replayResult
	for _, g := range want {
		if done[g] {
			continue
		}
		done[g] = true
		r := replayResult{FetchID: fetchID, GUID: g, Err: "the recording holds no such item"}
		if ri := recorded[g]; ri != nil {
			r.Article, r.Title, r.Err = ri.Article, ri.Title, why
		}
		out = append(out, r)
	}
	return out
}

// replayItem runs one item through pipe under the tape, as the fetch ran it
// (processItemBy), and builds its result, with a coverage only when score is
// set. An error is the replay's cut (ctx done); everything else is in the
// result.
func replayItem(ctx context.Context, tape *replayTape, rec *trace.Recording, ri *trace.ItemRec, i *mod.RawItem,
	pipe *mod.Pipeline, lang string, compare, score bool,
) (replayResult, error) {
	link := i.Link // the page a recording keys by: the link as the entry gave it
	tape.beginItem(i.GUID, link)
	// A replay keeps no hold budget: it holds an item exactly when its
	// recording did (D186), so the recorded pipe reproduces a held
	// item and a candidate whose page now reads says "was held, now kept".
	ctx = mod.WithHolder(ctx, replayHolder(ri.Dropped == heldOutcome))
	droppedBy, err := processItemBy(ctx, pipe, i, lang)
	acct := tape.end()
	if cerr := ctx.Err(); cerr != nil {
		return replayResult{}, cerr
	}
	r := replayResult{GUID: i.GUID, Article: ri.Article, Unrecorded: acct.unrecorded, Reference: acct.referenced}
	if acct.missing != "" {
		// Ruling: a missing input ends the item, whatever a fail-open step
		// made of the refusal.
		r.Title, r.Err = ri.Title, mod.NotRecorded(acct.missing).Error()
		return r, nil
	}
	r.Title, r.Notes = i.Title, i.Notes
	r.Dropped, r.Hash = itemOutcome(i, droppedBy, err)
	if err != nil {
		r.Err = errText(err)
	} else {
		r.Content, r.Stripped = i.Content, i.Stripped
		// A page a step cut, in the recording (whose exchange then holds
		// only what it read) or in this replay, is no page to score against,
		// nor is a held item's (D186), which is no article.
		if score && !i.Drop && !i.Held && !pageCutByStep(i.Notes) && !pageCutByStep(ri.Notes) {
			r.Coverage = replayCoverage(rec, i.GUID, link, i.Content)
		}
	}
	// A page fetched after the recording, read past the part the recording
	// holds or under other request settings, and an AI answer from the live
	// engine, are no recorded input: nothing to compare (replay M1, M4).
	if compare && !acct.referenced && !acct.partial && !acct.otherwise && !acct.live {
		same := r.Hash == ri.Hash && r.Dropped == ri.Dropped
		r.Same = &same
	}
	return r, nil
}

// replayHolder is a replay's mod.Holder: it holds when the recording held
// the item (D186).
type replayHolder bool

func (h replayHolder) Hold(*mod.RawItem) bool { return bool(h) }

// replayCoverage is content's coverage against the item's recorded page: the
// 2xx exchange the fetch read for link (pageFor), else the item's reference
// page; nil without one, and when the score panicked (scoreCoverage; spec
// §9.4).
func replayCoverage(rec *trace.Recording, guid uint32, link, content string) *doctor.Coverage {
	page, ctype, ok := pageFor(rec.Inputs, link)
	for k := 0; !ok && k < len(rec.Inputs); k++ {
		if in := rec.Inputs[k]; in.Kind == "reference" && in.GUID == guid {
			page, ctype, ok = referencePage(in)
		}
	}
	if !ok {
		return nil
	}
	cov, ok := scoreCoverage(page, ctype, link, content)
	if !ok {
		return nil
	}
	return &cov
}

// replayTape is the mod.Tape of one replay. It answers #selfhost, shell steps,
// #ai and the ingest command from the recording, each key's records in the
// order recorded (the last one again once they run out; replayFetch says
// what that order costs a partial replay), and a GET of the current item's
// link from its reference page. It keeps, per item (beginItem, end), the
// first input the recording lacked, the media URLs it has no outcome for,
// whether a reference page answered, the pages read under other request
// settings and whether the live engine answered an #ai step. Safe for
// concurrent use: steps and the transport call it from their own goroutines.
// Items run one at a time, so one current item is enough.
type replayTape struct {
	command  string // the ingest the replay runs
	ingest   *trace.Input
	refs     map[uint32]trace.Input // per GUID: the reference page, as an exchange
	mu       sync.Mutex
	selfhost map[string]*tapeQueue
	shell    map[string]*tapeQueue
	ai       map[string]*tapeQueue

	acct    tapeAccount
	inItem  bool // an item is being replayed (beginItem), not the ingest
	curGUID uint32
	curKey  string // "GET ‹redacted link›" of the current item; "" for none
}

// tapeAccount is what one item's (or the ingest's) replay asked of the tape
// that the recording could not answer as recorded.
type tapeAccount struct {
	missing    string   // the first input the recording lacked
	unrecorded []string // media URLs with no outcome, kept remote; pages read past their recorded part or under other request settings
	referenced bool     // a reference page answered the item's link
	partial    bool     // a page was read past the part the recording holds (pastPage)
	otherwise  bool     // a page was answered to a request with other settings (otherSettings)
	live       bool     // the live engine answered an #ai step (liveAnswer)
}

var _ mod.Tape = (*replayTape)(nil)

// tapeQueue hands out one key's records in order, repeating the last.
type tapeQueue struct {
	ins  []trace.Input
	next int
}

func (q *tapeQueue) take() trace.Input {
	in := q.ins[min(q.next, len(q.ins)-1)]
	q.next++
	return in
}

func newReplayTape(rec *trace.Recording, command string) *replayTape {
	t := &replayTape{command: command, refs: map[uint32]trace.Input{},
		selfhost: map[string]*tapeQueue{}, shell: map[string]*tapeQueue{}, ai: map[string]*tapeQueue{}}
	add := func(m map[string]*tapeQueue, in trace.Input) {
		if m[in.Key] == nil {
			m[in.Key] = &tapeQueue{}
		}
		m[in.Key].ins = append(m[in.Key].ins, in)
	}
	for k, in := range rec.Inputs {
		switch in.Kind {
		case "selfhost":
			add(t.selfhost, in)
		case "shell":
			add(t.shell, in)
		case "ai":
			add(t.ai, in)
		case "ingest":
			if t.ingest == nil {
				t.ingest = &rec.Inputs[k]
			}
		case "reference":
			// Only a whole HTML page answers: a media, failed or cut
			// reference leaves the link missing.
			if _, seen := t.refs[in.GUID]; seen {
				continue
			}
			if page, ctype, ok := referencePage(in); ok {
				status := trace.MetaNumber(in.Meta["status"])
				t.refs[in.GUID] = trace.Input{Kind: "http", Key: in.Key, Meta: map[string]any{"status": status, "type": ctype}, Body: page}
			}
		}
	}
	return t
}

func (t *replayTape) Selfhost(url string) (marker, miss string, recorded bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	q := t.selfhost[url]
	if q == nil {
		return "", "", false
	}
	in := q.take()
	marker, _ = in.Meta["marker"].(string)
	miss, _ = in.Meta["miss"].(string)
	return marker, miss, true
}

func (t *replayTape) Shell(token string, input [32]byte) ([]byte, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	q := t.shell[shellTraceKey(token, input)]
	if q == nil {
		return nil, false
	}
	return q.take().Body, true
}

// IngestStdout answers only the command the recording ran (Ruling 3): a
// candidate's other command is missing.
func (t *replayTape) IngestStdout() ([]byte, bool) {
	if t.ingest == nil || t.ingest.Key != t.command {
		t.Missing("ingest " + t.command)
		return nil, false
	}
	return t.ingest.Body, true
}

func (t *replayTape) Missing(what string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.acct.missing == "" {
		t.acct.missing = what
	}
}

func (t *replayTape) Unrecorded(what string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.acct.unrecorded = append(t.acct.unrecorded, what)
}

// pastPage notes that the current item read a page past the part the
// recording holds (partialPageTransport): what a larger maxbody would read is
// unrecorded, once per page.
func (t *replayTape) pastPage(what string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.acct.partial = true
	if !slices.Contains(t.acct.unrecorded, what) {
		t.acct.unrecorded = append(t.acct.unrecorded, what)
	}
}

// otherSettings notes that the current item's #readability read url's
// recorded answer under other request settings than the recording's
// (settingsTransport, readabilityAsksOtherwise): unrecorded, once per page.
// The ingest's requests are not an item's page reads.
func (t *replayTape) otherSettings(url string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.inItem {
		return
	}
	t.acct.otherwise = true
	if what := "the page under other request settings: " + url; !slices.Contains(t.acct.unrecorded, what) {
		t.acct.unrecorded = append(t.acct.unrecorded, what)
	}
}

// liveAnswer notes that the live engine answered one of the current item's
// #ai steps (tapeRewriter): what it says is no recorded answer.
func (t *replayTape) liveAnswer() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.acct.live = true
}

// settingsTransport reports each request base answers from the recording to
// mark (replayTape.otherSettings), for a replay whose #readability asks with
// other request settings than the recording's (readabilityAsksOtherwise):
// the recorded answer, a page, a status or an error, was given to the old
// request. Under a replay only #readability fetches during an item: #selfhost
// and every command read the tape. A request the recording does not hold is
// missing, which ends the item, and is not marked.
type settingsTransport struct {
	base http.RoundTripper
	mark func(url string)
}

func (t settingsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if !errors.Is(err, mod.ErrNotRecorded) {
		t.mark(req.URL.Redacted())
	}
	return resp, err
}

// partialPages is the recording's pages that a step read only in part, by
// exchange key: the page of each item with a truncated note, whose exchange
// holds the maxbody+1 bytes #readability read (pageCutByStep), with that
// length.
func partialPages(rec *trace.Recording) map[string]int {
	out := map[string]int{}
	for _, it := range rec.Items {
		if !pageCutByStep(it.Notes) {
			continue
		}
		if in, ok := pageExchange(rec.Inputs, it.Link); ok {
			out[in.Key] = len(in.Body)
		}
	}
	return out
}

// partialPageTransport serves the exchanges of partialPages through a body
// that, read past the recorded bytes, reports "the page past ‹N› bytes:
// ‹url›" to past, then ends as the recording does (D176). The step
// that recorded it stops at its own limit and never reads past, so the
// recorded pipe replays as it ran; a step with a larger maxbody would have
// read on, which no replay can show: that is a live preview's. Only a key's
// first answer is that exchange: pageExchange takes a key's first recorded
// exchange, which the replaying transport hands out first, and a later one
// (the page fetched again, whole) is served as it is.
type partialPageTransport struct {
	base    http.RoundTripper
	partial map[string]int
	past    func(string)
	mu      sync.Mutex
	asked   map[string]bool // the partial keys already answered once
}

func (t *partialPageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := req.Method + " " + req.URL.Redacted()
	t.mu.Lock()
	n, partial := t.partial[key]
	first := partial && !t.asked[key]
	if partial {
		t.asked[key] = true
	}
	t.mu.Unlock()
	resp, err := t.base.RoundTrip(req)
	if err != nil || !first {
		return resp, err
	}
	what := fmt.Sprintf("the page past %d bytes: %s", n, req.URL.Redacted())
	resp.Body = &pastBody{ReadCloser: resp.Body, past: func() { t.past(what) }}
	return resp, nil
}

// pastBody calls past once when a read asks for bytes after the last one.
type pastBody struct {
	io.ReadCloser
	past func()
	once sync.Once
}

func (b *pastBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n == 0 && len(p) > 0 && errors.Is(err, io.EOF) {
		b.once.Do(b.past)
	}
	return n, err
}

// aiAnswer is the next recorded #ai answer for key (aiTraceKey).
func (t *replayTape) aiAnswer(key string) (trace.Input, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	q := t.ai[key]
	if q == nil {
		return trace.Input{}, false
	}
	return q.take(), true
}

// reference answers a GET of the current item's link that the recording's
// exchanges do not hold (trace.ReplayingTransportWith's fallback) from the
// item's reference page, matched by the item's GUID and its link as the entry
// gave it: the reference's own key may be a redirect's last hop. Nothing
// else is answered.
func (t *replayTape) reference(req *http.Request) (trace.Input, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.curKey == "" || req.Method+" "+req.URL.Redacted() != t.curKey {
		return trace.Input{}, false
	}
	in, ok := t.refs[t.curGUID]
	if ok {
		t.acct.referenced = true
	}
	return in, ok
}

// begin starts the ingest's account: no current item.
func (t *replayTape) begin() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.acct, t.inItem, t.curKey = tapeAccount{}, false, ""
}

// beginItem starts the account of the item guid, whose link a reference page
// may answer.
func (t *replayTape) beginItem(guid uint32, link string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.acct, t.inItem, t.curGUID, t.curKey = tapeAccount{}, true, guid, ""
	if u := redactedURL(link); u != "" {
		t.curKey = http.MethodGet + " " + u
	}
}

// end closes the account begin or beginItem opened.
func (t *replayTape) end() tapeAccount {
	t.mu.Lock()
	defer t.mu.Unlock()
	acct := t.acct
	t.acct, t.inItem, t.curKey = tapeAccount{}, false, ""
	return acct
}

// tapeRewriter is a replay's mod.Rewriter (D176): the recorded answer
// for the transform's name, spec digest and the item's input (aiTraceKey, the
// recorder's key), the next of that key's answers in the order recorded
// (answer), applied through feedRewriter's settle, so a kept or failed call
// leaves the same notes it left in the fetch. With no recorded answer, live
// calls the engine (the API, the one request a replay may make) and tells
// asked, so the item claims no Same (replay M4), else the item's replay ends
// at missing("ai ‹name›"). label is what its logs name.
type tapeRewriter struct {
	rec     *trace.Recording
	run     *aiRun
	live    bool
	missing func(string)
	answer  func(key string) (trace.Input, bool)
	asked   func()
	label   string
}

func (r tapeRewriter) Rewrite(ctx context.Context, name string, i *mod.RawItem) (mod.Card, bool) {
	fr := feedRewriter{run: r.run, feed: r.label}
	t := r.run.transforms[name]
	if res, ok := r.recorded(aiTraceKey(name, t, i.Title, i.Content)); ok {
		return fr.settle(ctx, name, t, i, res)
	}
	if r.live {
		r.asked()
		return fr.Rewrite(ctx, name, i)
	}
	r.missing("ai " + name)
	return mod.Card{}, false
}

// recorded is the next recorded answer for key, as the engine gave it.
func (r tapeRewriter) recorded(key string) (aitx.Result, bool) {
	in, ok := r.answer(key)
	if !ok {
		return aitx.Result{}, false
	}
	name, _ := in.Meta["outcome"].(string)
	o, ok := outcomeOf(name)
	if !ok {
		return aitx.Result{}, false
	}
	res := aitx.Result{Outcome: o}
	res.Reason, _ = in.Meta["reason"].(string)
	if o == aitx.Rewritten {
		var a aiTraceAnswer
		if err := jsonx.Unmarshal(in.Body, &a); err != nil {
			return aitx.Result{}, false
		}
		res.Title, res.Content = a.Title, a.Content
	}
	return res, true
}

// What replayStored answers instead of a diff.
const (
	replayGone       = "the article is gone"
	replayNotStored  = "the fetch stored no article for this item"
	replayUnreadable = "the stored article does not decode"
)

// replayDrops is replayStored's answer for an item the replay drops: its
// content is what the step saw, not an article, so no diff.
func replayDrops(by string) string { return "the replay drops this item (by " + by + ")" }

// replayTextBudget bounds each side's text in replayStored's diff.
const replayTextBudget = 1 << 20

// replayStored diffs the stored article of r with its replayed content: a
// unified line diff of their htmlText ("" when the texts are the same; a
// text cut at replayTextBudget is compared up to the cut, textDiff),
// replayGone when the article expired or its feed was deleted,
// replayNotStored when the fetch stored none (it was dropped or failed),
// replayDrops when the replay drops it, and replayUnreadable when its body
// member does not decode: one damaged article is its own answer, never the
// call's (D176). It reads drr.db in the caller's session and writes
// nothing; an error is the store's.
func replayStored(ctx context.Context, db *DB, r *replayResult) (string, error) {
	if r.Article == nil {
		return replayNotStored, nil
	}
	m, at, err := db.Tx().Body(ctx, *r.Article)
	if err != nil {
		return "", err
	}
	if at != engine.Found {
		return replayGone, nil
	}
	if r.Err != "" {
		return "no replayed article: " + r.Err, nil
	}
	if r.Dropped != "" {
		return replayDrops(r.Dropped), nil
	}
	ad, err := memberData(m)
	if err != nil {
		slog.Warn("replay: a stored article's body does not decode; it has no diff", "article", *r.Article, "err", err)
		return replayUnreadable, nil
	}
	stored, storedCut := htmlText(ad.Content, replayTextBudget)
	replayed, replayedCut := htmlText(r.Content, replayTextBudget)
	return textDiff("stored article "+strconv.FormatInt(*r.Article, 10), "replayed", stored, replayed, storedCut, replayedCut), nil
}
