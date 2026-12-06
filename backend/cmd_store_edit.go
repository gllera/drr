package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"drr/internal/jsonx"
)

// `drr store edit` (D204; the config editor design's "Part 1"):
// the store's whole configuration opened in $VISUAL or $EDITOR as one YAML
// document (configEditHeader over the export document with the feeds' and
// branches' ids), its changes listed once the editor closes (renderPlan, each
// deletion with its cost) and applied only when the operator confirms that
// list (applyConfigPlan). The loop:
//
//  1. Write the document to a temp file (drr-config-*.yaml, 0600), and the
//     base, the document as opened, beside it (<file>.base, 0600), and run
//     the editor on the file, as `drr feed edit` does.
//  2. Read the text back. A text that parses to the base, whatever its bytes
//     (CRLF, a byte-order mark, a lost final line break), is no change: say
//     so, remove the file, exit 0.
//  3. An error of the YAML or of the end state is written above the text as a
//     comment block, `# error (line N): …`, each N the line in the text as
//     reopened; the operator edits again or quits.
//  4. Otherwise the list is shown and the operator answers by its first
//     letter: y applies it, offered only while it holds no conflict; e edits
//     again, on the merged text with a note above each conflict when it holds
//     one; q quits.
//  5. A store that moved before the apply wrote the list gives a new plan,
//     shown and asked again.
//
// Quitting, or an editor that fails, keeps the file with its base beside it
// and prints its path; --resume reopens it and merges it with the store as
// it is then, so an edit interrupted for a day loses nothing and undoes
// nothing. The base is beside the file from the start and follows every
// rebase, and the path is printed once before the first question, so an
// edit killed at a prompt (Ctrl-C), which runs no quit, can be resumed too
// (D204, fix wave F6). With no terminal on stdin it refuses: a
// person confirms the list.

// StoreEditCmd edits the store's whole configuration as one YAML document.
type StoreEditCmd struct {
	Resume string `help:"Reopen a file a quit edit kept (its base is <file>.base)."`
}

// stdinIsTerminal reports whether stdin is a terminal (a character device),
// which store edit requires. A var a test swaps, as hardLink is one: the
// standard library has no pty, so no portable real condition makes a test's
// stdin a terminal (D204).
var stdinIsTerminal = func() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// editAnswers is where store edit reads the operator's answers, one line
// each: stdin. A var a test sets to its answers, since its stdin is no
// terminal for the reason stdinIsTerminal gives (D204).
var editAnswers io.Reader = os.Stdin

// editBaseHeader heads a kept file's base, <file>.base.
var editBaseHeader = []string{
	"drr store edit: the configuration the edit beside this file started from.",
	"drr store edit --resume reads it: keep it as it is.",
}

// editSession is one run of store edit. text is the operator's text as last
// read, or as drr last wrote it, without an error block, and base the
// document it was edited from: the file and the base kept together are
// always an edit that --resume can merge.
type editSession struct {
	editor  string
	path    string
	base    *configDoc
	text    []byte
	answers *bufio.Reader
	named   bool // the path was printed (ask)
}

func (o *StoreEditCmd) Run() error {
	if !stdinIsTerminal() {
		return refuse("drr store edit needs a terminal: a person confirms the changes it lists, and stdin is not one")
	}
	editor := resolveEditor()
	if editor == "" {
		return errors.New("no editor found ($VISUAL, $EDITOR, vi)")
	}
	ctx := context.Background()
	s := &editSession{editor: editor, answers: bufio.NewReader(editAnswers)}
	var err error
	if o.Resume != "" {
		err = s.resume(o.Resume)
	} else {
		err = s.open(ctx)
	}
	if err != nil {
		return err
	}
	for {
		if err := s.edit(); err != nil {
			return err
		}
		again, err := s.review(ctx)
		if !again {
			return err
		}
	}
}

// open writes the store's document, with its ids, to a new temp file and
// takes it as the base, written beside it.
func (s *editSession) open(ctx context.Context) error {
	var base configDoc
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		base, err = buildConfigDoc(ctx, db, true)
		return err
	}); err != nil {
		return err
	}
	text, err := editText(&base, configEditHeader)
	if err != nil {
		return err
	}
	// CreateTemp makes the file 0600: a pipe's arguments may hold a token.
	f, err := os.CreateTemp("", "drr-config-*.yaml")
	if err != nil {
		return fmt.Errorf("create the edit file: %w", err)
	}
	_, werr := f.Write(text)
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write the edit file: %w", err)
	}
	s.path, s.base, s.text = f.Name(), &base, text
	if err := s.writeBase(); err != nil {
		os.Remove(s.path)
		return err
	}
	return nil
}

// writeBase writes s.base beside the file as <file>.base, 0600 (CreateTemp's
// mode, which writeEditFile keeps).
func (s *editSession) writeBase() error {
	base, err := editText(s.base, editBaseHeader)
	if err == nil {
		err = writeEditFile(s.path+".base", base)
	}
	return err
}

// resume takes up a file a quit edit kept, and its base. A file or a base
// it cannot read is the operator's argument at fault (errValidation, exit
// 4), not the store (exit 5). Nothing is edited without the base the text
// was made against: against another, the merge would read a change made
// elsewhere since as one the operator undid.
func (s *editSession) resume(path string) error {
	raw, err := os.ReadFile(path + ".base")
	if err != nil {
		return refuse("--resume %s: its base %s.base cannot be read: %v", path, path, err)
	}
	base, err := decodeEditDoc(raw)
	if err != nil {
		return fmt.Errorf("--resume %s: its base %s.base: %w", path, path, err)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return refuse("--resume %s: %v", path, err)
	}
	s.path, s.base, s.text = path, base, withoutErrorBlock(text)
	return nil
}

// edit runs the editor on the file (Review Focus 5): an editor that fails
// writes nothing and keeps the operator's text with its base; a file the
// editor removed leaves nothing to keep, and its base goes too.
func (s *editSession) edit() error {
	// Not CommandContext, for the reason EditCmd.Run gives: the editor holds
	// the operator's terminal, which already delivers Ctrl-C to it, and a
	// context would add a path that kills it mid-edit. G204 likewise: the
	// program is $VISUAL or $EDITOR, the operator's own choice.
	//nolint:noctx,gosec // interactive editor; the tty owns its lifetime, $EDITOR is the operator's
	cmd := exec.Command(s.editor, s.path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if _, serr := os.Stat(s.path); errors.Is(serr, fs.ErrNotExist) {
		removeEditFile(s.path + ".base")
		return fmt.Errorf("the editor removed %s: nothing was applied", s.path)
	}
	if err != nil {
		return s.keep(fmt.Errorf("the editor failed: nothing was applied, and your text is kept in %s: %w", s.path, err))
	}
	return nil
}

// review judges the text the editor left: an error to fix, no change, or a
// plan to confirm. It returns whether to run the editor again.
func (s *editSession) review(ctx context.Context) (bool, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return false, s.keep(fmt.Errorf("read %s: %w", s.path, err))
	}
	s.text = withoutErrorBlock(data)
	mine, err := decodeEditDoc(s.text)
	if err != nil {
		var ye *yamlError
		if !errors.As(err, &ye) {
			return false, s.keep(err)
		}
		return s.fix([]editError{{ye.Line, ye.Msg}})
	}
	if unchanged(s.base, mine) {
		return false, s.done("drr store edit: no changes")
	}
	p, err := planConfigEdit(ctx, s.base, mine)
	if err != nil {
		return s.refused(mine, p, err)
	}
	return s.confirm(ctx, mine, p)
}

// unchanged reports whether mine makes no change of base, judged on the
// parsed documents (diffDocs's items, which read an absent member and its
// default alike) and never on the bytes, so an editor's CRLF, byte-order mark
// or missing final line break is no change (Review Focus 2).
func unchanged(base, mine *configDoc) bool {
	cs, err := diffDocs(base, mine)
	return err == nil && len(cs) == 0 && mine.Version == base.Version
}

// confirm shows p, the plan of mine, and asks until the operator applies it,
// edits again or quits. A store that moved under the apply makes a new plan,
// shown and asked again, whose store is the base from then on. A store that
// moved and could not be planned again (errPlanMoved with no Plan: the
// re-plan's own error, a store error or a cancelled context) is a failure:
// what was deleted and what was not applied are listed, the error printed,
// the file kept with its base as a quit keeps them, and the error returned,
// so the command exits non-zero. Any other apply error is shown likewise, and
// the operator edits again or quits.
func (s *editSession) confirm(ctx context.Context, mine *configDoc, p *configPlan) (bool, error) {
	for {
		if len(p.Changes) == 0 && len(p.Conflicts) == 0 {
			// The store changed the same way meanwhile.
			return false, s.done("drr store edit: no changes")
		}
		renderPlan(stdout, p)
		if len(p.Conflicts) > 0 {
			if s.ask("[e]dit again, [q]uit: ", "eq") == 'q' {
				return false, s.keep(nil)
			}
			// The design's "Resolving": the merged text, a note above each
			// conflict, against the store as read for the merge.
			if err := s.rebase(p); err != nil {
				return false, err
			}
			return true, nil
		}
		switch s.ask(applyPrompt(len(p.Changes)), "yeq") {
		case 'e':
			return true, nil
		case 'q':
			return false, s.keep(nil)
		}
		res, err := applyConfigPlan(ctx, s.base, mine, p.Fingerprint)
		var ces configErrors
		switch {
		case err == nil:
			applied := slices.Concat(res.Deleted, res.Applied)
			listChanges("drr store edit: applied "+counted(int64(len(applied)), "change", "changes"), applied)
			return false, s.done("")
		case errors.As(err, &ces) && res.Plan != nil:
			// First: a plan made again after the deletions that fails
			// validation is errPlanMoved too. Either way the store moved.
			moved(res.Deleted)
			if errors.Is(err, errPlanMoved) {
				if err := s.rebase(res.Plan); err != nil {
					return false, err
				}
				mine = &res.Plan.Merged
			}
			return s.refused(mine, res.Plan, err)
		case errors.Is(err, errPlanMoved) && res.Plan != nil:
			moved(res.Deleted)
			if err := s.rebase(res.Plan); err != nil {
				return false, err
			}
			mine, p = &res.Plan.Merged, res.Plan
		case errors.Is(err, errPlanMoved):
			// No Plan: the store moved and the re-plan failed, so there is no
			// list to show. Before default, which would offer to edit again.
			stopped(res, err)
			return false, s.keep(err)
		default:
			stopped(res, err)
			if s.ask("[e]dit again, [q]uit: ", "eq") == 'q' {
				return false, s.keep(err)
			}
			return true, nil
		}
	}
}

// stopped lists what an apply that failed with err did and did not do, and
// how to finish a branch deletion it cut partway (cutHint), which editing
// again cannot: the document no longer shows the branch.
func stopped(res *configApplied, err error) {
	listChanges("drr store edit: applied before the error:", res.Deleted)
	listChanges("drr store edit: not applied:", res.NotApplied)
	for _, h := range cutHints(res.Cut) {
		fmt.Fprintf(stdout, "drr store edit: %s\n", h)
	}
	fmt.Fprintf(stdout, "drr store edit: %s\n", visibleLine(err.Error()))
}

// moved says the store changed under the apply, and lists the deletions
// that finished before it did, which stand.
func moved(deleted []configChange) {
	if len(deleted) == 0 {
		fmt.Fprintln(stdout, "drr store edit: the configuration changed since the list was shown; nothing was applied")
		return
	}
	listChanges("drr store edit: the configuration changed while the list was applied, after these deletions:", deleted)
}

// rebase makes p's merged text the operator's, with p's store as its base
// (the design's "Resolving"; a plan made again after a move likewise): the
// file holds mergedYAML(p), so the file and the base stay a pair. When the
// write fails the file keeps the text it held, kept with its base, and the
// error stops the edit.
func (s *editSession) rebase(p *configPlan) error {
	text, err := mergedYAML(p)
	if err == nil {
		err = writeEditFile(s.path, text)
	}
	if err != nil {
		return s.keep(err)
	}
	s.base, s.text = &p.Store, text
	// The base on disk follows the file, never before it: cut between the
	// two, the merged text against the base it was opened on merges as
	// the same edit, while the old text against the new base would undo
	// what the store changed.
	if err := s.writeBase(); err != nil {
		return s.keep(err)
	}
	return nil
}

// refused handles a plan's error: the end state's errors, or the merge's (an
// id listed twice), configErrors whose pointers are into p.Merged, at the
// operator's lines; another refusal of the operator's document
// (errValidation: a member drr keeps nothing in), with no line; and anything
// else, a store error, which keeps the file and stops.
func (s *editSession) refused(mine *configDoc, p *configPlan, err error) (bool, error) {
	var ces configErrors
	switch {
	case errors.As(err, &ces) && p != nil:
		lineOf := lineOfError(s.text, mine, &p.Merged)
		errs := make([]editError, len(ces))
		for i, e := range ces {
			errs[i] = editError{lineOf(e.Pointer), e.Msg}
		}
		return s.fix(errs)
	case errors.Is(err, errValidation):
		return s.fix([]editError{{0, err.Error()}})
	}
	return false, s.keep(err)
}

// editError is an error shown to the operator: the line of the text
// without an error block it concerns (0 when none is known) and its message.
type editError struct {
	line int
	msg  string
}

// errorLine is a line of the error block fix writes above the text.
var errorLine = regexp.MustCompile(`^# error( \(line [0-9]+\))?: `)

// withoutErrorBlock is text without a byte-order mark and without the error
// block an earlier round wrote above it, so an error's line counts from the
// operator's first. The parse drops comments, so the block is no part of the
// document either way.
func withoutErrorBlock(text []byte) []byte {
	text = bytes.TrimPrefix(text, []byte("\xef\xbb\xbf"))
	for len(text) > 0 {
		line, rest, _ := bytes.Cut(text, []byte("\n"))
		if !errorLine.Match(line) {
			break
		}
		text = rest
	}
	return text
}

// fix shows errs and writes them above the operator's text as a comment
// block, in line order (those with none first), each with its line in the
// text as reopened, then asks whether to edit again.
func (s *editSession) fix(errs []editError) (bool, error) {
	slices.SortStableFunc(errs, func(a, b editError) int { return cmp.Compare(a.line, b.line) })
	var block, shown strings.Builder
	for _, e := range errs {
		msg := visibleLine(e.msg)
		if e.line > 0 {
			line := e.line + len(errs) // below the block
			fmt.Fprintf(&block, "# error (line %d): %s\n", line, msg)
			fmt.Fprintf(&shown, "  line %d: %s\n", line, msg)
		} else {
			fmt.Fprintf(&block, "# error: %s\n", msg)
			fmt.Fprintf(&shown, "  %s\n", msg)
		}
	}
	if err := writeEditFile(s.path, append([]byte(block.String()), s.text...)); err != nil {
		return false, s.keep(err)
	}
	fmt.Fprintf(stdout, "drr store edit: %s\n\n%s", counted(int64(len(errs)), "error", "errors"), shown.String())
	if s.ask("[e]dit again, [q]uit: ", "eq") == 'q' {
		return false, s.keep(nil)
	}
	return true, nil
}

// ask prints prompt and reads answers, a line each, until one's first letter,
// in either case, is among offered. With no answer left (stdin at its end)
// it quits. The first question is preceded by the file's path: a session
// killed at a prompt prints nothing more.
func (s *editSession) ask(prompt, offered string) byte {
	if !s.named {
		s.named = true
		fmt.Fprintf(stdout, "drr store edit: editing %s (resume with drr store edit --resume %s)\n", s.path, s.path)
	}
	for {
		fmt.Fprint(stdout, prompt)
		line, err := s.answers.ReadString('\n')
		if a := strings.TrimSpace(line); a != "" {
			if c := strings.ToLower(a[:1]); strings.Contains(offered, c) {
				return c[0]
			}
		}
		if err != nil {
			fmt.Fprintln(stdout)
			return 'q'
		}
	}
}

// keep leaves the file for --resume, 0600, with its base beside it as
// <file>.base, 0600, prints where, and returns err.
func (s *editSession) keep(err error) error {
	kerr := s.writeBase()
	if kerr == nil {
		kerr = os.Chmod(s.path, 0o600)
	}
	if kerr != nil {
		return errors.Join(err, fmt.Errorf("keep %s for --resume: %w", s.path, kerr))
	}
	fmt.Fprintf(stdout, "drr store edit: your text is kept in %s\nResume it with: drr store edit --resume %s\n", s.path, s.path)
	return err
}

// done ends an edit that needs no keeping: msg, then the file and its base
// removed (removeEditFile).
func (s *editSession) done(msg string) error {
	if msg != "" {
		fmt.Fprintln(stdout, msg)
	}
	removeEditFile(s.path)
	removeEditFile(s.path + ".base")
	return nil
}

// removeEditFile removes p, an edit's file or base; one that fails is a
// warning naming it, since it may hold a token a pipe's arguments carry, so
// the operator removes it by hand.
func removeEditFile(p string) {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "drr store edit: warning: %s was not removed and may hold tokens: %v\n", p, err)
	}
}

// applyPrompt asks to apply n changes, counted as renderPlan counts them.
func applyPrompt(n int) string {
	what := "this change"
	if n != 1 {
		what = "these " + counted(int64(n), "change", "changes")
	}
	return "Apply " + what + "? [y]es, [e]dit again, [q]uit: "
}

// listChanges prints title and a line per change, its op and its subject.
func listChanges(title string, cs []configChange) {
	if len(cs) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString(title + "\n")
	for _, c := range cs {
		fmt.Fprintf(&b, "  %c %s\n", c.Op, changeSubject(c.Kind, c.Key, c.Label))
	}
	fmt.Fprint(stdout, b.String())
}

// editText is doc as YAML under header.
func editText(doc *configDoc, header []string) ([]byte, error) {
	raw, err := jsonx.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("encode the configuration: %w", err)
	}
	return docToYAML(raw, header, nil)
}

// writeEditFile replaces path's content with data, mode 0600, through a temp
// file renamed over it, so a write that fails leaves the text path held: the
// operator's text is never lost (the design's anti-goals).
func writeEditFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	_, werr := f.Write(data)
	err = errors.Join(werr, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
