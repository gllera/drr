package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// `drr store edit` (D204; the config editor design's "Part 1"):
// the whole configuration opened in a real editor subprocess (a sh script as
// $EDITOR that rewrites the file), the change list confirmed through the
// answers seam, and the store read back. stdinIsTerminal and editAnswers are
// the two seams: the standard library has no pty, so no real condition makes
// a test's stdin a terminal.

// runStoreEdit runs cmd with stdin taken for a terminal and answers as the
// operator's, one line each, and returns what it printed less the line
// naming the edit's file, which it checks is there at most once
// (pathLine; TestStoreEditBaseBesideTheFile pins where).
func runStoreEdit(t *testing.T, cmd *StoreEditCmd, answers io.Reader) (string, error) {
	t.Helper()
	out, err := runStoreEditRaw(t, cmd, answers)
	if n := len(pathLine.FindAllString(out, -1)); n > 1 {
		t.Errorf("the edit's file is named %d times:\n%s", n, out)
	}
	return pathLine.ReplaceAllString(out, ""), err
}

// runStoreEditRaw is runStoreEdit with all it printed.
func runStoreEditRaw(t *testing.T, cmd *StoreEditCmd, answers io.Reader) (string, error) {
	t.Helper()
	setStdinTerminal(t, true)
	prev := editAnswers
	editAnswers = answers
	t.Cleanup(func() { editAnswers = prev })
	out := captureCmdStdout(t)
	err := cmd.Run()
	return out.String(), err
}

// pathLine is the line naming the edit's file before the first question.
var pathLine = regexp.MustCompile(`drr store edit: editing (.+) \(resume with drr store edit --resume (.+)\)\n`)

func setStdinTerminal(t *testing.T, is bool) {
	t.Helper()
	prev := stdinIsTerminal
	stdinIsTerminal = func() bool { return is }
	t.Cleanup(func() { stdinIsTerminal = prev })
}

// useEditor makes body, a sh script given the file as $1, the editor. It
// also points TMPDIR at a directory of the test's own (writeEditorScript),
// which it returns: where the edit's file goes.
func useEditor(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("EDITOR", writeEditorScript(t, body))
	t.Setenv("VISUAL", "")
	return os.TempDir()
}

// roundEditor makes an editor whose n-th run (from 1) first copies its
// input to <dir>/in<n> and then runs rounds[n-1] (nothing past the last),
// and returns dir.
func roundEditor(t *testing.T, rounds ...string) (tmp, dir string) {
	t.Helper()
	dir = t.TempDir()
	var b strings.Builder
	fmt.Fprintf(&b, "d='%s'\nn=$(( $(cat \"$d/n\" 2>/dev/null || echo 0) + 1 ))\necho \"$n\" > \"$d/n\"\ncp \"$1\" \"$d/in$n\"\ncase $n in\n", dir)
	for i, r := range rounds {
		fmt.Fprintf(&b, "%d) %s ;;\n", i+1, r)
	}
	b.WriteString("esac")
	return useEditor(t, b.String()), dir
}

// sedIn is a script line that edits $1 in place with a sed expression,
// through cat so the file keeps its inode and its mode, as an editor does.
func sedIn(expr string) string {
	return `sed '` + expr + `' "$1" > "$1.x" && cat "$1.x" > "$1" && rm -f "$1.x"`
}

// retagAlpha gives the fixture's feed 0, Alpha & Co, the tag world.
var retagAlpha = sedIn(`s/^    tag: news$/    tag: world/`)

// editFiles is the edit files in dir (not their bases).
func editFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "drr-config-*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// keptFile is the one edit file in dir.
func keptFile(t *testing.T, dir string) string {
	t.Helper()
	files := editFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("edit files in %s: %v, want one", dir, files)
	}
	return files[0]
}

func wantNoEditFiles(t *testing.T, dir string) {
	t.Helper()
	if files, _ := filepath.Glob(filepath.Join(dir, "drr-config-*")); len(files) > 0 {
		t.Errorf("edit files left: %v", files)
	}
}

func wantMode0600(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("%s has mode %v, want 0600", path, fi.Mode().Perm())
	}
}

// storeStamp is what "nothing was written" is judged by: the store's
// document, its gen and the tree's version.
type storeStamp struct {
	doc      string
	gen, ctv int64
}

func stampOf(t *testing.T) storeStamp {
	t.Helper()
	doc := storeDoc(t)
	gen, ctv := treeStamp(t)
	return storeStamp{docJSON(t, &doc), gen, ctv}
}

func wantUnwritten(t *testing.T, before storeStamp) {
	t.Helper()
	if after := stampOf(t); after != before {
		t.Errorf("the store was written:\n%+v\nwant\n%+v", after, before)
	}
}

// readFile is path's text.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Opening and saving without an edit lists nothing, writes nothing and
// leaves no file.
func TestStoreEditNoChange(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, ":")
	before := stampOf(t)
	out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if out != "drr store edit: no changes\n" {
		t.Errorf("output %q, want no changes", out)
	}
	wantUnwritten(t, before)
	wantNoEditFiles(t, tmp)
}

// An editor that saves CRLF line endings, a byte-order mark
// and no final line break saves no change. The comparison is of the parsed
// documents, never of the bytes.
func TestStoreEditNoiseIsNoChange(t *testing.T) {
	seedConfigFixture(t)
	saved := filepath.Join(t.TempDir(), "saved")
	tmp := useEditor(t, `awk 'BEGIN { printf "\357\273\277" } NR > 1 { printf "\r\n" } { printf "%s", $0 }' "$1" > "$1.x" && cat "$1.x" > "$1" && rm -f "$1.x" && cp "$1" '`+saved+`'`)
	before := stampOf(t)
	out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if text := readFile(t, saved); !strings.HasPrefix(text, "\xef\xbb\xbf# drr configuration.") ||
		!strings.Contains(text, "\r\nversion: 1\r\n") || strings.HasSuffix(text, "\n") {
		t.Fatalf("the editor did not save the noise:\n%q", text)
	}
	if out != "drr store edit: no changes\n" {
		t.Errorf("output %q, want no changes", out)
	}
	wantUnwritten(t, before)
	wantNoEditFiles(t, tmp)
}

// The change is listed, confirmed with y, and in the store; the file goes.
// applyOne is the prompt for one change, in the singular as renderPlan
// counts.
const applyOne = "Apply this change? [y]es, [e]dit again, [q]uit: "

func TestApplyPrompt(t *testing.T) {
	for n, want := range map[int]string{
		1: applyOne,
		2: "Apply these 2 changes? [y]es, [e]dit again, [q]uit: ",
		7: "Apply these 7 changes? [y]es, [e]dit again, [q]uit: ",
	} {
		if got := applyPrompt(n); got != want {
			t.Errorf("applyPrompt(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestStoreEditAppliesOnYes(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, retagAlpha)
	out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("Yes\n"))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	want := "drr store edit: 1 change\n\n" +
		`  ~ feed 0 "Alpha & Co"  tag: news → world` + "\n" +
		applyOne +
		"drr store edit: applied 1 change\n" +
		`  ~ feed 0 "Alpha & Co"` + "\n"
	if out != want {
		t.Errorf("output:\n%s\nwant\n%s", out, want)
	}
	after := storeDoc(t)
	if f := docFeedOf(&after, 0); f == nil || f.Tag != "world" {
		t.Errorf("feed 0 = %+v, want tag world", f)
	}
	wantNoEditFiles(t, tmp)
}

// D204: the base is beside the file, 0600, from the
// moment the editor opens it, and the file's path is printed once, before
// the first question: an edit killed at a prompt (Ctrl-C), which runs no
// quit, leaves a pair --resume merges, at a path the operator was shown.
func TestStoreEditBaseBesideTheFile(t *testing.T) {
	seedConfigFixture(t)
	base := storeDoc(t)
	tmp, dir := roundEditor(t, `ls -l "$1.base" | cut -c1-10 > "$d/mode1"; cp "$1.base" "$d/base1"; `+retagAlpha)
	out, err := runStoreEditRaw(t, &StoreEditCmd{}, strings.NewReader("e\nq\n"))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if mode := strings.TrimSpace(readFile(t, filepath.Join(dir, "mode1"))); mode != "-rw-------" {
		t.Errorf("the base while the editor ran: %q, want a file of mode -rw-------", mode)
	}
	kept, err := decodeEditDoc([]byte(readFile(t, filepath.Join(dir, "base1"))))
	if err != nil {
		t.Fatal(err)
	}
	if docJSON(t, kept) != docJSON(t, &base) {
		t.Errorf("the base while the editor ran:\n%s\nwant the document as opened:\n%s", docJSON(t, kept), docJSON(t, &base))
	}
	path := keptFile(t, tmp)
	line := "drr store edit: editing " + path + " (resume with drr store edit --resume " + path + ")\n"
	if strings.Count(out, line) != 1 || !strings.Contains(out, line+applyOne) || strings.Index(out, line) > strings.Index(out, applyOne) {
		t.Errorf("output:\n%s\nwant once, just before the first question:\n%s", out, line)
	}
}

// q writes nothing and keeps the operator's text and its base, both 0600,
// and says where.
func TestStoreEditQuitKeepsFileAndBase(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, retagAlpha)
	base := storeDoc(t)
	before := stampOf(t)
	out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("q\n"))
	if err != nil {
		t.Fatal(err)
	}
	wantUnwritten(t, before)
	path := keptFile(t, tmp)
	if !strings.Contains(out, applyOne) || !strings.Contains(out, "drr store edit --resume "+path) {
		t.Errorf("output does not offer to resume %s:\n%s", path, out)
	}
	wantMode0600(t, path)
	wantMode0600(t, path+".base")
	if !strings.Contains(readFile(t, path), "\n    tag: world\n") {
		t.Errorf("the kept file lost the edit:\n%s", readFile(t, path))
	}
	kept, err := decodeEditDoc([]byte(readFile(t, path+".base")))
	if err != nil {
		t.Fatal(err)
	}
	if docJSON(t, kept) != docJSON(t, &base) {
		t.Errorf("the kept base:\n%s\nwant the document as opened:\n%s", docJSON(t, kept), docJSON(t, &base))
	}
}

// --resume reopens a kept file and merges it with the store as it is then:
// what changed elsewhere meanwhile is kept, not undone, and the list holds
// the operator's change alone.
func TestStoreEditResume(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, retagAlpha)
	if out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("q\n")); err != nil {
		t.Fatal(err, out)
	}
	path := keptFile(t, tmp)
	editFeed(t, 1, func(f *Feed) { f.Title = "Beta 2" })
	seedFeed(t, reopenDB(t), &Feed{Title: "Gamma", URL: "https://c.example.com/feed"})

	useEditor(t, ":")
	out, err := runStoreEdit(t, &StoreEditCmd{Resume: path}, strings.NewReader("y\n"))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if !strings.HasPrefix(out, "drr store edit: 1 change\n\n"+`  ~ feed 0 "Alpha & Co"  tag: news → world`+"\nApply") {
		t.Errorf("output:\n%s\nwant the operator's change alone", out)
	}
	after := storeDoc(t)
	alpha, beta := docFeedOf(&after, 0), docFeedOf(&after, 1)
	if alpha == nil || alpha.Tag != "world" || beta == nil || beta.Title != "Beta 2" || len(after.Feeds) != 3 {
		t.Errorf("after the resume: %s\nwant Alpha tagged world, Beta 2 and Gamma kept", docJSON(t, &after))
	}
	for _, p := range []string{path, path + ".base"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left after the apply (%v)", p, err)
		}
	}
}

// The apply prompt applies on y alone: an empty line and another letter ask
// again, and end of input is a quit. None of them writes anything, and the
// operator's text is kept with its base.
func TestStoreEditPromptGates(t *testing.T) {
	for _, tc := range []struct {
		name, answers string
		asked         int
	}{
		{"an empty line", "\n", 2},
		{"another letter", "x\n", 2},
		{"an empty line and another letter", "\n  \nno\n", 4},
		{"end of input", "", 1},
		{"a last line with no newline", "n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			tmp := useEditor(t, retagAlpha)
			before := stampOf(t)
			out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader(tc.answers))
			if err != nil {
				t.Fatalf("Run: %v\n%s", err, out)
			}
			wantUnwritten(t, before)
			if got := strings.Count(out, applyOne); got != tc.asked {
				t.Errorf("asked %d times, want %d:\n%s", got, tc.asked, out)
			}
			if strings.Contains(out, "applied") {
				t.Errorf("output reports an apply:\n%s", out)
			}
			path := keptFile(t, tmp)
			if !strings.Contains(out, "drr store edit --resume "+path) {
				t.Errorf("output does not offer to resume %s:\n%s", path, out)
			}
			wantMode0600(t, path+".base")
		})
	}
}

// --resume without the kept file's base refuses before the editor runs: the
// text alone cannot be merged, since without the base a change made
// elsewhere since reads as one the operator undid. Nothing is written and
// the file stays as it was.
func TestStoreEditResumeWithoutBase(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, retagAlpha)
	if out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("q\n")); err != nil {
		t.Fatal(err, out)
	}
	path := keptFile(t, tmp)
	if err := os.Remove(path + ".base"); err != nil {
		t.Fatal(err)
	}
	text := readFile(t, path)
	before := stampOf(t)

	ran := filepath.Join(t.TempDir(), "ran")
	useEditor(t, "touch '"+ran+"'")
	out, err := runStoreEdit(t, &StoreEditCmd{Resume: path}, strings.NewReader("y\n"))
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), path+".base") {
		t.Fatalf("Run = %v, want a refusal naming %s.base\n%s", err, path, out)
	}
	if _, serr := os.Stat(ran); !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("the editor ran (%v)", serr)
	}
	wantUnwritten(t, before)
	if got := readFile(t, path); got != text {
		t.Errorf("the kept file changed:\n%s\nwant\n%s", got, text)
	}
}

// A file done cannot remove, or its base, is a warning naming it, since it may hold a
// token: here its directory lost write permission during the edit.
func TestStoreEditWarnsWhenRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file whatever its directory's mode")
	}
	seedConfigFixture(t)
	tmp := useEditor(t, `chmod 500 "$(dirname "$1")"`)
	t.Cleanup(func() { _ = os.Chmod(tmp, 0o700) })
	errOut := captureCmdStderr(t)
	out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader(""))
	if err != nil || out != "drr store edit: no changes\n" {
		t.Fatalf("Run = %v, output:\n%s\nwant no changes", err, out)
	}
	path := keptFile(t, tmp)
	// The base, beside the file since it was opened, too.
	lines := strings.Split(strings.TrimSuffix(errOut.String(), "\n"), "\n")
	for i, p := range []string{path, path + ".base"} {
		want := "drr store edit: warning: " + p + " was not removed and may hold tokens: "
		if len(lines) != 2 || !strings.HasPrefix(lines[i], want) {
			t.Errorf("stderr = %q, want two lines, line %d starting %q", errOut.String(), i+1, want)
		}
	}
}

// D204: a branch deletion cut partway leaves the
// branch out of the document with hits left; after "not applied:" the edit
// says how to finish it.
func TestStoreEditCutBranchDeletion(t *testing.T) {
	seedConfigFixture(t)
	fileInBranch(t, 2, 3)
	release := func() {}
	withCategoryBatches(t, 1, func() { release = holdStoreLock(t) })
	t.Cleanup(func() { release() })
	roundEditor(t, sedIn(`/^  - id: 2$/,/^    closed: true$/d`))
	out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("y\nq\n"))
	release()
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("Run = %v, want the store busy; output:\n%s", err, out)
	}
	want := "drr store edit: not applied:\n  - category 2 \"Spain\"\n" +
		"drr store edit: category 2 \"Spain\" was partly deleted and no longer shows in the configuration: finish it with drr category rm 2\n"
	if !strings.Contains(out, want) {
		t.Errorf("output:\n%s\nwant it to hold:\n%s", out, want)
	}
}

// An error reopens the editor on the operator's text with the errors as a
// comment block above it, in line order, each naming its line in the text
// reopened: an error of the end state (a bad URL; a feed source the edit
// left without its feed) and one of the decode (a misspelt member).
func TestStoreEditErrorReopens(t *testing.T) {
	type wantErr struct {
		find string // the text on the error's line
		up   int    // how many lines above it the error points
		msg  string
	}
	for _, tc := range []struct {
		name, round string
		errs        []wantErr
	}{
		{"a bad url", sedIn(`s|^    url: https://a.example.com/feed$|    url: not-a-url|`), []wantErr{
			{"url: not-a-url", 0, `feed 0 "Alpha & Co": invalid url "not-a-url"`},
		}},
		{"an unknown member", sedIn(`s/^    title: Beta$/    titel: Beta/`), []wantErr{
			{"titel: Beta", 0, `feeds/1: unknown member "titel"`},
		}},
		{"two errors", sedIn(`s|^    url: https://b.example.com/feed$|    url: not-a-url|`), []wantErr{
			{"path: AI/Agents", 1, `category 1 "AI/Agents": feed 1 "Beta" now has URL not-a-url: write it in this branch's feeds too (sources name feeds by URL)`},
			{"url: not-a-url", 0, `feed 1 "Beta": invalid url "not-a-url"`},
		}},
		// The merge refuses an id listed twice, at the second
		// entry's line.
		{"an id twice", sedIn(`/^feeds:$/,$ s/^  - id: 1$/  - id: 0/`), []wantErr{
			{"title: Beta", 1, `feed 0 "Beta": id 0 is listed twice`},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			before := stampOf(t)
			tmp, dir := roundEditor(t, tc.round)
			out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("e\nq\n"))
			if err != nil {
				t.Fatal(err)
			}
			again := readFile(t, filepath.Join(dir, "in2"))
			var head, shown string
			for _, e := range tc.errs {
				line := lineHolding([]byte(again), e.find) - e.up
				if line <= 0 {
					t.Fatalf("no line holds %q:\n%s", e.find, again)
				}
				head += fmt.Sprintf("# error (line %d): %s\n", line, e.msg)
				shown += fmt.Sprintf("  line %d: %s\n", line, e.msg)
			}
			if !strings.HasPrefix(again, head+"# drr configuration.") {
				t.Errorf("the reopened text starts:\n%.400s\nwant:\n%s", again, head)
			}
			if _, err := os.Stat(filepath.Join(dir, "in3")); err == nil {
				t.Errorf("the editor ran a third time")
			}
			wantOut := fmt.Sprintf("drr store edit: %s\n\n%s[e]dit again, [q]uit: ", counted(int64(len(tc.errs)), "error", "errors"), shown)
			if !strings.HasPrefix(out, wantOut+wantOut) || strings.Contains(out, "Apply") {
				t.Errorf("output:\n%s\nwant twice:\n%s", out, wantOut)
			}
			wantUnwritten(t, before)
			if kept := readFile(t, keptFile(t, tmp)); !strings.HasPrefix(kept, head+"# drr configuration.") {
				t.Errorf("the kept file:\n%.400s\nwant one error block:\n%s", kept, head)
			}
		})
	}
}

// While the list holds a conflict, the prompt offers no yes, and a y is
// asked again. Editing again opens the store's document with the
// operator's change and a note giving the store's value; the base is then
// the store as read for the merge, so the next list shows the operator's
// value as a change from the store's, and y applies it.
func TestStoreEditConflictNoYes(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, retagAlpha)
	if out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("q\n")); err != nil {
		t.Fatal(err, out)
	}
	path := keptFile(t, tmp)
	editFeed(t, 0, func(f *Feed) { f.Tag = "sports" })

	store := storeDoc(t)
	_, dir := roundEditor(t, ":", `cp "$1.base" "$d/base2"`)
	out, err := runStoreEdit(t, &StoreEditCmd{Resume: path}, strings.NewReader("y\ne\ny\n"))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	conflict := "drr store edit: 1 conflict\n\n" +
		`  ! feed 0 "Alpha & Co"  tag: yours world, the store now sports: edit to resolve` + "\n" +
		"[e]dit again, [q]uit: [e]dit again, [q]uit: "
	resolved := "drr store edit: 1 change\n\n" +
		`  ~ feed 0 "Alpha & Co"  tag: sports → world` + "\n" +
		applyOne
	if !strings.HasPrefix(out, conflict+resolved) {
		t.Errorf("output:\n%s\nwant:\n%s%s", out, conflict, resolved)
	}
	merged := []byte(readFile(t, filepath.Join(dir, "in2")))
	if above := lineAbove(t, merged, "tag: world"); above != `    # conflict: the store now has "sports"` {
		t.Errorf("above the conflicting tag: %q", above)
	}
	// The base beside the merged text, while the editor ran, is the store
	// as read for the merge: the two are a pair on disk.
	if b, err := decodeEditDoc([]byte(readFile(t, filepath.Join(dir, "base2")))); err != nil || docJSON(t, b) != docJSON(t, &store) {
		t.Errorf("the base beside the merged text (%v):\n%s\nwant the store's:\n%s", err, readFile(t, filepath.Join(dir, "base2")), docJSON(t, &store))
	}
	after := storeDoc(t)
	if f := docFeedOf(&after, 0); f == nil || f.Tag != "world" {
		t.Errorf("feed 0 = %+v, want tag world", f)
	}
}

// An editor that fails (vim's :cq) or deletes the file
// writes nothing, prints the path and exits non-zero; a failed editor's text
// is kept with its base.
func TestStoreEditEditorFails(t *testing.T) {
	for _, tc := range []struct {
		name, editor string
		kept         bool
	}{
		{"exits 1", retagAlpha + "; exit 1", true},
		{"deletes the file", `rm -f "$1"`, false},
		{"deletes the file and exits 1", `rm -f "$1"; exit 1`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			tmp := useEditor(t, tc.editor)
			before := stampOf(t)
			out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("y\n"))
			if err == nil || exitCodeFor(err) == 0 {
				t.Fatalf("Run = %v, want an error", err)
			}
			wantUnwritten(t, before)
			if strings.Contains(out, "Apply") {
				t.Errorf("a list was shown:\n%s", out)
			}
			files := editFiles(t, tmp)
			if !tc.kept {
				if len(files) != 0 || !strings.Contains(err.Error(), filepath.Join(tmp, "drr-config-")) {
					t.Errorf("files %v, error %v; want none and the path named", files, err)
				}
				wantNoEditFiles(t, tmp) // the base, written at open, goes too
				return
			}
			path := keptFile(t, tmp)
			if !strings.Contains(out, path) || !strings.Contains(err.Error(), path) {
				t.Errorf("output %q, error %v; want %s in both", out, err, path)
			}
			if !strings.Contains(readFile(t, path), "\n    tag: world\n") {
				t.Errorf("the operator's text was not kept:\n%s", readFile(t, path))
			}
			wantMode0600(t, path)
			wantMode0600(t, path+".base")
		})
	}
}

// Confirmation needs a person: with no terminal on stdin, store edit
// refuses before it runs the editor.
func TestStoreEditRefusesWithoutTerminal(t *testing.T) {
	seedConfigFixture(t)
	ran := filepath.Join(t.TempDir(), "ran")
	tmp := useEditor(t, `touch '`+ran+`'`)
	setStdinTerminal(t, false)
	err := (&StoreEditCmd{}).Run()
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("Run = %v, want a refusal naming the terminal", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the editor ran")
	}
	wantNoEditFiles(t, tmp)
}

// scriptedAnswers answers one line per read, after running that answer's
// hook: a store change made between the list shown and the answer.
type scriptedAnswers struct {
	lines []string
	hooks []func()
}

func (a *scriptedAnswers) Read(p []byte) (int, error) {
	if len(a.lines) == 0 {
		return 0, io.EOF
	}
	if hook := a.hooks[0]; hook != nil {
		hook()
	}
	n := copy(p, a.lines[0]+"\n")
	a.lines, a.hooks = a.lines[1:], a.hooks[1:]
	return n, nil
}

// The design's "Apply", step 1: a store that moved between the list and the
// y, so that the list is another, writes nothing; the new list is shown and
// asked again, and its y applies it.
func TestStoreEditStoreMovedAsksAgain(t *testing.T) {
	seedConfigFixture(t)
	tmp := useEditor(t, retagAlpha)
	answers := &scriptedAnswers{
		lines: []string{"y", "y"},
		hooks: []func(){func() { editFeed(t, 0, func(f *Feed) { f.Title = "Alpha 2" }) }, nil},
	}
	out, err := runStoreEdit(t, &StoreEditCmd{}, answers)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	want := applyOne +
		"drr store edit: the configuration changed since the list was shown; nothing was applied\n" +
		"drr store edit: 1 change\n\n" +
		`  ~ feed 0 "Alpha 2"  tag: news → world` + "\n" +
		applyOne +
		"drr store edit: applied 1 change\n"
	if !strings.Contains(out, want) {
		t.Errorf("output:\n%s\nwant it to hold:\n%s", out, want)
	}
	after := storeDoc(t)
	if f := docFeedOf(&after, 0); f == nil || f.Tag != "world" || f.Title != "Alpha 2" {
		t.Errorf("feed 0 = %+v, want Alpha 2 tagged world", f)
	}
	wantNoEditFiles(t, tmp)
}

// D224: through the editor loop, a conflict of the merge's own and
// a grant conflict come together, and the text the operator resolves them in
// keeps the operator's URL under its note. The plan made from that text names
// the URL's change back and the grant on the operator's host, never the
// grant on the store's.
func TestStoreEditGrantConflictBesideMergeConflict(t *testing.T) {
	ids := grantStore(t)
	tmp := useEditor(t, sedIn(`s/^    title: Ride$/    title: Ride M/; s|^    url: https://good.example.com/feed$|&\n    secrets:\n      - tg|`))
	if out, err := runStoreEdit(t, &StoreEditCmd{}, strings.NewReader("q\n")); err != nil {
		t.Fatal(err, out)
	}
	path := keptFile(t, tmp)
	remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
	remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.Title = "Ride S" })

	_, dir := roundEditor(t, ":", ":")
	out, err := runStoreEdit(t, &StoreEditCmd{Resume: path}, strings.NewReader("e\nq\n"))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	run := `gives "cmd-g" secret scope "tg" on https://evil.example.org`
	if !strings.Contains(out, "drr store edit: 2 conflicts\n") || strings.Count(out, run) != 1 ||
		!strings.Contains(out, `gives "cmd-g" secret scope "tg" on https://good.example.com`) {
		t.Errorf("output:\n%s\nwant two conflicts, the URL's naming the run, then the grant on the operator's host", out)
	}
	if merged := []byte(readFile(t, filepath.Join(dir, "in2"))); !runNoteAbove(merged, `"https://evil.example.org/feed"`, run, "url: https://good.example.com/feed") {
		t.Errorf("the text the conflicts are resolved in:\n%s", merged)
	}
}
