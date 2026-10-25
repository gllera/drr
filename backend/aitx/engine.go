// D140: engine.go calls the Claude API for one transform and one
// article, holds the day's token cap and counts usage (spec §5.2, §5.4, §6).
package aitx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

// MaxTokens is the request's max_tokens: room for an answer and, with
// thinking adaptive, for the thinking.
const MaxTokens = 16000

// Config is the engine's configuration (spec §6).
type Config struct {
	KeyFile, Model, Effort, Thinking string
	Timeout                          time.Duration
	DailyTokens                      int64 // 0: no cap
	MaxInput                         int   // bytes of compact text
	BaseURL                          string
	// Flag names the flag family in configuration errors, New's and a
	// stopped engine's: "ai" (the default) or "summary" (D156).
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
// checks took out, for the caller to log.
type Result struct {
	Content string
	Title   string
	Dropped int
	Outcome Outcome
	Reason  string // the failure reason, when Failed
	Err     error  // the cause, when Failed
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
	since     map[string]TransformStats
	today     map[string]TransformStats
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
	s := Status{Model: e.model, Day: e.day, DayTokens: e.dayTokens, DailyCap: e.cap,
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
		e.day, e.dayTokens, e.today = d, 0, map[string]TransformStats{}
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

// Rewrite sends the article to the model under t and applies the answer. It
// never fails the article: whatever goes wrong is a Failed result whose
// Content is content, unchanged. A ctx cancelled by the caller gives Failed
// with Err wrapping context.Canceled, which is not counted. A summary
// transform (D156) reads the article with its <pre> blocks' lines
// kept, and its card is Content on Rewritten, which the caller stores beside
// the article instead of over it.
func (e *Engine) Rewrite(ctx context.Context, t *Transform, title, content string) Result {
	doc, err := Compact(title, content, e.maxIn, t.Use == UseSummary)
	if err != nil {
		reason := "bad-answer"
		if errors.Is(err, ErrTooLarge) {
			reason = "too-large"
		}
		return e.failed(t, content, reason, err, true)
	}
	e.mu.Lock()
	e.rollLocked()
	if e.configErr != nil {
		err := e.configErr
		e.mu.Unlock()
		return e.failed(t, content, "config", err, true)
	}
	if e.cap > 0 && e.dayTokens >= e.cap {
		e.mu.Unlock()
		return e.failed(t, content, "daily-cap", errors.New("aitx: the daily token cap is reached"), true)
	}
	e.mu.Unlock()

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(e.model),
		MaxTokens: MaxTokens,
		System: []anthropic.TextBlockParam{{
			Text:         t.System(),
			CacheControl: anthropic.NewCacheControlEphemeralParam(),
		}},
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(doc.Text))},
		OutputConfig: anthropic.OutputConfigParam{
			Effort: e.effort,
			Format: anthropic.JSONOutputFormatParam{Schema: t.Schema()},
		},
		Thinking: anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}},
	}
	if e.thinkOn {
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}}
	}
	// The timeout bounds the whole call, the SDK's retries included.
	callCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	msg, err := e.client.Messages.New(callCtx, params)
	if err != nil {
		if ctx.Err() != nil {
			return e.failed(t, content, "api", fmt.Errorf("aitx: %w", ctx.Err()), false)
		}
		reason, err := e.callError(err)
		return e.failed(t, content, reason, err, true)
	}
	e.mu.Lock()
	e.rollLocked()
	in, out := msg.Usage.InputTokens, msg.Usage.OutputTokens
	cw, cr := msg.Usage.CacheCreationInputTokens, msg.Usage.CacheReadInputTokens
	e.dayTokens += in + out + cw + cr
	e.bump(t.Name, func(s *TransformStats) {
		s.Calls++
		s.InputTokens += in
		s.OutputTokens += out
		s.CacheWriteTokens += cw
		s.CacheReadTokens += cr
	})
	e.mu.Unlock()

	switch msg.StopReason {
	case anthropic.StopReasonEndTurn:
	case anthropic.StopReasonRefusal:
		return e.failed(t, content, "refusal", RefusalError("aitx: the model refused", msg), true)
	case anthropic.StopReasonMaxTokens:
		return e.failed(t, content, "max-tokens", errors.New("aitx: the answer was cut at max_tokens"), true)
	default:
		return e.failed(t, content, "api", fmt.Errorf("aitx: the model stopped with %q", msg.StopReason), true)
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
	return Result{Content: card.Content, Title: card.Title, Dropped: card.Dropped, Outcome: Rewritten}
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
	if e.flag == "summary" {
		return "summaries"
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
