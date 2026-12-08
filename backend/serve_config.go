package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// The configuration editor's routes (D204; the config editor
// design's "Part 2"), the server half of Settings › Configuration:
//
//   - GET /api/config: the store's configuration as the editor's YAML
//     document (ids, the header), which the client keeps as its base.
//   - POST /api/config/plan {base, yaml}: the edit yaml makes of base,
//     planned against the store now (planConfigEdit): the change list as
//     data, the conflicts with the merged text to resume on, the store's
//     document as read (the next base beside the merged text), and the
//     list's fingerprint. Or every error, each at its line of yaml.
//   - POST /api/config/apply {base, yaml, plan}: plans again and applies
//     only the list whose fingerprint is plan (applyConfigPlan). A store that
//     moved is a 409 with the new list.
//
// The client holds the base, so the server keeps no edit state: the base
// only decides what counts as the operator's change, and every write is
// still judged against the live store. The routes sit under /api/'s
// remoteCallers, so the plan judges each shell command and secret scope as
// the apply's write session will, and that session judges them again (D114,
// D200, D202). The bodies decode strictly (D95), under maxEditBody, and each
// document in them is at most maxEditDoc (D223); the YAML in them
// arrives over HTTP, and decodeEditDoc refuses aliases, merge keys,
// non-string keys and nesting past 64 levels before expanding anything. The
// wire types are mirrored by hand in the reader's manage/types.ts, as every
// admin route's are.

// maxEditDoc caps each document of a plan's or an apply's request, the base
// and the operator's text (D223). A real store's document is tens of
// KB, the reader posts the whole text on every live check, and planning a
// document grows the server by about 90 times its size, so a larger one is a
// 413 before either is parsed.
const maxEditDoc = 1 << 20

// maxEditBody caps a plan's or an apply's request body: its two documents at
// maxEditDoc each as JSON strings, and the apply's fingerprint. The reader's
// JSON.stringify writes non-ASCII text as it is and escapes only a quote, a
// backslash and the control characters, of which a YAML text holds a tab and
// a line break, each in two bytes, so the reader's bodies at most double
// their documents, and a body over the cap holds a document over maxEditDoc.
// Its 413 names that limit, the one the operator can act on (editTooLarge).
// A client that writes \uXXXX escapes grows a byte up to six times (Go's
// json.Marshal writes "<" as \u003c) and a character outside the BMP from
// four bytes to twelve, so it may be refused for a smaller document, with
// the same words; a real store's document is far below the cap either way.
const maxEditBody = 4*maxEditDoc + 4<<10

// editTooLarge is the 413's message for a document over maxEditDoc, named
// ("the document", "the base document").
func editTooLarge(name string) string {
	return fmt.Sprintf("%s is over %d MiB, the limit of a configuration edit", name, maxEditDoc>>20)
}

// configDocView is GET /api/config's answer.
type configDocView struct {
	YAML string `json:"yaml"`
}

// configPlanRequest is POST /api/config/plan's body: the document as opened
// and as edited.
type configPlanRequest struct {
	Base string `json:"base"`
	YAML string `json:"yaml"`
}

// configApplyRequest is POST /api/config/apply's body: the plan's request
// and the fingerprint of the list the operator confirmed.
type configApplyRequest struct {
	Base string `json:"base"`
	YAML string `json:"yaml"`
	Plan string `json:"plan"`
}

// configChangeView is one change of the list: configChange on the wire, its
// op as a one-character string ("+", "~" or "-"), and Text, the change as
// the terminal's list words it.
type configChangeView struct {
	Op      string               `json:"op"`
	Kind    string               `json:"kind"`
	Key     string               `json:"key"`
	Label   string               `json:"label"`
	Fields  []configFieldView    `json:"fields,omitempty"`
	Cost    *configCostView      `json:"cost,omitzero"`
	Effects []string             `json:"effects,omitempty"`
	Text    configChangeTextView `json:"text"`
}

// configChangeTextView is a change as the terminal's list words it
// (listedChange): the subject, absent for a kind whose one field is the item
// (its fields then lead the line), the fields shown on the line, a removal's
// cost and the side effects, with each grant the store does not hold, which
// only a local plan can list: over HTTP the end state's check refuses one.
type configChangeTextView struct {
	Subject string   `json:"subject,omitempty"`
	Fields  []string `json:"fields,omitempty"`
	Cost    string   `json:"cost,omitempty"`
	Effects []string `json:"effects,omitempty"`
}

// configFieldView is one field of a change (fieldChange): the compact JSON of
// each value, "" when absent, and for a long text (a transform's spec, the
// profile, a description) its line diff, the text the terminal's list shows
// under the change (textChange).
type configFieldView struct {
	Name   string `json:"name"`
	Before string `json:"before"`
	After  string `json:"after"`
	Diff   string `json:"diff,omitempty"`
}

// configCostView is what a removal loses (deleteCost): a feed's articles and
// ★ Saved ones, a branch's sub-branches and filed articles.
type configCostView struct {
	Articles int64 `json:"articles"`
	Saved    int64 `json:"saved"`
	Branches int64 `json:"branches"`
	Filed    int64 `json:"filed"`
}

// configConflictView is one conflict (configConflict): Mine and Store are
// the compact JSON of each side's value, "" when absent, Field "" is the
// whole item, and Text is the conflict as the terminal's list words it
// after its "!" (conflictText).
type configConflictView struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Label string `json:"label"`
	Field string `json:"field"`
	Mine  string `json:"mine"`
	Store string `json:"store"`
	Text  string `json:"text"`
}

// configPlanView is a plan: the changes in apply order (none while a
// conflict remains), the conflicts, the merged text to edit again when there
// are conflicts, base (the store's document as the plan read it, written as
// GET /api/config writes it) and the list's fingerprint, which the apply
// takes as plan.
//
// Base is the next base only beside the text it was read for: Merged, after
// conflicts, or the operator's own text when the plan found the store as the
// base sent (Base is then that base again). Otherwise the client keeps the
// base it sent, which the apply takes with the operator's text: a client
// that adopted Base while keeping text written against the older base would
// list the other writer's changes, which that text lacks, as the operator's
// reverts.
type configPlanView struct {
	Changes   []configChangeView   `json:"changes"`
	Conflicts []configConflictView `json:"conflicts,omitempty"`
	Merged    string               `json:"merged,omitempty"`
	Base      string               `json:"base"`
	Plan      string               `json:"plan"`
}

// configMovedView is the apply's 409: the edit planned again against the
// store as it is now, with the error every non-2xx answer carries, and the
// labels of the feeds and branches deleted before the store moved, which
// stand (deletedLabels).
type configMovedView struct {
	configPlanView
	Error   string   `json:"error"`
	Deleted []string `json:"deleted,omitempty"`
}

// configErrorView is one error of an edit: the 1-based line of the
// operator's text it concerns, 0 when none is known, and its message, which
// names its entry.
type configErrorView struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// configErrorsView is the 400 for an edit the operator must fix: every
// error, and error, the errors as one text. An apply that deleted before the
// store moved into an end state that fails validation also gives the
// deleted feeds' and branches' labels, as the 409 does: they stand.
type configErrorsView struct {
	Error   string            `json:"error"`
	Errors  []configErrorView `json:"errors"`
	Deleted []string          `json:"deleted,omitempty"`
}

// configFailedView is any other error of an apply, as writeErr answers it
// ({"error"}, the store busy's 409 included), with the labels of the feeds
// and branches deleted before it stopped: they stand.
type configFailedView struct {
	Error   string   `json:"error"`
	Deleted []string `json:"deleted,omitempty"`
}

// configAppliedView is the apply's 200: how many feeds and branches step 2
// deleted, and how many other changes step 3 wrote.
type configAppliedView struct {
	Deleted int `json:"deleted"`
	Applied int `json:"applied"`
}

// getConfig answers GET /api/config: the store's document, in a read
// session.
func getConfig(w http.ResponseWriter, r *http.Request) {
	var doc configDoc
	err := withDBCtx(r.Context(), false, func(ctx context.Context, db *DB) (err error) {
		doc, err = buildConfigDoc(ctx, db, true)
		return err
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	text, err := editorDocYAML(&doc)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, configDocView{YAML: string(text)})
}

// postConfigPlan answers POST /api/config/plan. It writes nothing.
func postConfigPlan(w http.ResponseWriter, r *http.Request) {
	var req configPlanRequest
	if !decodeJSONUpTo(w, r, &req, maxEditBody, editTooLarge("the document"), json.RejectUnknownMembers(true)) ||
		!editDocsFit(w, req.Base, req.YAML) {
		return
	}
	base, mine, ok := decodeEditPair(w, req.Base, req.YAML)
	if !ok {
		return
	}
	p, err := planConfigEdit(r.Context(), base, mine)
	if err != nil {
		// A plan comes with configErrors (its Merged is what they point
		// into), never as a success.
		if v, ok := editErrorsView(err, []byte(req.YAML), mine, p); ok {
			writeJSON(w, http.StatusBadRequest, v)
			return
		}
		writeErr(w, r, err)
		return
	}
	view, err := planView(p)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// postConfigApply answers POST /api/config/apply: 200 once the confirmed
// list is applied, or the error writeApplyErr answers. The apply runs
// without the request's cancellation (D204; D50, as deleteFeed
// and deleteCategory run theirs): a reload, a closed tab or a proxy's read
// timeout would otherwise stop it between a feed's deletion batches, or roll
// back step 3, leaving deletions done and the rest of the confirmed list not
// applied. WithoutCancel keeps the context's values, so the remote mark
// still holds for every check.
func postConfigApply(w http.ResponseWriter, r *http.Request) {
	var req configApplyRequest
	if !decodeJSONUpTo(w, r, &req, maxEditBody, editTooLarge("the document"), json.RejectUnknownMembers(true)) ||
		!editDocsFit(w, req.Base, req.YAML) {
		return
	}
	if req.Plan == "" {
		writeErrStatus(w, http.StatusBadRequest, "plan is required: the fingerprint of the list POST /api/config/plan answered")
		return
	}
	base, mine, ok := decodeEditPair(w, req.Base, req.YAML)
	if !ok {
		return
	}
	res, err := applyConfigPlan(context.WithoutCancel(r.Context()), base, mine, req.Plan)
	if res == nil {
		res = &configApplied{}
	}
	if err != nil {
		writeApplyErr(w, r, res, err, []byte(req.YAML), mine)
		return
	}
	writeJSON(w, http.StatusOK, configAppliedView{Deleted: len(res.Deleted), Applied: len(res.Applied)})
}

// writeApplyErr answers an apply that stopped with err, res being what it
// did (its Deleted stand). In this order:
//   - 400 for an edit the operator must fix, which an end state that fails
//     validation is even when the store also moved (configErrors is checked
//     before errPlanMoved, which it may come wrapped with);
//   - 409 with the new list when the store moved;
//   - 500 when it moved and there is no list to show (planning again failed:
//     a store error), never a nil plan dereferenced; the store busy stays
//     writeErr's 409, which has no changes;
//   - any other error as writeErr classifies it (errStatus).
//
// Every one carries the labels of the feeds and branches deleted before it
// stopped. On the last two, the cause is a failure, and the client may be
// gone (the apply outlives its request): the labels are logged at WARN as
// well, and a branch deletion the failure cut partway adds to the error,
// and to the WARN line, how to finish it (cutHint).
func writeApplyErr(w http.ResponseWriter, r *http.Request, res *configApplied, err error, mineYAML []byte, mine *configDoc) {
	deleted := deletedLabels(res.Deleted)
	if v, ok := editErrorsView(err, mineYAML, mine, res.Plan); ok {
		v.Deleted = deleted
		writeJSON(w, http.StatusBadRequest, v)
		return
	}
	moved := errors.Is(err, errPlanMoved)
	if moved && res.Plan != nil {
		view, verr := planView(res.Plan)
		if verr == nil {
			writeJSON(w, http.StatusConflict, configMovedView{configPlanView: view, Error: errPlanMoved.Error(), Deleted: deleted})
			return
		}
		err = verr
	}
	var status int
	var msg string
	if moved && !errors.Is(err, os.ErrExist) {
		slog.Error("config apply: no list to show", "method", r.Method, "path", r.URL.Path, "err", err)
		status, msg = http.StatusInternalServerError, err.Error()
	} else {
		status, msg = errStatus(r, err)
	}
	cut := cutHints(res.Cut)
	if len(cut) > 0 {
		msg += "\n" + strings.Join(cut, "\n")
	}
	if len(deleted) > 0 || len(cut) > 0 {
		slog.Warn("config apply: stopped after deleting", "deleted", deleted, "cut", cut, "status", status, "err", err)
	}
	writeJSON(w, status, configFailedView{Error: msg, Deleted: deleted})
}

// editDocsFit answers 413 and reports false when baseYAML or mineYAML, a
// request's two documents, is over maxEditDoc, naming the limit
// (D223).
func editDocsFit(w http.ResponseWriter, baseYAML, mineYAML string) bool {
	for _, d := range []struct{ name, text string }{{"the document", mineYAML}, {"the base document", baseYAML}} {
		if len(d.text) > maxEditDoc {
			writeErrStatus(w, http.StatusRequestEntityTooLarge, editTooLarge(d.name))
			return false
		}
	}
	return true
}

// decodeEditPair reads a request's two documents, the operator's first, and
// answers a document that does not decode itself: 400, one error, the
// operator's at its line, a base's named as the base's with no line (the
// client sent it back as the server wrote it, so a broken one is the
// client's).
func decodeEditPair(w http.ResponseWriter, baseYAML, mineYAML string) (base, mine *configDoc, ok bool) {
	mine, err := decodeEditDoc([]byte(mineYAML))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, yamlErrorsView(err, ""))
		return nil, nil, false
	}
	if base, err = decodeEditDoc([]byte(baseYAML)); err != nil {
		writeJSON(w, http.StatusBadRequest, yamlErrorsView(err, "the base document"))
		return nil, nil, false
	}
	return base, mine, true
}

// yamlErrorsView is one decode error as the 400's single error: a
// *yamlError at its line, anything else with none. in names the document
// when it is not the operator's text, and that one's error has no line: a
// line is shown against the operator's text, which the base's is not.
func yamlErrorsView(err error, in string) configErrorsView {
	e := configErrorView{Message: err.Error()}
	if ye, ok := errors.AsType[*yamlError](err); ok {
		e = configErrorView{Line: ye.Line, Message: ye.Msg}
	}
	if in != "" {
		e = configErrorView{Message: in + ": " + e.Message}
	}
	return newErrorsView([]configErrorView{e})
}

// errorLinesBudget bounds the bytes of the operator's text editErrorsView
// spends finding the errors' lines. An error past the budget keeps its
// message, which names its entry, with no line. The first budget/size errors
// get lines: about 55 for a 300 KB document, and 100 or more only up to about
// 160 KB. It dates from when lineOfError parsed the whole text for each
// error, so that lines for every error of a long document with many cost
// their product (an 8 MiB body of thousands of broken entries: minutes);
// lineOfError now parses it once per request.
const errorLinesBudget = 16 << 20

// editErrorsView is the 400 for err when the operator must fix the edit: the
// end state's configErrors (or the merge's, an id listed twice), each at the
// line of mineYAML (mine as decoded) that its pointer into p's merged
// document concerns (lineOfError; 0 when mine holds no such entry, or past
// errorLinesBudget), or another validation error (a member drr keeps nothing
// in, a base that names an id twice, a write's own check refusing), with no
// line. ok is false for any other error.
func editErrorsView(err error, mineYAML []byte, mine *configDoc, p *configPlan) (configErrorsView, bool) {
	var es []configErrorView
	if ces, ok := errors.AsType[configErrors](err); ok && len(ces) > 0 {
		lined := errorLinesBudget / max(len(mineYAML), 1)
		var lineOf func(pointer string) int
		if p != nil {
			lineOf = lineOfError(mineYAML, mine, &p.Merged)
		}
		for i, e := range ces {
			line := 0
			if lineOf != nil && i < lined {
				line = lineOf(e.Pointer)
			}
			es = append(es, configErrorView{Line: line, Message: e.Msg})
		}
	} else if errors.Is(err, errValidation) {
		es = []configErrorView{{Message: err.Error()}}
	} else {
		return configErrorsView{}, false
	}
	return newErrorsView(es), true
}

// newErrorsView is the 400 for es, its error the errors one per line, each
// after its line number when it has one.
func newErrorsView(es []configErrorView) configErrorsView {
	lines := make([]string, len(es))
	for i, e := range es {
		lines[i] = e.Message
		if e.Line > 0 {
			lines[i] = fmt.Sprintf("line %d: %s", e.Line, e.Message)
		}
	}
	return configErrorsView{Error: strings.Join(lines, "\n"), Errors: es}
}

// planView is p on the wire.
func planView(p *configPlan) (configPlanView, error) {
	base, err := editorDocYAML(&p.Store)
	if err != nil {
		return configPlanView{}, err
	}
	v := configPlanView{Changes: make([]configChangeView, 0, len(p.Changes)), Base: string(base), Plan: p.Fingerprint}
	for i := range p.Changes {
		v.Changes = append(v.Changes, changeView(&p.Changes[i]))
	}
	for _, c := range p.Conflicts {
		v.Conflicts = append(v.Conflicts, configConflictView{
			Kind: c.Kind, Key: c.Key, Label: c.Label, Field: c.Field, Mine: c.Mine, Store: c.Store, Text: conflictText(c),
		})
	}
	if len(p.Conflicts) > 0 {
		merged, err := mergedYAML(p)
		if err != nil {
			return configPlanView{}, err
		}
		v.Merged = string(merged)
	}
	return v, nil
}

// changeView is c on the wire, with the words renderPlan writes for it
// (listChange): its line's, and a long text's line diff, which renderPlan
// writes under the line, so the dialog shows the terminal's text.
func changeView(c *configChange) configChangeView {
	text, diffs := listChange(c)
	v := configChangeView{Op: string(c.Op), Kind: c.Kind, Key: c.Key, Label: c.Label, Effects: c.Effects, Text: configChangeTextView(text)}
	for i, f := range c.Fields {
		v.Fields = append(v.Fields, configFieldView{Name: f.Name, Before: f.Before, After: f.After, Diff: diffs[i]})
	}
	if c.Cost != nil {
		v.Cost = new(configCostView(*c.Cost))
	}
	return v
}

// deletedLabels is each change's label (a feed's title, a branch's path) as
// the list writes a text in a list (displayText), nil for none.
func deletedLabels(cs []configChange) []string {
	var out []string
	for _, c := range cs {
		out = append(out, displayText(c.Label, true))
	}
	return out
}

// editorDocYAML is doc as the editor opens it: YAML under configEditHeader,
// the text drr store edit opens (editText). GET /api/config writes the
// store's document so, and a plan its next base, so the client can send
// either back as base.
func editorDocYAML(doc *configDoc) ([]byte, error) {
	return editText(doc, configEditHeader)
}
