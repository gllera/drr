package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"drr/aitx"
	"drr/mod"
)

// The AI transforms in the main package (D140, the AI-transforms design §5, §6): the
// settings, the process's one engine, and what binds it to a fetch or a
// preview. The engine (aitx) calls the API; the #ai step (mod) runs it
// through the mod.Rewriter a fetch stamps on its feed's context.

// aiFlags configures the process's AI engine. Its names are scoped flags
// (scopedFlagNamesList), so drr.yaml's top-level keys configure every command
// that embeds it: serve, fetch, mcp and preview, which run pipes, and config,
// which prints them. Read directly, like categorizeFlags, so it needs no
// AfterApply. Configuration only: none of it is in the store or settable over
// /api/* or /mcp (the AI-transforms design §6).
type aiFlags struct {
	AiKeyFile     string        `name:"ai-key-file" env:"DRR_AI_KEY_FILE" type:"path" help:"File holding the Claude API key the #ai pipe step uses (not readable or writable by others; surrounding whitespace is trimmed). Unset, a fetch skips every feed whose pipe has #ai, and a preview runs #ai as a no-op. The key is read from this file only, never from ANTHROPIC_* variables or an ant profile."`
	AiModel       string        `name:"ai-model" default:"claude-haiku-5-5" env:"DRR_AI_MODEL" help:"Claude model the #ai pipe step calls."`
	AiEffort      string        `name:"ai-effort" default:"low" enum:"low,medium,high" env:"DRR_AI_EFFORT" help:"The model's effort for an #ai rewrite (low, medium or high)."`
	AiThinking    string        `name:"ai-thinking" default:"off" enum:"off,adaptive" env:"DRR_AI_THINKING" help:"The model's thinking for an #ai rewrite: off, or adaptive."`
	AiTimeout     time.Duration `name:"ai-timeout" default:"1m" env:"DRR_AI_TIMEOUT" help:"Timeout for one #ai call to the Claude API, the SDK's retries included (Go duration)."`
	AiDailyTokens int64         `name:"ai-daily-tokens" default:"4000000" env:"DRR_AI_DAILY_TOKENS" help:"Most tokens (input and output) the #ai calls of this process spend in a UTC day; past it articles are stored unchanged until the next day. 0 means no cap."`
	AiMaxInput    int           `name:"ai-max-input" default:"40000" env:"DRR_AI_MAX_INPUT" help:"Largest article, in bytes of the compact text sent to the model, an #ai step rewrites; a larger one is stored unchanged."`
	AiBaseURL     string        `name:"ai-base-url" hidden:"" env:"DRR_AI_BASE_URL"`
}

// summaryFlags configures the process's summary engine (D156): a second
// engine beside the #ai one, built from the same ai-key-file but with its own
// model, effort, thinking, timeout, daily cap and limits, so summaries cannot
// starve the #ai cards. Scoped like aiFlags; configuration only.
type summaryFlags struct {
	SummaryModel       string        `name:"summary-model" default:"claude-haiku-5-5" env:"DRR_SUMMARY_MODEL" help:"Claude model that writes article summaries (the key is ai-key-file's)."`
	SummaryEffort      string        `name:"summary-effort" default:"low" enum:"low,medium,high" env:"DRR_SUMMARY_EFFORT" help:"The model's effort for a summary (low, medium or high)."`
	SummaryThinking    string        `name:"summary-thinking" default:"off" enum:"off,adaptive" env:"DRR_SUMMARY_THINKING" help:"The model's thinking for a summary: off, or adaptive. claude-opus-5-5, claude-sonnet-5-5, claude-fable-5, claude-fable-5-1, claude-mythos-5 and claude-mythos-5-1 reject off."`
	SummaryTimeout     time.Duration `name:"summary-timeout" default:"1m" env:"DRR_SUMMARY_TIMEOUT" help:"Timeout for one summary call to the Claude API, the SDK's retries included (Go duration)."`
	SummaryDailyTokens int64         `name:"summary-daily-tokens" default:"3000000" env:"DRR_SUMMARY_DAILY_TOKENS" help:"Most tokens (input and output) the summaries spend in a UTC day, live calls, previews and batches of every process together; past it articles are stored without a summary until the next day. 0 means no cap."`
	SummaryMaxInput    int           `name:"summary-max-input" default:"40000" env:"DRR_SUMMARY_MAX_INPUT" help:"Largest article, in bytes of text sent to the model, that is summarized; a larger one is stored without a summary."`
	SummaryCalls       int           `name:"summary-calls" default:"4" env:"DRR_SUMMARY_CALLS" help:"Summary calls in flight at once for one feed (at least 1)."`
	SummaryMaxCalls    int           `name:"summary-max-calls" default:"8" env:"DRR_SUMMARY_MAX_CALLS" help:"Summary calls in flight at once across the process, every feed's and preview's together (at least 1)."`
	SummaryMinChars    int           `name:"summary-min-chars" default:"800" env:"DRR_SUMMARY_MIN_CHARS" help:"Articles with fewer characters of plain text than this are not summarized (0: every article is)."`
	SummaryBaseURL     string        `name:"summary-base-url" hidden:"" env:"DRR_SUMMARY_BASE_URL"`
	SummaryBatch       bool          `name:"summary-batch" env:"DRR_SUMMARY_BATCH" help:"Summarize through the Message Batches API at half the price: a fetch stores a ticked feed's new articles without a summary and queues them, and drr serve sends the queue as batches and adds each summary when its batch ends (usually within an hour, at most a day). Previews stay live."`
	SummaryBatchEvery  time.Duration `name:"summary-batch-every" default:"1h" env:"DRR_SUMMARY_BATCH_EVERY" help:"How often drr serve sends the queued summaries as a batch (Go duration, at least 1m)."`
}

// digestFlags configures the process's digest engine (D159): a third
// engine beside the #ai and summary ones, from the same ai-key-file with its
// own model, effort, thinking, timeout (previews only), daily cap and input
// limit. Scoped like summaryFlags; configuration only.
type digestFlags struct {
	DigestModel       string        `name:"digest-model" default:"claude-opus-5-5" env:"DRR_DIGEST_MODEL" help:"Claude model that writes the daily digest (the key is ai-key-file's)."`
	DigestEffort      string        `name:"digest-effort" default:"medium" enum:"low,medium,high" env:"DRR_DIGEST_EFFORT" help:"The model's effort for a digest (low, medium or high)."`
	DigestThinking    string        `name:"digest-thinking" default:"adaptive" enum:"off,adaptive" env:"DRR_DIGEST_THINKING" help:"The model's thinking for a digest: off, or adaptive. claude-opus-5-5, claude-sonnet-5-5, claude-fable-5, claude-fable-5-1, claude-mythos-5 and claude-mythos-5-1 reject off."`
	DigestTimeout     time.Duration `name:"digest-timeout" default:"5m" env:"DRR_DIGEST_TIMEOUT" help:"Timeout for one live digest call to the Claude API, the SDK's retries included (Go duration); a preview's only, since the served digest is a batch."`
	DigestDailyTokens int64         `name:"digest-daily-tokens" default:"1000000" env:"DRR_DIGEST_DAILY_TOKENS" help:"Most tokens (input and output) the digests spend in a UTC day, previews and batches of every process together; past it a digest waits until the next day. 0 means no cap."`
	DigestMaxInput    int           `name:"digest-max-input" default:"1000000" env:"DRR_DIGEST_MAX_INPUT" help:"Largest digest window, in bytes of text sent to the model; a larger one is an error."`
	DigestBaseURL     string        `name:"digest-base-url" hidden:"" env:"DRR_DIGEST_BASE_URL"`
}

// procDigest is the process's digest engine, nil when it has no ai-key-file
// (installDigest); procDigestCfg is the flags it was built from;
// procDigestServe is true only in the process that runs drr serve, the one
// that sends and receives digest batches.
var (
	procDigest      *aitx.Engine
	procDigestCfg   digestFlags
	procDigestServe bool
)

// procSummary is the process's summary engine, nil when it has no ai-key-file
// (installSummary); procSummaryCfg is the flags it was built from, whose calls
// and min-chars the fetch reads; procSummaryTrip is the process's summary
// breaker (summaryTrip, D156), which outlives the cycles that share it;
// procSummaryCalls is the process's summary calls in flight, summary-max-calls
// slots that every feed's and preview's calls share (D157, the
// process's call slots), nil without an engine; procSummaryCache is the
// summaries the fetches made, by article, content and transform, which a
// refetch of a discarded record reuses (summaryCache, D157).
var (
	procSummary      *aitx.Engine
	procSummaryCfg   summaryFlags
	procSummaryTrip  = newSummaryTrip()
	procSummaryCalls chan struct{}
	procSummaryCache = newSummaryCache()
)

// procAI is the process's AI engine, nil when it has no ai-key-file. Every
// command that runs a pipe sets it first, before anything runs (installAI);
// the fetch cycles, the previews and the MCP tools then read it.
var procAI *aitx.Engine

// Why a process runs no #ai step (D140): it has no ai-key-file, or a
// configuration error stopped its engine for the life of the process.
// Either way a fetch skips the #ai feeds and a preview keeps the posts.
const (
	aiOffNoKey   = "no ai-key-file"
	aiOffStopped = "AI engine stopped by a configuration error"
)

// usable is e when it can call the API; otherwise nil and why not: no key (a
// nil e), or a configuration error stopped it.
func usable(e *aitx.Engine) (*aitx.Engine, string) {
	switch {
	case e == nil:
		return nil, aiOffNoKey
	case e.Stopped():
		return nil, aiOffStopped
	}
	return e, ""
}

// usableAI is the process's engine when it can run #ai steps (usable).
func usableAI() (*aitx.Engine, string) { return usable(procAI) }

// usableSummary is the process's summary engine when it can summarize
// (usable).
func usableSummary() (*aitx.Engine, string) { return usable(procSummary) }

// usableDigest is the process's digest engine when it can write a digest
// (usable).
func usableDigest() (*aitx.Engine, string) { return usable(procDigest) }

// saidOnce is a warn-once state: changed reports that key differs from the
// last key it was given, and remembers key. A process says a WARN once per
// key, and again when the key changes.
type saidOnce struct {
	mu  sync.Mutex
	key string
}

func (s *saidOnce) changed(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.key != key
	s.key = key
	return c
}

// aiSkipWarned is the reason and feed set the skip WARN last named: the
// process says each pair once (the AI-transforms design §5.5, "once per run"), and again when the
// set or the reason changes.
var aiSkipWarned saidOnce

// warnAISkip logs the feeds a cycle skipped and why, unless that same pair was
// the last one logged.
func warnAISkip(why string, ids []int) {
	if aiSkipWarned.changed(why + " " + fmt.Sprint(ids)) {
		slog.Warn("skipping feeds that use #ai: "+why, "feeds", ids)
	}
}

// installAI builds the process's engine from f: none without a key file, and
// a key file that is set but unusable, or a bad setting, fails the command at
// startup (the AI-transforms design §6), before the store opens.
func installAI(f aiFlags) error {
	procAI = nil
	if f.AiKeyFile == "" {
		return nil
	}
	e, err := aitx.New(aitx.Config{
		KeyFile: f.AiKeyFile, Model: f.AiModel, Effort: f.AiEffort, Thinking: f.AiThinking,
		Timeout: f.AiTimeout, DailyTokens: f.AiDailyTokens, MaxInput: f.AiMaxInput, BaseURL: f.AiBaseURL,
	})
	if err != nil {
		return err
	}
	procAI = e
	// An engine stopped from the start (a disabled-thinking mismatch) has
	// already said so at ERROR; an INFO line would read as if it runs
	// (D157).
	if !e.Stopped() {
		slog.Info("AI transforms with " + e.Model())
	}
	return nil
}

// installSummary builds the process's summary engine from the same key file
// as ai and the settings of s; none without a key file. A bad setting fails
// the command at startup, as installAI's do (D156).
func installSummary(ai aiFlags, s summaryFlags) error {
	procSummary, procSummaryCfg, procSummaryTrip, procSummaryCalls = nil, summaryFlags{}, newSummaryTrip(), nil
	procSummaryCache = newSummaryCache()
	if s.SummaryBatchEvery < time.Minute {
		return fmt.Errorf("ai: --summary-batch-every %s: want 1m or more", s.SummaryBatchEvery)
	}
	if s.SummaryMinChars < 0 {
		return fmt.Errorf("ai: --summary-min-chars %d: want 0 or more", s.SummaryMinChars)
	}
	if ai.AiKeyFile == "" {
		// Batch mode queues without a key: the serve batcher sends nothing
		// until one exists (D158).
		if s.SummaryBatch {
			procSummaryCfg = s
		}
		return nil
	}
	if s.SummaryCalls < 1 {
		return fmt.Errorf("ai: --summary-calls %d: want 1 or more", s.SummaryCalls)
	}
	if s.SummaryMaxCalls < 1 {
		return fmt.Errorf("ai: --summary-max-calls %d: want 1 or more", s.SummaryMaxCalls)
	}
	e, err := aitx.New(aitx.Config{
		KeyFile: ai.AiKeyFile, Model: s.SummaryModel, Effort: s.SummaryEffort, Thinking: s.SummaryThinking,
		Timeout: s.SummaryTimeout, DailyTokens: s.SummaryDailyTokens, MaxInput: s.SummaryMaxInput,
		BaseURL: s.SummaryBaseURL, Flag: "summary",
	})
	if err != nil {
		return err
	}
	procSummary, procSummaryCfg, procSummaryCalls = e, s, make(chan struct{}, s.SummaryMaxCalls)
	if !e.Stopped() { // as installAI: the ERROR already said it (D157)
		slog.Info("article summaries with "+e.Model(), "calls", s.SummaryCalls, "max_calls", s.SummaryMaxCalls,
			"min_chars", s.SummaryMinChars)
	}
	return nil
}

// installDigest builds the process's digest engine from the same key file as
// ai and the settings of d; none without a key file. A bad setting fails the
// command at startup, as installSummary's do (D159).
func installDigest(ai aiFlags, d digestFlags) error {
	procDigest, procDigestCfg = nil, digestFlags{}
	if ai.AiKeyFile == "" {
		return nil
	}
	e, err := aitx.New(aitx.Config{
		KeyFile: ai.AiKeyFile, Model: d.DigestModel, Effort: d.DigestEffort, Thinking: d.DigestThinking,
		Timeout: d.DigestTimeout, DailyTokens: d.DigestDailyTokens, MaxInput: d.DigestMaxInput,
		BaseURL: d.DigestBaseURL, Flag: "digest",
	})
	if err != nil {
		return err
	}
	procDigest, procDigestCfg = e, d
	if !e.Stopped() { // as installAI: the ERROR already said it (D157)
		slog.Info("daily digest with " + e.Model())
	}
	return nil
}

// installAIEngines builds the process's three engines, the transform engine
// first, then the summary and the digest ones: the start of every command
// that may fetch or preview.
func installAIEngines(ai aiFlags, s summaryFlags, d digestFlags) error {
	if err := installAI(ai); err != nil {
		return err
	}
	if err := installSummary(ai, s); err != nil {
		return err
	}
	return installDigest(ai, d)
}

// logAIUsage logs the process's AI usage since it started, one line per
// transform: what a CLI process (fetch, preview, stdio mcp) reports as it
// ends (the AI-transforms design §6). Nothing without an engine or before any rewrite.
func logAIUsage() {
	logEngineUsage("ai usage", procAI)
	logEngineUsage("summary usage", procSummary)
	logEngineUsage("digest usage", procDigest)
}

func logEngineUsage(msg string, e *aitx.Engine) {
	if e == nil {
		return
	}
	st := e.Status()
	for _, name := range slices.Sorted(maps.Keys(st.Since)) {
		s := st.Since[name]
		slog.Info(msg, "transform", name, "model", st.Model, "calls", s.Calls,
			"input_tokens", s.InputTokens, "output_tokens", s.OutputTokens,
			"cache_read_tokens", s.CacheReadTokens, "cache_write_tokens", s.CacheWriteTokens,
			"rewritten", s.Rewritten, "kept", s.Kept, "failed", s.Failed)
	}
}

// loadTransforms reads and parses the stored transforms, inside the caller's
// session. A stored spec that no longer parses (a write that skipped the
// checks, or a binary whose rules moved) is logged at ERROR and left out: the
// feeds naming it then fail as naming an unknown transform.
func loadTransforms(ctx context.Context, db *DB) (map[string]*aitx.Transform, error) {
	stored, err := db.Transforms(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*aitx.Transform, len(stored))
	for _, s := range stored {
		t, err := aitx.Parse(s.Name, []byte(s.Spec))
		if err != nil {
			slog.Error("stored AI transform does not parse; the pipes naming it fail until it is set again",
				"transform", s.Name, "err", err)
			continue
		}
		out[s.Name] = t
	}
	return out, nil
}

// aiRun is a fetch cycle's or a preview's AI: the process's engine and the
// transforms the run read from the store.
type aiRun struct {
	engine     *aitx.Engine
	transforms map[string]*aitx.Transform
}

// unknownTransform refuses the first of names, a pipe's #ai transforms
// (mod.AITransforms), that r does not hold, or holds with a use other than
// rewrite (D156), as a fetch and a preview refuse it before any
// request (D140). A nil r, a fetch cycle's in a process with no usable
// engine, holds none.
func (r *aiRun) unknownTransform(names []string) error {
	for _, name := range names {
		if r == nil || r.transforms[name] == nil {
			return fmt.Errorf("unknown AI transform %q", name)
		}
		if u := r.transforms[name].Use; u != aitx.UseRewrite {
			return fmt.Errorf("AI transform %q has use %q; #ai runs only rewrite transforms", name, u)
		}
	}
	return nil
}

// forFeed is the mod.Rewriter of feed c's #ai steps.
func (r *aiRun) forFeed(c *Feed) feedRewriter { return feedRewriter{run: r, feed: c} }

// feedRewriter runs a feed's #ai steps through the engine. feed is what its
// WARN names: the *Feed of a fetch, the URL of a preview, a replay's label
// (whose ctx logs it at DEBUG, mod.LogLevel).
type feedRewriter struct {
	run  *aiRun
	feed any
}

// Rewrite returns the item's card, its title and its dedup key, or ok
// false when the item stays as it is.
// A failure is one WARN naming the feed, the item's link, the transform and
// the reason (the AI-transforms design §5.4); a call the cancellation cut logs nothing, since the
// step then cuts the whole fetch (D102).
func (r feedRewriter) Rewrite(ctx context.Context, name string, i *mod.RawItem) (mod.Card, bool) {
	res, t := r.rewriteResult(ctx, name, i)
	return r.settle(ctx, name, t, i, res)
}

// rewriteResult is the engine's answer for the item under the named
// transform, and the transform (nil when the run holds none of that name, whose
// result is a Failed "no-transform"). Rewrite is it plus settle; the recording
// rewriter (D176) reads the answer between the two.
func (r feedRewriter) rewriteResult(ctx context.Context, name string, i *mod.RawItem) (aitx.Result, *aitx.Transform) {
	t := r.run.transforms[name]
	if t == nil {
		return aitx.Result{Outcome: aitx.Failed, Reason: "no-transform"}, nil
	}
	return r.run.engine.Rewrite(ctx, t, i.Title, i.Content), t
}

// settle logs and notes a failed answer and returns what #ai takes of it.
func (r feedRewriter) settle(ctx context.Context, name string, t *aitx.Transform, i *mod.RawItem, res aitx.Result) (mod.Card, bool) {
	if t == nil {
		slog.Log(ctx, mod.LogLevel(ctx), "ai transform kept the article", "feed", r.feed, "link", i.Link, "transform", name, "reason", "no-transform")
		i.AddNote(mod.AIStep, mod.NoteAIFailed, "no-transform")
		return mod.Card{}, false
	}
	if ctx.Err() != nil {
		return mod.Card{}, false
	}
	if res.Outcome == aitx.Failed {
		slog.Log(ctx, mod.LogLevel(ctx), "ai transform kept the article", "feed", r.feed, "link", i.Link, "transform", name, "reason", res.Reason, "err", res.Err)
		i.AddNote(mod.AIStep, mod.NoteAIFailed, res.Reason)
	}
	if res.Outcome != aitx.Rewritten {
		return mod.Card{}, false
	}
	return mod.Card{Content: res.Content, Title: res.Title, DedupKey: res.DedupKey}, true
}
