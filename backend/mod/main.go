package mod

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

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
			l = TruncBytes(l, stderrReasonBytes) + "…"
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

// StderrSep joins a failed command's error to the tail of its stderr. A
// recording cuts an error's text at it, since stderr is never recorded
// (D176).
const StderrSep = "; stderr: "

// RunSubprocessJSON is RunSubprocess with in JSON-encoded (HTML left
// unescaped) as the command's stdin: the stdin half of the external-command
// wire protocol, owned here so external pipe steps (runExternal) and external
// ingest strategies (ingest.Fetch) cannot drift in how they frame it. Empty
// output, error wrapping and decoding stay with each caller.
func RunSubprocessJSON(ctx context.Context, args string, env []string, dir string, in any) ([]byte, error) {
	buf, err := encodeStdin(in)
	if err != nil {
		return nil, err
	}
	return RunSubprocess(ctx, args, env, dir, buf)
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
	cmd.Env = baseEnv() // no secret scope reaches it (D232)
	tail := &tailBuffer{limit: stderrTailBytes}
	cmd.Stderr = tail
	out, err := runBounded(cmd)
	chargeCPU(ctx, cmd.ProcessState)
	if err != nil {
		if t := tail.Tail(); t != "" {
			return nil, fmt.Errorf("%w%s%s", err, StderrSep, t)
		}
		return nil, err
	}
	return out, nil
}

// runBounded is the shared hardened exec core: stdout captured into a
// maxSubprocessOutput-capped buffer, stderr passed through (its last line tailed
// into a failure's error) unless the caller already set one (RunCommandTimeout
// captures it), WaitDelay set so a backgrounded grandchild can't hold the stdout
// pipe open past the deadline, and the command's whole process GROUP killed on
// cancellation (setProcessGroup) and again once it exits (killProcessGroup), so
// no child outlives the call. The caller MUST build cmd via exec.CommandContext —
// os/exec rejects a Cancel hook on a context-less Cmd at Start — and sets any
// stdin/env/dir.
func runBounded(cmd *exec.Cmd) ([]byte, error) {
	out := &cappedBuffer{limit: maxSubprocessOutput}
	cmd.Stdout = out
	var tail *tailBuffer
	var stderrW *os.File
	join := func() {}
	if cmd.Stderr == nil {
		// The journal copy stays byte-identical; the tail only feeds the
		// failure reason (D106).
		tail = &tailBuffer{limit: stderrTailBytes}
		var err error
		if stderrW, join, err = stderrPipe(io.MultiWriter(os.Stderr, tail)); err != nil {
			return nil, err
		}
		cmd.Stderr = stderrW
	}
	cmd.WaitDelay = subprocessWaitDelay
	setProcessGroup(cmd)
	err := cmd.Start()
	if stderrW != nil {
		// The child holds its own copy; ours would keep the copy from ever
		// reaching EOF.
		_ = stderrW.Close()
	}
	if err == nil {
		err = cmd.Wait()
		// Cancel's group kill only fires when the context is done before the
		// leader exits; sweep the group after every run so a `foo & exit 0`
		// grandchild cannot outlive the call (D105). That also closes the
		// stderr pipe for the copy below.
		killProcessGroup(cmd)
	}
	join()
	if err != nil {
		if tail != nil {
			if l := tail.LastLine(); l != "" {
				return nil, fmt.Errorf("%w%s%s", err, StderrSep, l)
			}
		}
		return nil, err
	}
	return out.buf.Bytes(), nil
}

// stderrPipe gives a command an *os.File stderr whose read end drr copies to
// dst on its own goroutine. A Stderr that is not a file would make os/exec copy
// it and Wait for that pipe to close, so an exit-0 command whose background
// child keeps only stderr (`helper >/dev/null &`) would stall the call until
// WaitDelay and then fail it. join waits for the copy to reach EOF, which the
// group kill brings at once, and gives up after subprocessWaitDelay on a child
// that left the group (setsid): its copy then runs on, unread, until it exits.
// dst must be safe for that late write (tailBuffer locks).
func stderrPipe(dst io.Writer) (w *os.File, join func(), err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(dst, r)
		_ = r.Close()
	}()
	return w, func() {
		t := time.NewTimer(subprocessWaitDelay)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		}
	}, nil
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
	// Notes are why steps fell back on this item (D172, see Note). Hidden
	// from the wire like RawField.NS: an external step neither sees nor returns
	// them, so runExternal's round trip (Unmarshal into the same item) leaves
	// them untouched.
	Notes []Note `json:"-"`
	// Stripped is the HTML of the StripKeepMax removals of #strip with the
	// most words, in document order (D174), which replay lists: each without
	// inline SVG, scripts, styles and attributes but href and alt, cut to
	// StripKeepBytes (keepRemoved). Filled only under a Tape, since nothing
	// else reads it (the recorder saves none). Hidden from the wire like
	// Notes. A held strip and a removal of no words leave it nil.
	Stripped []string `json:"-"`
	// DedupKey is the dedup key of the #ai card the item holds (D184,
	// aitx's Transform.dedupKey), nil without one: the feed's write session
	// stores it with the article and marks a copy of another feed's recent
	// deal read (not a repost of its own feed's). Hidden from the wire like
	// Notes, so no external step can forge or drop it.
	DedupKey *int64 `json:"-"`
	// Tier is the relevance tier the item is stored with (D189),
	// nil: unscored. Only a built-in source sets it (the digest edition,
	// which is must by rule); hidden from the wire like Notes, so no
	// external step can set or see it.
	Tier *int `json:"-"`
	// Held says a step held the item back for the next fetch (D186,
	// Holder): its pipe stops at that step and the fetch leaves it out whole.
	// Set only by a built-in under a Holder; hidden from the wire like Notes,
	// so no external step sets or sees it.
	Held bool `json:"-"`
	// Markers are the "#"-upload markers of Content that a producer handed
	// the asset dir wrote, the only ones the upload step honours
	// (D201, see Markers). Hidden from the wire like Notes, so no
	// external step can forge or drop them: runExternal adds the ones a step
	// wrote itself.
	Markers Markers `json:"-"`
}

// RawField is one element of a parsed feed entry: text content, attributes,
// and any nested children. JSON keys are short ("@", "$", "+") so external
// shell modules see a compact form.
type RawField struct {
	Txt  string            `json:"@,omitempty"`
	Attr map[string]string `json:"$,omitempty"`
	Chld RawFeedItem       `json:"+,omitempty"`
	// NS is the element's namespace as encoding/xml resolved it: the declared
	// URI, the bare prefix of an undeclared one, "" for none. RawFeedItem keys
	// by local name, so NS is what tells <title> from <media:title>
	// (D195). Not on the wire: an external step keeps the compact
	// form, and runExternal restores the typed Raw after it.
	NS string `json:"-"`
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

// Processor is a compiled built-in pipeline step, the string form: it reads and
// rewrites the item. Its parameters were parsed and checked when the pipe was
// compiled (Compile), so it keeps no state between items and is safe for
// concurrent use (D125).
type Processor func(context.Context, *RawItem) error

// registry holds each string-form built-in's compile function by "#name";
// domRegistry (session.go) holds the DOM form's. The two are one namespace.
var registry = map[string]func(Params) (Processor, error){}

// Register registers a built-in processor available as "#name". compile turns
// one pipeline token's parameters into the step, once per Compile, and rejects
// a bad one there: a configuration error, never a per-item one (D125).
func Register(name string, compile func(Params) (Processor, error)) {
	registry[register(name)] = compile
}

// remoteMarkup holds the built-ins, by "#name", that RegisterRemoteMarkup
// registered.
var remoteMarkup = map[string]bool{}

// RegisterRemoteMarkup is Register for a built-in whose output replaces the
// item's content with markup from outside the feed, which only a later
// #sanitize clamps: #readability's page, fetched from the network, and #ai's
// card, built from the post and the model's words (D140). main's
// sanitizer-gap check (D115) asks RemoteMarkup.
func RegisterRemoteMarkup(name string, compile func(Params) (Processor, error)) {
	name = register(name)
	registry[name] = compile
	remoteMarkup[name] = true
}

// RemoteMarkup reports whether name ("#readability") is a built-in
// RegisterRemoteMarkup registered.
func RemoteMarkup(name string) bool { return remoteMarkup[name] }

// register is the "#name" both registries key by, refusing a name either
// already holds: Compile looks the DOM form up first, so a name in both would
// silently shadow the string step. That is a programming error at init time;
// say so loudly.
func register(name string) string {
	if !strings.HasPrefix(name, "#") {
		name = "#" + name
	}
	_, str := registry[name]
	_, dom := domRegistry[name]
	if str || dom {
		panic("mod: built-in " + name + " registered twice")
	}
	return name
}

// Pipeline is a compiled pipe (Compile): each step resolved once, a built-in's
// parameters parsed and checked once. It holds only immutable values, so one
// Pipeline runs any number of items, on any number of goroutines. A nil
// *Pipeline has no steps.
type Pipeline struct {
	steps []*Step
}

// Step is one compiled pipeline step: a built-in in one of its two forms, or,
// with neither set, an external shell command (runExternal).
type Step struct {
	token string
	str   Processor
	dom   DOMProcessor
}

// Token is the step as the pipe spells it, for the caller's error messages.
func (st *Step) Token() string { return st.token }

// Steps returns the pipeline's steps in order.
func (p *Pipeline) Steps() []*Step {
	if p == nil {
		return nil
	}
	return p.steps
}

// Compile resolves an already-expanded pipe (#default is the caller's) into a
// Pipeline, once per fetch, so a misconfigured pipe fails loudly as a
// feed-level error instead of silently dropping every item. An empty step and
// an unknown "#"-prefixed token (incl. a stray "#default" or "#default
// key=val") are rejected, and a built-in's parameter errors (bad value,
// unknown key) are its compile function's, attributed to the step by name. A
// second #strip is refused too (D174): one step's guard must see every
// removal of the article at once.
// Nothing runs: an external shell step is neither executed nor checked here.
func Compile(pipe []string) (*Pipeline, error) {
	p := &Pipeline{steps: make([]*Step, 0, len(pipe))}
	strips := 0
	for _, token := range pipe {
		if StepName(token) == StripStep {
			if strips++; strips > 1 {
				return nil, ErrOneStrip
			}
		}
		st, err := compileStep(token)
		if err != nil {
			return nil, err
		}
		p.steps = append(p.steps, st)
	}
	return p, nil
}

// StripStep is #strip's step name (StepName).
const StripStep = "#strip"

// ErrOneStrip refuses a pipe with a second #strip (D174): the guard sees
// every removal of the article at once. Compile returns it at every fetch;
// the main package wraps it where a pipe is written.
var ErrOneStrip = errors.New("a pipe holds at most one #strip")

// StripCount is the number of #strip steps in pipe.
func StripCount(pipe []string) int {
	n := 0
	for _, s := range pipe {
		if StepName(s) == StripStep {
			n++
		}
	}
	return n
}

// compileStep compiles one token. A built-in token is "#name [key=value ...]":
// the first whitespace field names the step, the rest are its parameters
// (quote-aware split, so a value may carry spaces; see splitParamFields).
// Anything else, incl. a shell command whose first word merely contains spaces
// or "=", is an external step with the original token as its command, which is
// why the parameters are parsed only once a built-in name matched.
func compileStep(token string) (*Step, error) {
	trimmed := strings.TrimSpace(token)
	name := StepName(trimmed)
	if name == "" {
		return nil, errors.New("empty pipeline step")
	}
	st := &Step{token: token}
	dom, isDOM := domRegistry[name]
	str, isStr := registry[name]
	if !isDOM && !isStr {
		if strings.HasPrefix(name, "#") {
			return nil, fmt.Errorf("unknown built-in module %q", name)
		}
		return st, nil
	}
	params, err := parseParams(trimmed[len(name):])
	if err == nil {
		if isDOM {
			st.dom, err = dom(params)
		} else {
			st.str, err = str(params)
		}
	}
	if err == nil && st.dom == nil && st.str == nil {
		err = errors.New("compiled to no step") // would run as a shell command
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return st, nil
}

// Process runs one pipeline token against an item, standalone: the token is
// compiled and run as a one-token content session (see session.go), so a
// DOM-capable built-in parses and re-renders exactly as it did when it owned
// the round-trip itself. A PIPELINE runs through Compile and NewSession
// instead, which is what shares one parse across a run of DOM steps.
func Process(ctx context.Context, token string, i *RawItem) error {
	p, err := Compile([]string{token})
	if err != nil {
		return err
	}
	s := NewSession(i)
	defer s.Close()
	return s.Process(ctx, p.steps[0])
}

// runExternal runs a pipeline step that is not a built-in as a shell command,
// piping the item through it as JSON.
func runExternal(ctx context.Context, args string, i *RawItem) error {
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
	// Compile never executes external steps and preview would keep the old
	// cwd, so that breakage would be invisible until articles went missing.
	// The item is encoded once: those bytes are what a recording is keyed by
	// (D176) and what the command reads.
	stdin, err := encodeStdin(i)
	if err != nil {
		return err
	}
	// The bytes the step reads, kept for adoptStepMarkers: draining the
	// buffer moves its offset, not its bytes.
	given := stdin.Bytes()
	var out []byte
	if tape := TapeFrom(ctx); tape != nil {
		// A replay never runs a command: the recorded stdout for this token
		// and this exact stdin, or the item's replay ends.
		rec, ok := tape.Shell(args, sha256.Sum256(stdin.Bytes()))
		if !ok {
			what := "shell step " + args
			tape.Missing(what)
			return NotRecorded(what)
		}
		out = rec
	} else {
		env := SubprocessEnv(ctx)
		if dir := cacheDirFromContext(ctx); dir != "" {
			env = append(env, "SRR_ASSET_DIR="+dir)
		}
		r := RecorderFrom(ctx)
		var in [32]byte
		if r != nil {
			in = sha256.Sum256(stdin.Bytes()) // before the command drains stdin
		}
		if out, err = RunSubprocess(ctx, args, env, "", stdin); err != nil {
			return err
		}
		if r != nil {
			r.Shell(args, in, out)
		}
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
	in, saved := i.Content, i.Raw
	if err := jsonx.Unmarshal(out, i); err != nil {
		return err
	}
	i.Raw = saved
	// A step handed SRR_ASSET_DIR owns the markers it wrote, never the ones
	// it was given (D201).
	if cacheDirFromContext(ctx) != "" {
		adoptStepMarkers(i, in, given)
	}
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
