package mod

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"drr/internal/jsonx"
)

// maxSubprocessOutput caps the bytes buffered from an external command's stdout
// (a built-in module's shell step or an ingest fetcher). Above this, the writer
// returns an error which propagates as a broken pipe to the subprocess.
// Defense-in-depth against runaway output OOM'ing the process. An internal
// detail of RunSubprocess, which both the module and ingest paths run through.
const maxSubprocessOutput = 64 << 20

// cappedBuffer buffers subprocess output up to limit bytes and fails the write
// that would exceed it, rather than growing unbounded. It backs the capped
// stdout in RunSubprocess.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.limit {
		return 0, fmt.Errorf("subprocess output exceeds %d bytes", c.limit)
	}
	return c.buf.Write(p)
}

// stderrTailBytes bounds the stderr captured from an asset command (see
// RunCommandTimeout) for failure diagnostics; stderrTailLines is how many of
// its trailing lines are folded into the returned error.
const (
	stderrTailBytes = 4 << 10
	stderrTailLines = 8
	// stderrReasonBytes caps the one stderr line RunSubprocess folds into a
	// failure (D106).
	stderrReasonBytes = 300
)

// tailBuffer keeps the most recent limit bytes written and never fails a
// write, so a chatty subprocess can narrate progress on stderr without
// OOM'ing the worker or getting a broken pipe mid-run.
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.limit:]...)
	}
	return len(p), nil
}

// Tail renders the captured stderr for an error message: CR progress rewrites
// count as line breaks, blank lines are dropped, and only the last
// stderrTailLines survive (error text clusters at the end; earlier bytes are
// usually progress spam), joined single-line so it embeds in a log attr.
func (t *tailBuffer) Tail() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var lines []string
	for _, l := range strings.FieldsFunc(string(t.buf), func(r rune) bool { return r == '\n' || r == '\r' }) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > stderrTailLines {
		lines = lines[len(lines)-stderrTailLines:]
	}
	return strings.Join(lines, "; ")
}

// LastLine is the last non-empty stderr line, capped at stderrReasonBytes on a
// rune boundary: the failure reason RunSubprocess appends. One line only, since
// a traceback could echo a secret.
func (t *tailBuffer) LastLine() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.FieldsFunc(string(t.buf), func(r rune) bool { return r == '\n' || r == '\r' })
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if len(l) > stderrReasonBytes {
			cut := stderrReasonBytes
			for cut > 0 && !utf8.RuneStart(l[cut]) {
				cut--
			}
			l = l[:cut] + "…"
		}
		return l
	}
	return ""
}

// CmdTimeout bounds a single external (shell) command invocation when > 0.
// main sets it from the resolved --cmd-timeout / DRR_CMD_TIMEOUT global after
// parsing; zero or negative (the default) means UNLIMITED — matching
// --asset-process-timeout's philosophy: a legitimate source (a slow archive
// backfill, a big media download inside an ingest command) can outlast any
// fixed budget, and the command is still bounded by run cancellation
// (SIGINT/SIGTERM) plus the WaitDelay/output-cap hardening. An operator who
// wants a hang guard opts in with --cmd-timeout. RunSubprocess applies it, so
// it bounds the ingest package's external-fetcher exec as well.
var CmdTimeout time.Duration

// subprocessWaitDelay is the grace period os/exec gives a subprocess to drain
// its pipe after the context is cancelled (or the command exits while a
// backgrounded grandchild still holds the inherited stdout open). Without it,
// cmd.Run() would block until the grandchild exits, ignoring the timeout and
// returning err=nil. This is a package-level var (not a const) so tests can
// lower it without affecting the production default.
var subprocessWaitDelay = 5 * time.Second

// RunSubprocess runs `/bin/sh -c args` with the given env and working directory
// (dir == "" inherits the process cwd), feeding stdin and capturing stdout
// capped at MaxSubprocessOutput. The command is bounded by CmdTimeout
// when --cmd-timeout is set (> 0); unlimited by default, bounded only by ctx
// cancellation. Returns the whitespace-trimmed stdout bytes; the caller decides
// what an empty result means (a no-op vs an error) and how to wrap a run
// failure. Shared by the built-in shell-module path and the ingest
// external-fetcher path, which run the same exec with different policies.
//
// subprocessWaitDelay ensures cancellation holds even when a shell mod
// backgrounds a child process that inherits stdout: without it, cmd.Run() would
// block until the grandchild exits (keeping the pipe open), ignoring the
// timeout and returning err=nil. With WaitDelay, os/exec force-closes the pipe
// after cancellation and cmd.Run() returns promptly with a non-nil error.
func RunSubprocess(ctx context.Context, args string, env []string, dir string, stdin io.Reader) ([]byte, error) {
	cctx := ctx
	if t := CmdTimeout; t > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}
	// Running an operator-authored string through a shell IS the external-module
	// contract (see backend/README.md → External mod protocol): a pipeline token
	// that is not a "#" built-in is a shell command, by design. `args` comes from
	// the store's recipe/feed config or a probe's override, and only a local
	// process (the CLI, stdio `drr mcp`) may introduce a new one: a write or a
	// probe over HTTP (the admin API, /mcp) may only name a string the store
	// already holds verbatim (main's refuseNewCommands, D114). So a new
	// command carries the trust level of the binary's own flags. Feed content
	// never reaches it; it arrives on this command's STDIN as JSON.
	//nolint:gosec // G204: operator-configured command, the documented design
	cmd := exec.CommandContext(cctx, "/bin/sh", "-c", args)
	cmd.Stdin = stdin
	cmd.Env = env
	cmd.Dir = dir
	out, err := runBounded(cmd)
	chargeCPU(ctx, cmd.ProcessState)
	if err != nil {
		return nil, err
	}
	return bytes.TrimSpace(out), nil
}

// RunSubprocessJSON is RunSubprocess with in JSON-encoded (HTML left
// unescaped) as the command's stdin: the stdin half of the external-command
// wire protocol, owned here so external pipe steps (runExternal) and external
// ingest strategies (ingest.Fetch) cannot drift in how they frame it. Empty
// output, error wrapping and decoding stay with each caller.
func RunSubprocessJSON(ctx context.Context, args string, env []string, dir string, in any) ([]byte, error) {
	var buf bytes.Buffer
	if err := jsonx.Encode(&buf, in); err != nil {
		return nil, fmt.Errorf("encode stdin: %w", err)
	}
	return RunSubprocess(ctx, args, env, dir, &buf)
}

// RunCommandTimeout runs argv (name plus args) under the same hardened bounds as
// RunSubprocess — subprocessWaitDelay and a maxSubprocessOutput-capped stdout —
// but via direct exec rather than /bin/sh, WITHOUT trimming (stdout may be binary,
// e.g. a transcoded asset), and with an explicit per-invocation timeout instead of
// the shared CmdTimeout. The asset-process command (assets.go) uses this
// with its own much longer bound (--asset-process-timeout), since media
// transcoding can outlast a feed/ingest command. A timeout <= 0 means UNLIMITED:
// no deadline is added and the command runs until it exits or ctx is cancelled
// (SIGINT/SIGTERM) — the WaitDelay + output-cap hardening still applies.
//
// Unlike RunSubprocess (whose external ingest/mod commands own the passthrough
// stderr as their documented log channel), stderr here is CAPTURED, not leaked:
// asset commands narrate progress on stderr (a transcoder's tty progress bar),
// and with many running in parallel that garbles drr's own output. On failure
// the tail of the captured stderr is folded into the returned error so the
// caller's warn line carries the diagnostic; on success it is discarded.
func RunCommandTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	// Same trust level as RunSubprocess above, and strictly narrower: direct
	// exec, no shell to interpret metacharacters. name/args come from
	// --asset-process / --asset-peek, which are operator flags.
	//nolint:gosec // G204: operator-configured command, no shell involved
	cmd := exec.CommandContext(ctx, name, args...)
	tail := &tailBuffer{limit: stderrTailBytes}
	cmd.Stderr = tail
	out, err := runBounded(cmd)
	chargeCPU(ctx, cmd.ProcessState)
	if err != nil {
		if t := tail.Tail(); t != "" {
			return nil, fmt.Errorf("%w; stderr: %s", err, t)
		}
		return nil, err
	}
	return out, nil
}

// runBounded is the shared hardened exec core: stdout captured into a
// maxSubprocessOutput-capped buffer, stderr passed through (its last line tailed into a
// failure's error) unless the caller already set one (RunCommandTimeout
// captures it), WaitDelay set so a
// backgrounded grandchild can't hold the pipe open past the deadline, and the
// command's whole process GROUP killed on cancellation (setProcessGroup) and
// again once Run returns (killProcessGroup), so no child outlives the call. The caller MUST build cmd via exec.CommandContext —
// os/exec rejects a Cancel hook on a context-less Cmd at Start — and sets any
// stdin/env/dir.
func runBounded(cmd *exec.Cmd) ([]byte, error) {
	out := &cappedBuffer{limit: maxSubprocessOutput}
	cmd.Stdout = out
	var tail *tailBuffer
	if cmd.Stderr == nil {
		// The journal copy stays byte-identical; the tail only feeds the
		// failure reason (D106).
		tail = &tailBuffer{limit: stderrTailBytes}
		cmd.Stderr = io.MultiWriter(os.Stderr, tail)
	}
	cmd.WaitDelay = subprocessWaitDelay
	setProcessGroup(cmd)
	err := cmd.Run()
	// Cancel's group kill only fires when the context is done before the leader
	// exits; sweep the group after every run so a `foo & exit 0` grandchild
	// cannot outlive the call (D105).
	killProcessGroup(cmd)
	if err != nil {
		if tail != nil {
			if l := tail.LastLine(); l != "" {
				return nil, fmt.Errorf("%w; stderr: %s", err, l)
			}
		}
		return nil, err
	}
	return out.buf.Bytes(), nil
}

type RawItem struct {
	GUID      uint32     `json:"guid"`
	Title     string     `json:"title"`
	Content   string     `json:"content"`
	Link      string     `json:"link"`
	Published *time.Time `json:"published"`
	Raw       any        `json:"raw"`
	// Drop, when true, signals that this item should be silently discarded by
	// the pipeline. Set by #filter or by an external mod that emits
	// {"drop":true}. Dropped items are never written to the store but their
	// GUID is retained in the feed's dedup boundary so they are not
	// re-evaluated on subsequent fetches. Drop is NOT a pipeline error.
	Drop bool `json:"drop,omitzero"`
	// Lang is the article's ISO 639-1 language code, persisted in the
	// article's member as engine.ArticleData's "g" (empty = unknown,
	// field omitted).
	// Stamped by the caller's PRE-pipeline detection (DetectLangNode in
	// processItem) unless the ingest strategy declared one, so every pipeline
	// step can read it — #filter keep_lang decides from it — and a mod can
	// override it via this wire field. A post-pipe re-attempt covers content
	// grown past the detection gate mid-pipe. A declared value is never
	// clobbered by detection. Mutable, unlike GUID/Published.
	Lang string `json:"lang,omitempty"`
}

// RawField is one element of a parsed feed entry: text content, attributes,
// and any nested children. JSON keys are short ("@", "$", "+") so external
// shell modules see a compact form.
type RawField struct {
	Txt  string            `json:"@,omitempty"`
	Attr map[string]string `json:"$,omitempty"`
	Chld RawFeedItem       `json:"+,omitempty"`
}

// RawFeedItem is the parsed children of a feed <item>/<entry>, keyed by
// element local name. Each name maps to all occurrences in document order.
type RawFeedItem map[string][]RawField

// Text returns the first non-empty text value among the given child names.
func (r RawFeedItem) Text(names ...string) string {
	for _, name := range names {
		for _, f := range r[name] {
			if f.Txt != "" {
				return f.Txt
			}
		}
	}
	return ""
}

// Processor is a built-in pipeline step. Params carries the key=value options
// parsed from the step's pipeline token (e.g. "timeout=30s" in
// "#readability timeout=30s"); steps that take no options ignore it.
type Processor func(context.Context, Params, *RawItem) error

var registry = map[string]func() Processor{}

// Register registers a built-in processor available as "#name". The init
// factory runs once per New() so a built-in can capture per-instance state.
func Register(name string, init func() Processor) {
	if !strings.HasPrefix(name, "#") {
		name = "#" + name
	}
	registry[name] = init
}

type Module struct {
	processors    map[string]Processor
	domProcessors map[string]DOMProcessor
	// steps memoizes resolveStep by raw pipeline token (see resolveStep).
	steps map[string]resolvedStep
}

// New builds a Module with every registered built-in instantiated once.
func New() *Module {
	m := &Module{
		processors:    make(map[string]Processor, len(registry)),
		domProcessors: make(map[string]DOMProcessor, len(domRegistry)),
	}
	for name, init := range registry {
		m.processors[name] = init()
	}
	for name, init := range domRegistry {
		// The two forms share one namespace, and the dispatcher picks the DOM
		// one — so a name registered in both would silently shadow the string
		// step. That is a programming error at init time; say so loudly.
		if _, dup := m.processors[name]; dup {
			panic("mod: built-in " + name + " registered in both the string and DOM forms")
		}
		m.domProcessors[name] = init()
	}
	return m
}

// Process runs one pipeline token against an item, standalone. A built-in
// token is "#name [key=value ...]": the first whitespace field names the step,
// the rest are its parameters (quote-aware split, so a value may carry spaces
// — see splitParamFields); anything else (incl. shell commands whose first
// word merely contains spaces or "=") falls through to /bin/sh -c with the
// original args (runExternal).
//
// It is a one-token content session (see session.go), so a DOM-capable
// built-in parses and re-renders exactly as it did when it owned the
// round-trip itself. A PIPELINE should run through NewSession instead, which
// is what shares one parse across the whole run of DOM steps.
func (o *Module) Process(ctx context.Context, args string, i *RawItem) error {
	s := o.NewSession(i)
	defer s.Close()
	return s.Process(ctx, args)
}

// runExternal runs a pipeline step that is not a built-in as a shell command,
// piping the item through it as JSON.
func (o *Module) runExternal(ctx context.Context, args string, i *RawItem) error {
	// External pipe steps get SRR_ASSET_DIR pointing at the run's shared cache
	// dir, so a step can place self-hosted files there and reference them with
	// "#"-markers — the same asset contract external ingest strategies have.
	// Preview never stamps the dir (mod.WithCacheDir is fetch-only), so its
	// absence tells a step "no store: transform only". The environment is
	// computed per exec from the ctx-carried secret-scope grant (SubprocessEnv):
	// only the scopes this feed's recipe/override granted reach the command.
	//
	// The working directory is deliberately left INHERITED (unlike external
	// ingest, which does get cwd = the cache dir). Markers are resolved by
	// UploadCacheRef against the cache dir by name, not against cwd, so the
	// env var alone is the whole contract — while moving cwd would silently
	// break any existing mod invoked by a relative path ("./mods/x.sh" → exit
	// 127 → processItem error → feed.go drops the item with a WARN, and its
	// GUID is already in the dedup boundary, so the article is lost for good).
	// Validate never executes external steps and preview would keep the old
	// cwd, so that breakage would be invisible until articles went missing.
	env := SubprocessEnv(ctx)
	if dir := cacheDirFromContext(ctx); dir != "" {
		env = append(env, "SRR_ASSET_DIR="+dir)
	}
	out, err := RunSubprocessJSON(ctx, args, env, "", i)
	if err != nil {
		return err
	}

	// Empty/whitespace stdout means the shell step chose to emit nothing (a
	// `true`, a filter that dropped the line, a conditional no-op). Treat it as
	// "leave the item unchanged" rather than feeding "" to json.Unmarshal —
	// which errors with "unexpected end of JSON input" and (per feed.go) would
	// drop the item.
	if len(out) == 0 {
		return nil
	}

	// Preserve the typed Raw payload across the JSON round-trip — Unmarshal
	// would otherwise decode it into map[string]any, breaking type-asserts
	// in built-ins that run after a shell module.
	saved := i.Raw
	if err := jsonx.Unmarshal(out, i); err != nil {
		return err
	}
	i.Raw = saved
	return nil
}

// Builtins returns the registered built-in module names (e.g. "#sanitize"),
// sorted, for help and validation error messages. String and DOM steps are one
// namespace to every caller — which form a built-in is written in is an
// implementation detail of the module, not of the pipeline.
func Builtins() []string {
	names := slices.Concat(slices.Collect(maps.Keys(registry)), slices.Collect(maps.Keys(domRegistry)))
	slices.Sort(names)
	return names
}

// Validate checks an already-resolved pipeline before the per-item fetch loop,
// so a misconfigured pipe fails loudly (a feed-level error) instead of
// silently dropping every item. For each step: an empty step or an unknown
// "#"-prefixed token (incl. a stray "#default" or "#default key=val") is rejected; a
// known built-in is run once against a throwaway item to surface parameter
// errors (bad value, unknown key); external shell steps are not executed here.
func (o *Module) Validate(ctx context.Context, pipeline []string) error {
	sentinel := &RawItem{}
	for _, step := range pipeline {
		st, ok, err := o.resolveStep(step)
		if st.name == "" { // no first word at all
			return fmt.Errorf("empty pipeline step")
		}
		if !ok {
			if strings.HasPrefix(st.name, "#") {
				return fmt.Errorf("unknown built-in module %q", st.name)
			}
			continue // external shell command: not validated here
		}
		if err == nil {
			if st.dom != nil {
				// A DOM step is validated against its own empty body, the same
				// throwaway the sentinel item is for a string step.
				_, err = st.dom(ctx, st.params, sentinel, parseBodyHTML(""))
			} else {
				err = st.str(ctx, st.params, sentinel)
			}
		}
		if err != nil {
			return fmt.Errorf("%s: %w", st.name, err)
		}
	}
	return nil
}
