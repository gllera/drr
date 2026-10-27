package mod

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/internal/jsonx"
)

// TestCappedBufferLimit pins the stdout cap that defends against a runaway
// subprocess OOMing the process (shared by the module and ingest exec paths).
func TestCappedBufferLimit(t *testing.T) {
	c := &cappedBuffer{limit: 8}
	if _, err := c.Write([]byte("1234")); err != nil {
		t.Fatalf("under limit: %v", err)
	}
	if _, err := c.Write([]byte("5678")); err != nil {
		t.Fatalf("at limit: %v", err)
	}
	if _, err := c.Write([]byte("9")); err == nil {
		t.Fatal("over limit: expected error, got nil")
	}
}

func TestModuleBuiltinSanitize(t *testing.T) {

	now := time.Now()
	item := &RawItem{
		GUID:      12345,
		Title:     "Test",
		Content:   `<p>Safe</p><script>alert("xss")</script>`,
		Link:      "http://example.com",
		Published: &now,
	}

	if err := Process(context.Background(), "#sanitize", item); err != nil {
		t.Fatalf("Process: %v", err)
	}

	if item.Content == `<p>Safe</p><script>alert("xss")</script>` {
		t.Error("script tag should have been removed")
	}
	// <p>Safe</p> should remain
	if item.Content != "<p>Safe</p>" {
		t.Errorf("content = %q, want %q", item.Content, "<p>Safe</p>")
	}
}

func TestModuleBuiltinSanitizePreservesVideo(t *testing.T) {
	now := time.Now()
	item := &RawItem{
		GUID:  1,
		Title: "T",
		Content: `<p><video src="https://x/v.mp4" poster="https://x/p.jpg" controls preload="metadata" playsinline autoplay muted loop></video></p>` +
			`<video onerror="x()" src="javascript:alert(1)"></video>`,
		Link:      "http://example.com",
		Published: &now,
	}
	if err := Process(context.Background(), "#sanitize", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	for _, want := range []string{
		"<video ",
		`src="https://x/v.mp4"`,
		`poster="https://x/p.jpg"`,
		"controls",
		`preload="metadata"`,
		"playsinline",
		// GIF-style playback (srr-x rebuilds GIF tweets as muted looping
		// video): these must survive or GIFs render click-to-play.
		"autoplay",
		"muted",
		"loop",
	} {
		if !strings.Contains(item.Content, want) {
			t.Errorf("sanitized output missing %q: %q", want, item.Content)
		}
	}
	for _, banned := range []string{"onerror", "javascript:"} {
		if strings.Contains(item.Content, banned) {
			t.Errorf("sanitizer let through %q: %q", banned, item.Content)
		}
	}
}

func TestModuleBuiltinSanitizeStripsClass(t *testing.T) {

	now := time.Now()
	item := &RawItem{
		GUID:      1,
		Title:     "T",
		Content:   `<p class="x">a</p><div class="y z">b</div><span class="c">c</span>`,
		Link:      "http://example.com",
		Published: &now,
	}
	if err := Process(context.Background(), "#sanitize", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if want := `<p>a</p><div>b</div><span>c</span>`; item.Content != want {
		t.Errorf("content = %q, want %q", item.Content, want)
	}
}

func TestModuleBuiltinMinify(t *testing.T) {

	now := time.Now()
	item := &RawItem{
		GUID:      12345,
		Title:     "Test",
		Content:   "<p>  Hello   World  </p>",
		Link:      "http://example.com",
		Published: &now,
	}

	if err := Process(context.Background(), "#minify", item); err != nil {
		t.Fatalf("Process: %v", err)
	}

	// Concrete minified output: runs of whitespace collapse, leading/trailing
	// whitespace inside <p> drops, and the optional </p> close tag is omitted.
	if want := "<p>Hello World"; item.Content != want {
		t.Errorf("content = %q, want %q", item.Content, want)
	}
}

func TestModuleExternalProcessor(t *testing.T) {

	now := time.Now()
	item := &RawItem{
		GUID:      99999,
		Title:     "Original",
		Content:   "original content",
		Link:      "http://example.com",
		Published: &now,
	}

	// Use jq to modify the title field while keeping GUID intact
	err := Process(context.Background(), `jq -c '.title = "Modified"'`, item)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}

	if item.Title != "Modified" {
		t.Errorf("title = %q, want %q", item.Title, "Modified")
	}
	if item.GUID != 99999 {
		t.Errorf("GUID = %d, want 99999", item.GUID)
	}
}

func TestModuleExternalProcessorFailure(t *testing.T) {

	now := time.Now()
	item := &RawItem{
		GUID:      12345,
		Title:     "Test",
		Content:   "content",
		Link:      "http://example.com",
		Published: &now,
	}

	err := Process(context.Background(), "false", item)
	if err == nil {
		t.Error("expected error from failing command")
	}
}

func TestModuleExternalInvalidJSON(t *testing.T) {

	now := time.Now()
	item := &RawItem{
		GUID:      12345,
		Title:     "Test",
		Content:   "content",
		Link:      "http://example.com",
		Published: &now,
	}

	err := Process(context.Background(), "echo not-json", item)
	if err == nil {
		t.Error("expected error for invalid JSON output")
	}
}

func TestRegisterBuiltins(t *testing.T) {
	// Verify built-in processors are registered. String and DOM steps are one
	// namespace to every caller (Builtins, the pipeline, validation), so the
	// check is "compiles as a built-in step", not "in a particular map".
	builtins := []string{"#filter", "#sanitize", "#minify", "#readability", "#dedupmedia",
		"#unlazy", "#embed", "#enclosure", "#untrack", "#selfhost"}
	for _, name := range builtins {
		p, err := Compile([]string{name})
		if err != nil {
			t.Errorf("built-in %q does not compile: %v", name, err)
			continue
		}
		if st := p.Steps()[0]; st.str == nil && st.dom == nil {
			t.Errorf("built-in %q compiled to an external step", name)
		}
	}
	if got := Builtins(); len(got) != len(registry)+len(domRegistry) {
		t.Errorf("Builtins() = %v, want every registered name once", got)
	}
}

// A DOM-form built-in exposes exactly the same step contract as a string one:
// it resolves by name, rejects unknown parameters, and rewrites the content.
func TestDOMBuiltinDispatch(t *testing.T) {
	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: `<p><img src="a.jpg"/><img src="a.jpg"/></p>`,
		Link: "http://example.com", Published: &now}
	if err := Process(context.Background(), "#dedupmedia", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if strings.Count(item.Content, "<img") != 1 {
		t.Errorf("duplicate image not removed: %q", item.Content)
	}
}

// Built-ins that take no parameters reject any, so a stray option surfaces as
// a config error instead of being silently ignored.
func TestModuleBuiltinRejectsUnexpectedParam(t *testing.T) {
	now := time.Now()
	for _, token := range []string{"#sanitize x=1", "#minify foo=bar", "#dedupmedia foo=bar",
		"#unlazy x=1", "#embed x=1", "#enclosure x=1", "#untrack x=1"} {
		item := &RawItem{GUID: 1, Title: "T", Content: "<p>a</p>", Link: "http://example.com", Published: &now}
		if err := Process(context.Background(), token, item); err == nil {
			t.Errorf("token %q: expected unknown-parameter error", token)
		}
	}
}

// A shell command containing '=' must run verbatim through /bin/sh, not be
// mistaken for a built-in "#name key=value" token and fed to the param parser.
func TestModuleProcessSplitsNameFromParams(t *testing.T) {
	now := time.Now()

	item := &RawItem{GUID: 2, Title: "Orig", Content: "c", Link: "http://e.com", Published: &now}
	if err := Process(context.Background(), `jq -c '.title = "Shell"'`, item); err != nil {
		t.Fatalf("shell Process: %v", err)
	}
	if item.Title != "Shell" {
		t.Errorf("shell command should run verbatim, got title %q", item.Title)
	}
}

// TestRawFeedItemText pins the multi-name first-non-empty fallback ingest relies
// on for title/content/guid (feed.go rawToFeedItem): the first non-empty value
// across the named children wins, empty candidates are skipped (both within a
// name and across names), and all-empty yields "".
func TestRawFeedItemText(t *testing.T) {
	r := RawFeedItem{
		"content":     {{Txt: ""}, {Txt: "body"}}, // skip-empty WITHIN a name
		"encoded":     {{Txt: "enc"}},
		"description": {{Txt: "desc"}},
		"empty":       {{Txt: ""}},
	}
	cases := []struct {
		names []string
		want  string
	}{
		{[]string{"content", "encoded", "description"}, "body"},
		{[]string{"encoded", "description"}, "enc"},
		{[]string{"empty", "description"}, "desc"}, // all-empty name skipped, next name wins
		{[]string{"empty"}, ""},                    // only empties → ""
		{[]string{"absent"}, ""},                   // no such name → ""
		{nil, ""},
	}
	for _, c := range cases {
		if got := r.Text(c.names...); got != c.want {
			t.Errorf("Text(%v) = %q, want %q", c.names, got, c.want)
		}
	}
}

// TestModuleProcessPreservesTypedRaw pins that a shell mod's JSON round-trip
// keeps RawItem.Raw as its concrete RawFeedItem type. Without the save/restore
// in Process, json.Unmarshal would decode Raw into map[string]any and break the
// type-assert in built-ins (#enclosure/#embed) that run after a shell module.
func TestModuleProcessPreservesTypedRaw(t *testing.T) {
	now := time.Now()
	raw := RawFeedItem{"enclosure": {{Attr: map[string]string{"url": "https://x/a.jpg"}}}}
	item := &RawItem{GUID: 1, Title: "T", Content: "c", Link: "http://e.com", Published: &now, Raw: raw}
	// A `jq -c .` passthrough is a genuine JSON round-trip through /bin/sh.
	if err := Process(context.Background(), "jq -c .", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if _, ok := item.Raw.(RawFeedItem); !ok {
		t.Fatalf("Raw is %T after the shell round-trip, want RawFeedItem", item.Raw)
	}
}

func TestModuleSanitizeStripsDangerousPoster(t *testing.T) {
	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T",
		Content: `<video poster="javascript:alert(1)" src="https://x/v.mp4"></video>` +
			`<video poster="https://x/ok.jpg"></video>` +
			`<video poster="assets/ab/cd.jpg"></video>`,
		Link: "http://e.com", Published: &now}
	if err := Process(context.Background(), "#sanitize", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if strings.Contains(item.Content, "javascript:") {
		t.Errorf("dangerous poster scheme survived: %q", item.Content)
	}
	if !strings.Contains(item.Content, `poster="https://x/ok.jpg"`) {
		t.Errorf("https poster dropped: %q", item.Content)
	}
	if !strings.Contains(item.Content, `poster="assets/ab/cd.jpg"`) {
		t.Errorf("relative assets/ poster dropped: %q", item.Content)
	}
}

func TestModuleEmptyShellOutputIsNoop(t *testing.T) {
	now := time.Now()
	item := &RawItem{GUID: 7, Title: "Keep", Content: "<p>keep me</p>", Link: "http://e.com", Published: &now}
	// `true` exits 0 with empty stdout: must leave the item unchanged rather than
	// erroring on jsonx.Unmarshal("") and (per feed.go) dropping the item.
	if err := Process(context.Background(), "true", item); err != nil {
		t.Fatalf("empty stdout should be a no-op, got: %v", err)
	}
	if item.Content != "<p>keep me</p>" || item.Title != "Keep" {
		t.Errorf("no-op shell mod mutated the item: %+v", item)
	}
}

// TestModuleExternalDropSignal verifies the drop protocol: an external mod
// emitting {"drop":true} sets i.Drop=true and leaves Title/Content untouched;
// a normal transform (no "drop" field) keeps Drop=false; empty stdout (no-op)
// also keeps Drop=false.
func TestModuleExternalDropSignal(t *testing.T) {
	now := time.Now()

	// {"drop":true} sets Drop and leaves other fields intact.
	item := &RawItem{GUID: 1, Title: "Original", Content: "original content", Link: "http://e.com", Published: &now}
	if err := Process(context.Background(), `echo '{"drop":true}'`, item); err != nil {
		t.Fatalf("drop signal: Process error: %v", err)
	}
	if !item.Drop {
		t.Error("drop signal: expected i.Drop=true after {\"drop\":true}")
	}
	if item.Title != "Original" {
		t.Errorf("drop signal: Title mutated to %q, want %q", item.Title, "Original")
	}
	if item.Content != "original content" {
		t.Errorf("drop signal: Content mutated to %q, want %q", item.Content, "original content")
	}

	// A normal transform sets title but NOT Drop.
	item2 := &RawItem{GUID: 2, Title: "Orig2", Content: "c2", Link: "http://e.com", Published: &now}
	if err := Process(context.Background(), `jq -c '.title = "Modified"'`, item2); err != nil {
		t.Fatalf("normal transform: Process error: %v", err)
	}
	if item2.Drop {
		t.Error("normal transform: Drop should be false when stdout has no 'drop' field")
	}
	if item2.Title != "Modified" {
		t.Errorf("normal transform: Title = %q, want %q", item2.Title, "Modified")
	}

	// Empty stdout (no-op) must not set Drop.
	item3 := &RawItem{GUID: 3, Title: "Untouched", Content: "c3", Link: "http://e.com", Published: &now}
	if err := Process(context.Background(), "true", item3); err != nil {
		t.Fatalf("no-op: Process error: %v", err)
	}
	if item3.Drop {
		t.Error("no-op: Drop should be false on empty stdout")
	}
}

// TestRunSubprocessWaitDelayBound verifies that a shell mod which backgrounds a
// child process that holds the inherited stdout pipe open does NOT block
// RunSubprocess for the grandchild's full lifetime. Before the WaitDelay fix,
// "sleep 8 & exit 0" kept the pipe open after /bin/sh exited, so cmd.Run()
// waited ~8 s and returned err=nil — a mislabelled SUCCESS that wedged the
// fetch worker. After the fix: cmd.WaitDelay force-closes the pipe after
// cancellation, so RunSubprocess returns well under the sleep duration AND with
// a non-nil error. The test overrides subprocessWaitDelay to 200 ms so it
// completes in well under 2 s (context timeout 1 s + 200 ms drain grace).
func TestRunSubprocessWaitDelayBound(t *testing.T) {
	orig := subprocessWaitDelay
	subprocessWaitDelay = 200 * time.Millisecond
	defer func() { subprocessWaitDelay = orig }()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	pidFile := filepath.Join(t.TempDir(), "pid")
	start := time.Now()
	// /bin/sh exits immediately; the background sleep inherits stdout and keeps
	// the pipe open — without WaitDelay cmd.Run() blocks for 8 s with err=nil.
	_, err := RunSubprocess(ctx, "sleep 8 & echo $! > "+pidFile+"; exit 0", nil, "", nil)
	elapsed := time.Since(start)

	if elapsed >= 2*time.Second {
		t.Errorf("RunSubprocess took %v; want < 2s (background grandchild wedged the wait)", elapsed)
	}
	if err == nil {
		t.Error("RunSubprocess returned nil error; want non-nil (WaitDelay/timeout)")
	}
	assertGroupGone(t, pidFile)
}

// Compile checks every built-in's parameters and runs nothing (D125); its
// error texts are the ones its callers wrap.
func TestCompile(t *testing.T) {
	p, err := Compile([]string{"#sanitize", "#readability timeout=5s", "jq ."})
	if err != nil {
		t.Fatalf("valid pipeline rejected: %v", err)
	}
	if got := len(p.Steps()); got != 3 {
		t.Errorf("compiled %d steps, want 3", got)
	}
	if st := p.Steps()[2]; st.Token() != "jq ." || st.str != nil || st.dom != nil {
		t.Errorf("the shell step compiled to %+v, want an external step running its token", st)
	}
	// The error texts the callers wrap (Feed.Fetch's "invalid pipeline %v: %w").
	for _, tc := range []struct {
		pipe []string
		want string
	}{
		{[]string{"#sanitise"}, `unknown built-in module "#sanitise"`},                                   // typo'd built-in
		{[]string{"#readability timeout=nope"}, `#readability: parameter timeout="nope": time: invalid`}, // bad param value
		{[]string{"#sanitize x=1"}, `#sanitize: unknown parameter "x"`},                                  // unknown param
		{[]string{"#default"}, `unknown built-in module "#default"`},                                     // a leftover #default is invalid
		{[]string{"#default key=val"}, `unknown built-in module "#default"`},
		{[]string{"jq .", ""}, "empty pipeline step"}, // empty step
		{[]string{"#minify	x"}, `#minify: malformed parameter "x", want key=value`},
		{[]string{`#readability ua="open`}, `#readability: unterminated quote in parameters`},
	} {
		_, err := Compile(tc.pipe)
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("Compile(%q) = %v, want %q", tc.pipe, err, tc.want)
		}
	}
	if p, err := Compile(nil); err != nil || len(p.Steps()) != 0 {
		t.Errorf("Compile(nil) = %v, %v; want an empty pipeline", p, err)
	}
	if steps := (*Pipeline)(nil).Steps(); steps != nil {
		t.Errorf("a nil Pipeline has steps: %v", steps)
	}
}

// Every built-in rejects a bad parameter when the pipe is compiled, before any
// item exists (D125): a config error is loud and up front, attributed to its
// step, never a per-item drop. The table must name every built-in.
func TestCompileRejectsBadParamsPerBuiltin(t *testing.T) {
	bad := map[string][]string{
		"#dedupmedia": {"x=1"},
		"#embed":      {"x=1"},
		"#enclosure":  {"x=1"},
		"#filter": {"unknown=x", "drop_title=x", "keep_title=/x/z", "drop_content=/[/", "keep_content=//",
			"min_words=-1", "keep_lang=xx", "keep_title=/x/ keep_lang=xx",
			"drop_link=x", "keep_link=/[/", "drop_link=//", "keep_link=/x/g"},
		"#minify":      {"foo=bar"},
		"#ai":          {"x=1", "name=", "name=a extra=1"},
		"#readability": {"timeout=nope", "timeout=0s", "maxbody=-1", "maxbody=8XB", "ua=", "selector=[", "timout=30s"},
		"#sanitize":    {"x=1"},
		"#strip":       {"x=1", "select=", "select=p[", "block=/(/", "block=x", "select=p foo=1", "select=p max=0", "select=p max=101", "select=p max=x", "select=p max=35%", "select=p max=2.5", "max=30"},
		"#selfhost":    {"timeout=-1s", "maxbody=lots", "maxbody=0", "x=1"},
		"#unlazy":      {"x=1"},
		"#untrack":     {"x=1"},
	}
	for _, name := range Builtins() {
		params, ok := bad[name]
		if !ok {
			t.Errorf("no bad-parameter case for %s", name)
			continue
		}
		for _, param := range params {
			token := name + " " + param
			_, err := Compile([]string{"#sanitize", token})
			if err == nil {
				t.Errorf("Compile accepted %q", token)
				continue
			}
			if !strings.HasPrefix(err.Error(), name+": ") {
				t.Errorf("Compile(%q) = %v, want the error attributed to %s", token, err, name)
			}
		}
	}
}

// Compile parses a step's parameters once and runs no step body; the compiled
// step then runs per item without parsing anything again (D125). Config
// validation used to run each built-in on a sentinel item, and each step
// re-parsed its params per item.
func TestCompileParsesOnceAndRunsNothing(t *testing.T) {
	var compiles, runs int
	var got Params
	registerStep(t, "#count", func(p Params) (Processor, error) {
		compiles++
		got = p
		return func(context.Context, *RawItem) error {
			runs++
			return nil
		}, nil
	})
	p, err := Compile([]string{`#count a=1 b="two words"`})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if compiles != 1 || runs != 0 {
		t.Fatalf("after Compile: compiles=%d runs=%d, want 1 and 0", compiles, runs)
	}
	if want := (Params{"a": "1", "b": "two words"}); !maps.Equal(got, want) {
		t.Errorf("params = %v, want %v", got, want)
	}
	for range 3 {
		s := NewSession(&RawItem{Content: "<p>x</p>"})
		if err := s.Process(context.Background(), p.Steps()[0]); err != nil {
			t.Fatalf("Process: %v", err)
		}
		s.Close()
	}
	if compiles != 1 || runs != 3 {
		t.Errorf("after 3 items: compiles=%d runs=%d, want 1 and 3", compiles, runs)
	}
}

// A built-in's name is taken once, across both forms (D125): a second
// registration would shadow the first, which is a programming error at init
// time.
func TestRegisterRefusesATakenName(t *testing.T) {
	for _, tc := range []struct {
		name string
		reg  func()
	}{
		{"string over string", func() {
			Register("sanitize", func(Params) (Processor, error) { return nil, nil })
		}},
		{"DOM over string", func() {
			RegisterDOM("#minify", func(Params) (DOMProcessor, error) { return nil, nil })
		}},
		{"string over DOM", func() {
			Register("#unlazy", func(Params) (Processor, error) { return nil, nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil {
					t.Error("registration did not panic")
				}
			}()
			tc.reg()
		})
	}
}

// The built-ins whose output is remote markup, which main's sanitizer-gap
// check asks about (D115), are #readability and #ai (D140), and no other.
func TestRemoteMarkupBuiltins(t *testing.T) {
	if got, want := slices.Sorted(maps.Keys(remoteMarkup)), []string{"#ai", "#readability"}; !slices.Equal(got, want) {
		t.Fatalf("remote-markup built-ins = %v, want %v", got, want)
	}
	for _, name := range []string{"#ai", "#readability"} {
		if registry[name] == nil || !RemoteMarkup(name) {
			t.Errorf("%s: not a registered remote-markup built-in", name)
		}
	}
	if RemoteMarkup("#sanitize") || RemoteMarkup("#minify") || RemoteMarkup("ai") {
		t.Error("RemoteMarkup holds a built-in it should not")
	}
}

// One compiled pipeline runs on many goroutines at once: its steps keep no
// state between items, so there is no per-worker copy to pool (D125). The
// race build is what checks it.
func TestCompiledPipelineIsSafeForConcurrentUse(t *testing.T) {
	p, err := Compile([]string{"#enclosure", "#unlazy", "#untrack", "#dedupmedia", "#embed",
		"#filter drop_title=/zzz/ keep_lang=en,es min_words=1", "#sanitize", "#minify"})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	const content = `<p>Some words here <img src="https://example.com/a.jpg?utm_source=x">` +
		`<img data-src="https://example.com/a.jpg"></p>`
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				i := &RawItem{Title: "T", Content: content, Lang: "en"}
				s := NewSession(i)
				for _, st := range p.Steps() {
					if err := s.Process(context.Background(), st); err != nil {
						t.Errorf("%s: %v", st.Token(), err)
						return
					}
				}
				s.Close()
				if i.Drop || strings.Count(i.Content, "<img") != 1 {
					t.Errorf("drop=%v content=%q", i.Drop, i.Content)
					return
				}
			}
		})
	}
	wg.Wait()
}

// TestTailBufferKeepsRecentBytes pins the never-failing stderr capture: writes
// beyond the limit drop the OLDEST bytes (error text clusters at the end).
func TestTailBufferKeepsRecentBytes(t *testing.T) {
	b := &tailBuffer{limit: 8}
	for _, s := range []string{"aaaa", "bbbb", "cccc"} {
		if _, err := b.Write([]byte(s)); err != nil {
			t.Fatalf("Write(%q): %v", s, err)
		}
	}
	if got := string(b.buf); got != "bbbbcccc" {
		t.Errorf("buf = %q; want most recent 8 bytes %q", got, "bbbbcccc")
	}
}

// TestTailBufferKeepsLastEightLines pins the stderrTailLines cap: writing more
// than 8 non-blank lines keeps only the last 8, in order (error text clusters at
// the end; earlier lines are usually progress spam).
func TestTailBufferKeepsLastEightLines(t *testing.T) {
	b := &tailBuffer{limit: stderrTailBytes}
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(b, "L%02d\n", i)
	}
	got := strings.Split(b.Tail(), "; ")
	if len(got) != stderrTailLines {
		t.Fatalf("Tail() has %d lines %q; want %d", len(got), got, stderrTailLines)
	}
	// Only the last 8 (L05..L12) survive, in order.
	for i, seg := range got {
		if want := fmt.Sprintf("L%02d", i+5); seg != want {
			t.Errorf("Tail() line %d = %q, want %q", i, seg, want)
		}
	}
}

// TestTailBufferTailRendering pins the error-message rendering: CR progress
// rewrites break lines, blanks drop, and only the trailing lines survive.
func TestTailBufferTailRendering(t *testing.T) {
	b := &tailBuffer{limit: stderrTailBytes}
	b.Write([]byte("progress 10%\rprogress 50%\rprogress 90%\n\n  error: bad input  \nexiting\n"))
	got := b.Tail()
	if !strings.Contains(got, "error: bad input") || !strings.Contains(got, "exiting") {
		t.Errorf("Tail() = %q; want the trailing error lines", got)
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Errorf("Tail() = %q; want a single line", got)
	}
}

// TestRunCommandTimeoutStderrNotLeaked is the regression test for the asset
// stderr leak: a chatty asset command (a transcoder narrating progress) must
// not write to the process stderr; on success the capture is discarded.
func TestRunCommandTimeoutStderrNotLeaked(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	out, runErr := RunCommandTimeout(context.Background(), time.Minute, "/bin/sh", "-c", "echo noisy progress >&2; printf result")
	os.Stderr = saved
	w.Close()

	if runErr != nil {
		t.Fatalf("RunCommandTimeout: %v", runErr)
	}
	if string(out) != "result" {
		t.Errorf("stdout = %q; want %q", out, "result")
	}
	leaked, _ := io.ReadAll(r)
	r.Close()
	if len(leaked) != 0 {
		t.Errorf("stderr leaked to os.Stderr: %q", leaked)
	}
}

// TestRunCommandTimeoutStderrInFailure verifies a failing asset command's
// stderr tail rides the returned error so the caller's warn line carries the
// diagnostic.
func TestRunCommandTimeoutStderrInFailure(t *testing.T) {
	_, err := RunCommandTimeout(context.Background(), time.Minute, "/bin/sh", "-c", "printf 'p1\rp2\r' >&2; echo 'error: kaput' >&2; exit 3")
	if err == nil {
		t.Fatal("expected error from exit 3")
	}
	if !strings.Contains(err.Error(), "error: kaput") {
		t.Errorf("err = %q; want it to carry the stderr tail", err)
	}
}

// TestRunSubprocessStderrStillPassesThrough pins the OTHER side of the
// contract: external ingest/mod commands keep stderr passthrough (their
// documented log channel) — only the asset path captures.
func TestRunSubprocessStderrStillPassesThrough(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	_, runErr := RunSubprocess(context.Background(), "echo mod log >&2", nil, "", nil)
	os.Stderr = saved
	w.Close()

	if runErr != nil {
		t.Fatalf("RunSubprocess: %v", runErr)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if !strings.Contains(string(got), "mod log") {
		t.Errorf("stderr passthrough broken: captured %q", got)
	}
}

// TestRunCommandTimeoutUnlimited exercises the timeout<=0 branch: no deadline is
// added (the asset-process default), so the command runs to completion under the
// caller's context alone.
func TestRunCommandTimeoutUnlimited(t *testing.T) {
	out, err := RunCommandTimeout(context.Background(), 0, "printf", "x")
	if err != nil {
		t.Fatalf("RunCommandTimeout(timeout=0): %v", err)
	}
	if string(out) != "x" {
		t.Errorf("stdout = %q, want %q", out, "x")
	}
}

// TestModuleExternalAssetDir pins the asset-dir contract for external pipe
// steps: with a cache dir stamped on the context (the fetch path) the
// subprocess gets SRR_ASSET_DIR pointing at it; without one (preview) the
// variable is absent. The working directory is INHERITED either way — moving
// it would break any mod invoked by a relative path, and since a mod exec
// failure only drops the item with a warning (feed.go) whose GUID is already
// in the dedup boundary, that break would silently lose articles for good.
func TestModuleExternalAssetDir(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	step := `jq -c --arg p "$(pwd)" '.title = (env.SRR_ASSET_DIR // "unset") + "|" + $p'`

	assertPwdInherited := func(t *testing.T, got string) {
		t.Helper()
		want, err := filepath.EvalSymlinks(cwd)
		if err != nil {
			t.Fatal(err)
		}
		if real, _ := filepath.EvalSymlinks(got); real != want {
			t.Errorf("cwd = %q, want the inherited %q", got, cwd)
		}
	}

	item := &RawItem{GUID: 7, Title: "x"}
	if err := Process(WithCacheDir(context.Background(), dir), step, item); err != nil {
		t.Fatalf("Process with cache dir: %v", err)
	}
	gotDir, gotPwd, ok := strings.Cut(item.Title, "|")
	if !ok {
		t.Fatalf("unexpected title %q", item.Title)
	}
	if gotDir != dir {
		t.Errorf("SRR_ASSET_DIR = %q, want %q", gotDir, dir)
	}
	assertPwdInherited(t, gotPwd)

	item = &RawItem{GUID: 7, Title: "x"}
	if err := Process(context.Background(), step, item); err != nil {
		t.Fatalf("Process without cache dir: %v", err)
	}
	gotDir, gotPwd, ok = strings.Cut(item.Title, "|")
	if !ok {
		t.Fatalf("unexpected title %q", item.Title)
	}
	if gotDir != "unset" {
		t.Errorf("SRR_ASSET_DIR without cache dir = %q, want unset", gotDir)
	}
	assertPwdInherited(t, gotPwd)
}

// TestModuleExternalRelativePathRuns is the regression guard for the cwd
// contract above: a mod invoked by a path relative to drr's own working
// directory must still execute on the fetch path (cache dir present).
func TestModuleExternalRelativePathRuns(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mod.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\njq -c '.title = \"ran\"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Run from a directory the script is relative to, exactly as a service
	// unit's WorkingDirectory would be.
	t.Chdir(dir)

	item := &RawItem{GUID: 1, Title: "x"}
	if err := Process(WithCacheDir(context.Background(), t.TempDir()), "./mod.sh", item); err != nil {
		t.Fatalf("relative-path mod failed on the fetch path: %v", err)
	}
	if item.Title != "ran" {
		t.Errorf("Title = %q, want %q", item.Title, "ran")
	}
}

// TestRawItemLangWire: lang rides the external-mod JSON wire like drop —
// readable and settable by shell mods/ingest strategies — and is omitted
// when empty. The stored article keeps it as engine.ArticleData's "g".
func TestRawItemLangWire(t *testing.T) {
	b, err := jsonx.Marshal(&RawItem{GUID: 1, Lang: "en"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(b), `"lang":"en"`) {
		t.Errorf("marshal = %s, want a \"lang\":\"en\" field", b)
	}
	empty, err := jsonx.Marshal(&RawItem{GUID: 1})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(empty), "lang") {
		t.Errorf("marshal of empty Lang = %s, want lang omitted", empty)
	}
	var i RawItem
	if err := jsonx.Unmarshal([]byte(`{"lang":"de"}`), &i); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if i.Lang != "de" {
		t.Errorf("unmarshal Lang = %q, want \"de\"", i.Lang)
	}
}

// TestRunSubprocessErrorCarriesLastStderrLine: a failing command's error names
// the LAST non-empty stderr line (one line only: a traceback could echo a
// secret), while the journal copy of stderr stays byte-identical (D106).
func TestRunSubprocessErrorCarriesLastStderrLine(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	_, runErr := RunSubprocess(context.Background(), "echo first >&2; echo 'HTTP 410 Gone' >&2; echo >&2; exit 1", nil, "", nil)
	os.Stderr = saved
	w.Close()
	got, _ := io.ReadAll(r)
	r.Close()

	if runErr == nil {
		t.Fatal("want an error")
	}
	if want := "exit status 1; stderr: HTTP 410 Gone"; runErr.Error() != want {
		t.Errorf("error = %q, want %q", runErr, want)
	}
	if want := "first\nHTTP 410 Gone\n\n"; string(got) != want {
		t.Errorf("journal stderr = %q, want %q", got, want)
	}
}

func TestRunSubprocessStderrReasonCapped(t *testing.T) {
	null, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer null.Close()
	saved := os.Stderr
	os.Stderr = null
	_, err := RunSubprocess(context.Background(), "head -c 2000 /dev/zero | tr '\\0' x >&2; exit 1", nil, "", nil)
	os.Stderr = saved
	if err == nil {
		t.Fatal("want an error")
	}
	if n := len(err.Error()); n > len("exit status 1; stderr: ")+stderrReasonBytes+len("…") {
		t.Errorf("error is %d bytes, not capped", n)
	}
}

func TestRunSubprocessNoStderrNoSuffix(t *testing.T) {
	_, err := RunSubprocess(context.Background(), "exit 3", nil, "", nil)
	if err == nil || err.Error() != "exit status 3" {
		t.Errorf("error = %v, want plain exit status 3", err)
	}
}
