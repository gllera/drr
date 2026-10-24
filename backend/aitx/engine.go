// D140: engine.go calls the Claude API for one transform and one
// article, holds the day's token cap and counts usage (spec §5.2, §5.4, §6).
package aitx

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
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

// Result is one Rewrite. Content is the input's on Kept and Failed.
type Result struct {
	Content string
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
	now     func() time.Time // the clock; a test sets it

	mu        sync.Mutex
	configErr error
	day       int64
	dayTokens int64
	since     map[string]TransformStats
	today     map[string]TransformStats
}

// New validates cfg and builds a client that uses the key file's key and
// nothing from the environment: WithoutEnvironmentDefaults keeps the SDK's
// default chain (ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN, an ant profile,
// ANTHROPIC_BASE_URL, ANTHROPIC_CUSTOM_HEADERS) out.
func New(cfg Config) (*Engine, error) {
	if cfg.KeyFile == "" {
		return nil, errors.New("ai: no key file")
	}
	if cfg.Model == "" {
		return nil, errors.New("ai: --ai-model is empty")
	}
	effort := anthropic.OutputConfigEffort(cfg.Effort)
	switch effort {
	case anthropic.OutputConfigEffortLow, anthropic.OutputConfigEffortMedium, anthropic.OutputConfigEffortHigh:
	default:
		return nil, fmt.Errorf("ai: --ai-effort %q: want low, medium or high", cfg.Effort)
	}
	if cfg.Thinking != "off" && cfg.Thinking != "adaptive" {
		return nil, fmt.Errorf("ai: --ai-thinking %q: want off or adaptive", cfg.Thinking)
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("ai: --ai-timeout %v: want a positive duration", cfg.Timeout)
	}
	if cfg.DailyTokens < 0 {
		return nil, fmt.Errorf("ai: --ai-daily-tokens %d: want 0 (no cap) or more", cfg.DailyTokens)
	}
	if cfg.MaxInput <= 0 {
		return nil, fmt.Errorf("ai: --ai-max-input %d: want a positive size", cfg.MaxInput)
	}
	if cfg.BaseURL != "" {
		u, err := url.Parse(cfg.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("ai: --ai-base-url %q: want an http or https URL with a host", cfg.BaseURL)
		}
	}
	key, err := LoadKey(cfg.KeyFile, "ai key file")
	if err != nil {
		return nil, err
	}
	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(key),
		option.WithHTTPClient(&http.Client{}),
	}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	return &Engine{
		client:  anthropic.NewClient(opts...),
		model:   cfg.Model,
		effort:  effort,
		thinkOn: cfg.Thinking == "adaptive",
		timeout: cfg.Timeout,
		cap:     cfg.DailyTokens,
		maxIn:   cfg.MaxInput,
		now:     time.Now,
		since:   map[string]TransformStats{},
		today:   map[string]TransformStats{},
	}, nil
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
// with Err wrapping context.Canceled, which is not counted.
func (e *Engine) Rewrite(ctx context.Context, t *Transform, title, content string) Result {
	doc, err := Compact(title, content, e.maxIn)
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
		err := errors.New("aitx: the model refused")
		if cat := msg.StopDetails.Category; cat != "" {
			err = fmt.Errorf("aitx: the model refused (%s)", cat)
		}
		return e.failed(t, content, "refusal", err, true)
	case anthropic.StopReasonMaxTokens:
		return e.failed(t, content, "max-tokens", errors.New("aitx: the answer was cut at max_tokens"), true)
	default:
		return e.failed(t, content, "api", fmt.Errorf("aitx: the model stopped with %q", msg.StopReason), true)
	}
	var text strings.Builder
	for _, b := range msg.Content {
		if tb, ok := b.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(tb.Text)
		}
	}
	rendered, keep, err := t.Apply(doc, []byte(text.String()))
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
	return Result{Content: rendered, Outcome: Rewritten}
}

// callError classifies an SDK error by its status or cause, never by its
// message. A config failure (401, 402, 403, 404, a transport failure no retry
// mends) stops the engine for good; everything else is "api", or "timeout"
// for the per-call deadline.
func (e *Engine) callError(err error) (string, error) {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound:
			return "config", e.stop(fmt.Errorf("aitx: the Claude API refused the configuration (check the key, the account's billing and --ai-model %q): %w", e.model, err))
		}
		return "api", err
	}
	switch {
	case PermanentTransportFailure(err):
		return "config", e.stop(fmt.Errorf("aitx: the Claude API cannot be reached as configured: %w", err))
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", err
	}
	return "api", err
}

// stop makes the engine's failure sticky: no further request is sent. The
// first stop says so once, at WARN, in the sorter's wording; until drr
// restarts the fetch cycles skip the #ai feeds (Stopped, D140).
func (e *Engine) stop(err error) error {
	e.mu.Lock()
	first := e.configErr == nil
	if first {
		e.configErr = err
	}
	e.mu.Unlock()
	if first {
		slog.Warn("ai transforms stopped until drr restarts; fix the configuration", "err", err)
	}
	return err
}

// Stopped reports whether a configuration error has stopped the engine for
// the life of the process: Status().ConfigError names it.
func (e *Engine) Stopped() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.configErr != nil
}

// PermanentTransportFailure reports a transport failure no retry can mend
// and no passing condition can heal (D136), by type, never by
// message: a server certificate that names another host or chains to no
// trusted authority (or is invalid in another way than by its dates), or a
// request the transport refused to send because its URL is unusable, which
// the http.Client reports as a *url.Error whose cause is no network error and
// whose URL does not parse, names a scheme other than http and https, or has
// no host. The last test is the URL's own, not just the cause's type: a
// temporary failure can surface with a cause that is no net.Error too (an
// HTTP/2 stream's), and a configuration error stops sorting, and the AI
// transforms, until drr restarts, so only a cause that cannot heal on its own
// may be one. A host the resolver says does not exist (a resolver can answer
// NXDOMAIN before the network is up), an expired or not-yet-valid certificate
// (a host that boots with a wrong clock heals once NTP syncs), a refused
// connection, a reset (a syscall.Errno, so a net.Error), a resolver failing or
// timing out, a deadline and an EOF stay temporary (categorize.go's
// transportFailure). Shared by the sorter's calls and the Engine's (D140).
func PermanentTransportFailure(err error) bool {
	var (
		unknownCA x509.UnknownAuthorityError
		badHost   x509.HostnameError
		badCert   x509.CertificateInvalidError
	)
	if errors.As(err, &unknownCA) || errors.As(err, &badHost) {
		return true
	}
	if errors.As(err, &badCert) {
		return badCert.Reason != x509.Expired
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return false
	}
	var netErr net.Error
	if errors.As(ue.Err, &netErr) || errors.Is(ue.Err, io.EOF) || errors.Is(ue.Err, io.ErrUnexpectedEOF) ||
		errors.Is(ue.Err, context.DeadlineExceeded) || errors.Is(ue.Err, context.Canceled) {
		return false
	}
	u, perr := url.Parse(ue.URL)
	return perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == ""
}
