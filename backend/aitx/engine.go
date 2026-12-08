// D140: engine.go calls the Claude API for one transform and one
// article, holds the day's token cap and counts usage (the AI-transforms design §5.2, §5.4, §6).
package aitx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

// MaxTokens is the request's max_tokens: room for an answer and, with
// thinking adaptive, for the thinking.
const MaxTokens = 16000

// Config is the engine's configuration (the AI-transforms design §6).
type Config struct {
	KeyFile, Model, Effort, Thinking string
	Timeout                          time.Duration
	DailyTokens                      int64 // 0: no cap
	MaxInput                         int   // bytes of compact text
	BaseURL                          string
	// Flag names the flag family in configuration errors, New's and a
	// stopped engine's: "ai" (the default), "summary" (D156) or "digest" (D159).
	Flag string
}

// Outcome is what Rewrite did with an article.
type Outcome int

const (
	// Failed: the article is unchanged; Reason says why. It is the zero
	// value, so an unset Result never reads as a rewrite.
	Failed Outcome = iota
	// Rewritten: Result.Content is the rendered template.
	Rewritten
	// Kept: the model left the article as it was.
	Kept
)

// Result is one Rewrite. Content is the input's on Kept and Failed. Title is
// the card's title on Rewritten (D151), empty otherwise and when
// the transform made none: the article keeps its own title then. Dropped is
// the card's Dropped on Rewritten (D156): the values a summary's
// checks took out, for the caller to log. DedupKey is the card's on
// Rewritten (D184), nil otherwise.
type Result struct {
	Content  string
	Title    string
	Dropped  int
	DedupKey *int64
	Outcome  Outcome
	Reason   string // the failure reason, when Failed
	Err      error  // the cause, when Failed
}

// TransformStats counts one transform's calls and their outcomes.
type TransformStats struct {
	Calls            int64            `json:"calls,omitzero"`
	InputTokens      int64            `json:"input_tokens,omitzero"`
	OutputTokens     int64            `json:"output_tokens,omitzero"`
	CacheReadTokens  int64            `json:"cache_read_tokens,omitzero"`
	CacheWriteTokens int64            `json:"cache_write_tokens,omitzero"`
	Rewritten        int64            `json:"rewritten,omitzero"`
	Kept             int64            `json:"kept,omitzero"`
	Failed           map[string]int64 `json:"failed,omitempty"`
}

// Status is a copy of the engine's counters: Since the process started and
// Today (the UTC day Day, days since the epoch), per transform name.
type Status struct {
	Model, ConfigError string
	Day, DayTokens     int64
	DailyCap           int64
	Reserved           int64 // tokens open batches hold against the cap (D158)
	Since, Today       map[string]TransformStats
}

// Engine calls the API. One Engine is shared by every fetch worker.
type Engine struct {
	client  anthropic.Client
	model   string
	effort  anthropic.OutputConfigEffort
	thinkOn bool
	timeout time.Duration
	cap     int64
	maxIn   int
	flag    string           // Config.Flag, defaulted: the stop's messages name it
	now     func() time.Time // the clock; a test sets it

	mu        sync.Mutex
	configErr error
	day       int64
	dayTokens int64
	// unflushed is the part of dayTokens counted since the last
	// TakeUnflushed, for the caller to add to the store's day;
	// reserved is what open batches hold against the cap. A day roll
	// clears the first and not the second (D158).
	unflushed int64
	reserved  int64
	since     map[string]TransformStats
	today     map[string]TransformStats
	// live is what the live calls on their way hold against the cap: each
	// one's estimate, from its admission until its usage or its failure
	// settles it (D234), so calls admitted together
	// see each other. A day roll leaves it.
	live int64
}

// thinkingRequired are the model families whose API answers 400 to disabled
// thinking at every effort (D156, D157); claude-fable-5 covers
// claude-fable-5-1, and claude-mythos-5 claude-mythos-5-1. A model missing
// here is not caught at startup: its first call's 400 is an api failure
// (ConfigFailure's NotConfig), which trips the breakers on every cycle
// instead of stopping the engine.
var thinkingRequired = []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-fable-5", "claude-mythos-5"}

// rejectsDisabledThinking reports whether model is of a thinkingRequired
// family, by prefix, so a dated or suffixed id is caught
// (claude-sonnet-5-5-20261001); a digit after the prefix is another version
// (claude-sonnet-5-50) and is not (D157).
func rejectsDisabledThinking(model string) bool {
	for _, p := range thinkingRequired {
		if rest, ok := strings.CutPrefix(model, p); ok && (rest == "" || rest[0] < '0' || rest[0] > '9') {
			return true
		}
	}
	return false
}

// New validates cfg and builds a client that uses the key file's key and
// nothing from the environment (NewClient). A bad setting is an error, and
// fails the command at startup; a model that rejects disabled thinking,
// configured with thinking off, is not: the engine is stopped from the start
// (Stopped, Status().ConfigError) and says so once at ERROR, so a drr.yaml
// that names one keeps the reader up (D157, a thinking mismatch
// starts the engine stopped).
func New(cfg Config) (*Engine, error) {
	fl := cfg.Flag
	if fl == "" {
		fl = "ai"
	}
	if cfg.KeyFile == "" {
		return nil, errors.New("ai: no key file")
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("ai: --%s-model is empty", fl)
	}
	effort, ok := ParseEffort(cfg.Effort)
	if !ok {
		return nil, fmt.Errorf("ai: --%s-effort %q: want low, medium or high", fl, cfg.Effort)
	}
	if cfg.Thinking != "off" && cfg.Thinking != "adaptive" {
		return nil, fmt.Errorf("ai: --%s-thinking %q: want off or adaptive", fl, cfg.Thinking)
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("ai: --%s-timeout %v: want a positive duration", fl, cfg.Timeout)
	}
	if cfg.DailyTokens < 0 {
		return nil, fmt.Errorf("ai: --%s-daily-tokens %d: want 0 (no cap) or more", fl, cfg.DailyTokens)
	}
	if cfg.MaxInput <= 0 {
		return nil, fmt.Errorf("ai: --%s-max-input %d: want a positive size", fl, cfg.MaxInput)
	}
	if !ValidBaseURL(cfg.BaseURL) {
		return nil, fmt.Errorf("ai: --%s-base-url %q: want an http or https URL with a host", fl, cfg.BaseURL)
	}
	key, err := LoadKey(cfg.KeyFile, "ai key file")
	if err != nil {
		return nil, err
	}
	e := &Engine{
		client:  NewClient(key, cfg.BaseURL),
		model:   cfg.Model,
		effort:  effort,
		thinkOn: cfg.Thinking == "adaptive",
		timeout: cfg.Timeout,
		cap:     cfg.DailyTokens,
		maxIn:   cfg.MaxInput,
		flag:    fl,
		now:     time.Now,
		since:   map[string]TransformStats{},
		today:   map[string]TransformStats{},
	}
	if !e.thinkOn && rejectsDisabledThinking(cfg.Model) {
		e.configErr = fmt.Errorf("aitx: --%s-thinking off: %s rejects disabled thinking; use adaptive", fl, cfg.Model)
		slog.Error(e.feature()+" stopped until drr restarts; fix the configuration", "err", e.configErr)
	}
	return e, nil
}

// Model is the configured model.
func (e *Engine) Model() string { return e.model }

// Status returns a deep copy of the counters.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollLocked()
	s := Status{Model: e.model, Day: e.day, DayTokens: e.dayTokens, DailyCap: e.cap, Reserved: e.reserved,
		Since: copyStats(e.since), Today: copyStats(e.today)}
	if e.configErr != nil {
		s.ConfigError = e.configErr.Error()
	}
	return s
}

func copyStats(m map[string]TransformStats) map[string]TransformStats {
	out := make(map[string]TransformStats, len(m))
	for k, v := range m {
		v.Failed = maps.Clone(v.Failed)
		out[k] = v
	}
	return out
}

// rollLocked starts a new day's count when the UTC day has changed.
func (e *Engine) rollLocked() {
	if d := e.now().UTC().Unix() / 86400; d != e.day {
		e.day, e.dayTokens, e.unflushed, e.today = d, 0, 0, map[string]TransformStats{}
	}
}

// bump applies f to the transform's counters, since start and today.
func (e *Engine) bump(name string, f func(*TransformStats)) {
	for _, m := range []map[string]TransformStats{e.since, e.today} {
		s := m[name]
		s.Failed = maps.Clone(s.Failed)
		f(&s)
		m[name] = s
	}
}

func (e *Engine) failed(t *Transform, content, reason string, err error, count bool) Result {
	if count {
		e.mu.Lock()
		e.rollLocked()
		e.bump(t.Name, func(s *TransformStats) {
			if s.Failed == nil {
				s.Failed = map[string]int64{}
			}
			s.Failed[reason]++
		})
		e.mu.Unlock()
	}
	return Result{Content: content, Outcome: Failed, Reason: reason, Err: err}
}

// failure is a Failed result as the *Failure the batch and digest calls
// return.
func (r Result) failure() *Failure { return &Failure{Reason: r.Reason, Err: r.Err} }

// Rewrite sends the article to the model under t and applies the answer. It
// never fails the article: whatever goes wrong is a Failed result whose
// Content is content, unchanged. A ctx cancelled by the caller gives Failed
// with Err wrapping context.Canceled, which is not counted. A summary
// transform (D156) reads the article with its <pre> blocks' lines
// kept, and its card is Content on Rewritten, which the caller stores beside
// the article instead of over it. It is build, the call and answer
// (D158): a batch sends the same request and applies its answer
// with Answer. The call holds its estimate against the cap from its
// admission until its answer's usage replaces it; a failed call, or one cut
// on its way, releases it and counts nothing (D234).
func (e *Engine) Rewrite(ctx context.Context, t *Transform, title, content string) Result {
	doc, params, hold, fail := e.build(t, title, content, true)
	if fail != nil {
		return *fail
	}
	held := hold
	defer func() { e.settle(held, 0) }() // a failure's, or a panic's on the way
	msg, fail := e.call(ctx, t, params, content)
	if fail != nil {
		return *fail
	}
	held = 0
	return e.answer(t, doc, content, msg, hold)
}

// call sends params, the one live call (Rewrite's, and a digest preview's,
// D159). The timeout bounds the whole call, the SDK's retries
// included. A failure is a Failed result whose Content is content, counted
// unless the caller cancelled ctx.
func (e *Engine) call(ctx context.Context, t *Transform, params anthropic.MessageNewParams, content string) (*anthropic.Message, *Result) {
	callCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	msg, err := e.client.Messages.New(callCtx, params)
	if err != nil {
		if ctx.Err() != nil {
			r := e.failed(t, content, "api", fmt.Errorf("aitx: %w", ctx.Err()), false)
			return nil, &r
		}
		reason, err := e.callError(err)
		r := e.failed(t, content, reason, err, true)
		return nil, &r
	}
	return msg, nil
}

// Answer applies a model answer to an article as Rewrite does after its call
// (D158): it counts msg's usage, compacts title and content again
// (Compact is deterministic), checks the stop reason and applies t. The usage
// is counted first, whatever follows: the request was paid for, even when a
// summary-max-input lowered since the send makes the compaction fail.
func (e *Engine) Answer(t *Transform, title, content string, msg *anthropic.Message) Result {
	e.CountUsage(t.Name, msg.Usage)
	doc, fail := e.compact(t, title, content)
	if fail != nil {
		return *fail
	}
	return e.judge(t, doc, content, msg)
}

// Tokens is every token u counts against the day: input, output and the
// cache's writes and reads.
func Tokens(u anthropic.Usage) int64 {
	return u.InputTokens + u.OutputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

// CountUsage counts one answer's usage u against the day and transform
// name's stats, one call, exactly as Rewrite and Answer count theirs
// (D158): for a paid batch answer that is not applied.
func (e *Engine) CountUsage(name string, u anthropic.Usage) { e.countUsage(name, u, 0) }

// countUsage is CountUsage that also settles a live call's hold, in the
// same step (D234): no admission sees the call
// neither held nor counted.
func (e *Engine) countUsage(name string, u anthropic.Usage, hold int64) {
	in, out := u.InputTokens, u.OutputTokens
	cw, cr := u.CacheCreationInputTokens, u.CacheReadInputTokens
	n := Tokens(u)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollLocked()
	e.live -= hold
	e.dayTokens += n
	e.unflushed += n
	e.bump(name, func(s *TransformStats) {
		s.Calls++
		s.InputTokens += in
		s.OutputTokens += out
		s.CacheWriteTokens += cw
		s.CacheReadTokens += cr
	})
}

// CountEstimate counts n tokens against the day, in no transform's stats
// (D158): a spend whose usage is unknown, as a batch's reservation
// when its results cannot be read.
func (e *Engine) CountEstimate(n int64) { e.settle(0, n) }

// settle ends a live call's hold without an answer (D234):
// the hold leaves the calls on their way and spent, what the call is taken to
// have cost (nothing, or a digest's estimate when it was cut on its way),
// joins the day, in one step.
func (e *Engine) settle(hold, spent int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollLocked()
	e.live -= hold
	e.dayTokens += spent
	e.unflushed += spent
}

// compact reads the article as t's request does; a Compact failure is a
// counted Failed result.
func (e *Engine) compact(t *Transform, title, content string) (*Doc, *Result) {
	doc, err := Compact(title, content, e.maxIn, t.Use == UseSummary)
	if err != nil {
		reason := "bad-answer"
		if errors.Is(err, ErrTooLarge) {
			reason = "too-large"
		}
		r := e.failed(t, content, reason, err, true)
		return nil, &r
	}
	return doc, nil
}

// build is Rewrite's first half (D158): Compact, then the request
// over the compact text, held against the cap when live (request). A non-nil
// fail means do not send: it is a Failed result, already counted, and
// nothing is held.
func (e *Engine) build(t *Transform, title, content string, live bool) (doc *Doc, params anthropic.MessageNewParams, hold int64, fail *Result) {
	doc, fail = e.compact(t, title, content)
	if fail != nil {
		return nil, params, 0, fail
	}
	if params, hold, fail = e.request(t, doc.Text, content, live); fail != nil {
		return nil, params, 0, fail
	}
	return doc, params, hold, nil
}

// request is a call's admission and its params, with text as the user
// message: the config stop, the cap check (open batches' reservations and
// the live calls' holds count against it) and the request (the cached system
// prompt, the schema as the output format, the effort and the thinking). An
// article's text is its compact form (build), a digest's its window's
// (D159). A live call is admitted and holds its estimate in one
// step (D234), hold, which its caller settles; a
// batch's request holds nothing here, its batch's reservation does once
// sent. A non-nil fail means do not send: it is a Failed result whose
// Content is content, already counted, and nothing is held.
func (e *Engine) request(t *Transform, text, content string, live bool) (params anthropic.MessageNewParams, hold int64, fail *Result) {
	e.mu.Lock()
	e.rollLocked()
	if e.configErr != nil {
		err := e.configErr
		e.mu.Unlock()
		r := e.failed(t, content, "config", err, true)
		return params, 0, &r
	}
	if e.cap > 0 && e.dayTokens+e.reserved+e.live >= e.cap {
		e.mu.Unlock()
		r := e.failed(t, content, "daily-cap", errors.New("aitx: the daily token cap is reached"), true)
		return params, 0, &r
	}
	if live {
		hold = estimate(t, text)
		e.live += hold
	}
	e.mu.Unlock()

	params = anthropic.MessageNewParams{
		Model:     anthropic.Model(e.model),
		MaxTokens: MaxTokens,
		System: []anthropic.TextBlockParam{{
			Text:         t.System(),
			CacheControl: anthropic.NewCacheControlEphemeralParam(),
		}},
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(text))},
		OutputConfig: anthropic.OutputConfigParam{
			Effort: e.effort,
			Format: anthropic.JSONOutputFormatParam{Schema: t.schema},
		},
		Thinking: anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}},
	}
	if e.thinkOn {
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}}
	}
	return params, hold, nil
}

// answer is Rewrite's second half (D158): usage, which settles the
// call's hold (D234), stop reason, Apply and the
// outcome counters.
func (e *Engine) answer(t *Transform, doc *Doc, content string, msg *anthropic.Message, hold int64) Result {
	e.countUsage(t.Name, msg.Usage, hold)
	return e.judge(t, doc, content, msg)
}

// judge is answer once the usage is counted: the stop reason, then t's
// application of the answer.
func (e *Engine) judge(t *Transform, doc *Doc, content string, msg *anthropic.Message) Result {
	if reason, err := stopFailure(msg); err != nil {
		return e.failed(t, content, reason, err, true)
	}
	card, keep, err := t.Apply(doc, []byte(AnswerText(msg)))
	if err != nil {
		var f *Failure
		if errors.As(err, &f) {
			return e.failed(t, content, f.Reason, err, true)
		}
		return e.failed(t, content, "bad-answer", err, true)
	}
	if keep {
		e.mu.Lock()
		e.bump(t.Name, func(s *TransformStats) { s.Kept++ })
		e.mu.Unlock()
		return Result{Content: content, Outcome: Kept}
	}
	e.mu.Lock()
	e.bump(t.Name, func(s *TransformStats) { s.Rewritten++ })
	e.mu.Unlock()
	return Result{Content: card.Content, Title: card.Title, Dropped: card.Dropped, DedupKey: card.DedupKey, Outcome: Rewritten}
}

// stopFailure is the failure msg's stop reason makes, a nil err when the
// model ended its turn: a refusal, an answer cut at max_tokens, or any other
// stop, which is "api".
func stopFailure(msg *anthropic.Message) (reason string, err error) {
	switch msg.StopReason {
	case anthropic.StopReasonEndTurn:
		return "", nil
	case anthropic.StopReasonRefusal:
		return "refusal", RefusalError("aitx: the model refused", msg)
	case anthropic.StopReasonMaxTokens:
		return "max-tokens", errors.New("aitx: the answer was cut at max_tokens")
	}
	return "api", fmt.Errorf("aitx: the model stopped with %q", msg.StopReason)
}

// TakeUnflushed returns the UTC day and the tokens counted since the last
// take, and zeroes the latter (D158).
func (e *Engine) TakeUnflushed() (day, tokens int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollLocked()
	day, tokens = e.day, e.unflushed
	e.unflushed = 0
	return day, tokens
}

// SyncDay sets the day's count to stored (the store's total, which includes
// every flushed take) plus what is unflushed; a day other than the engine's
// is ignored (D158).
func (e *Engine) SyncDay(day, stored int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollLocked()
	if day == e.day {
		e.dayTokens = stored + e.unflushed
	}
}

// SetReserved sets the tokens open batches hold against the cap. It
// survives a day roll: a batch sent yesterday still answers today
// (D158).
func (e *Engine) SetReserved(tokens int64) {
	e.mu.Lock()
	e.reserved = tokens
	e.mu.Unlock()
}

// Room is the tokens left under the cap today after the reservations and
// the live calls' holds; math.MaxInt64 without a cap.
func (e *Engine) Room() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rollLocked()
	if e.cap <= 0 {
		return math.MaxInt64
	}
	return max(0, e.cap-e.dayTokens-e.reserved-e.live)
}

// callError classifies an SDK error by its status or cause, never by its
// message. A config failure (ConfigFailure) stops the engine for good;
// everything else is "api", or "timeout" for the per-call deadline. An API
// error never reads as the deadline: the SDK returns its *anthropic.Error
// bare, and the type neither wraps nor matches another error
// (TestAPIErrorCarriesNoDeadline), so only a call the deadline cut before an
// answer is a timeout.
func (e *Engine) callError(err error) (string, error) {
	switch ConfigFailure(err) {
	case NotConfig:
	case Unreachable:
		return "config", e.stop(fmt.Errorf("aitx: the Claude API cannot be reached as configured: %w", err))
	default:
		return "config", e.stop(fmt.Errorf("aitx: the Claude API refused the configuration (check the key, the account's billing and --%s-model %q): %w", e.flag, e.model, err))
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", err
	}
	return "api", err
}

// stop makes the engine's failure sticky: no further request is sent. The
// first stop says so once, at WARN, in the sorter's wording and naming the
// engine's feature; until drr restarts the fetch cycles skip the #ai feeds
// (Stopped, D140), or fetch the ticked feeds without summaries (D156).
func (e *Engine) stop(err error) error {
	e.mu.Lock()
	first := e.configErr == nil
	if first {
		e.configErr = err
	}
	e.mu.Unlock()
	if first {
		slog.Warn(e.feature()+" stopped until drr restarts; fix the configuration", "err", err)
	}
	return err
}

// feature is what the engine runs, as its messages name it: "summaries" for
// the summary engine (D156), "ai transforms" for the #ai one.
func (e *Engine) feature() string {
	switch e.flag {
	case "summary":
		return "summaries"
	case "digest":
		return "digests"
	}
	return "ai transforms"
}

// Stopped reports whether a configuration error has stopped the engine for
// the life of the process, at a call or from the start (New):
// Status().ConfigError names it.
func (e *Engine) Stopped() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.configErr != nil
}
