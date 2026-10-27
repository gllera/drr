package doctor

import (
	"slices"
	"testing"

	"drr/mod"
)

// D176: spec §4's table from a fallback's reason to its likely cause,
// every row, with the next step for each.
func TestFallbackCause(t *testing.T) {
	for _, tc := range []struct {
		kind, reason string
		cause, next  string
	}{
		{mod.NoteExcerpt, "HTTP 403", causeBlocked, nextBlocked},
		{mod.NoteExcerpt, "HTTP 429", causeBlocked, nextBlocked},
		{mod.NoteExcerpt, "HTTP 404", causeGone, nextGone},
		{mod.NoteExcerpt, "HTTP 410", causeGone, nextGone},
		{mod.NoteExcerpt, "timeout", causeDown, nextDown},
		{mod.NoteExcerpt, "network error", causeDown, nextDown},
		{mod.NoteExcerpt, "selector matched nothing", causeMarkup, nextMarkup},
		{mod.NoteExcerpt, "no article found", causeNoStory, nextNoStory},
		{mod.NoteExcerpt, "no link", causeNoLink, nextNoLink},
		// truncated has one cause whatever its reason says.
		{mod.NoteTruncated, "page longer than maxbody", causeTruncated, nextTruncated},
		{mod.NoteTruncated, "", causeTruncated, nextTruncated},
		// Reasons the table does not name, and the kinds it does not cover.
		{mod.NoteExcerpt, "HTTP 500", "", ""},
		{mod.NoteExcerpt, "unreadable page", "", ""},
		{mod.NoteExcerpt, "blocked address", "", ""},
		{mod.NoteExcerpt, "page refused by the parser guard", "", ""},
		{mod.NoteExcerpt, "", "", ""},
		{mod.NoteAIFailed, "HTTP 403", "", ""},
		{mod.NoteStripHeld, "removal too large", "", ""},
		{mod.NoteSelfhostKept, "kept 5 remote images", "", ""},
	} {
		cause, next := FallbackCause(tc.kind, tc.reason)
		if cause != tc.cause || next != tc.next {
			t.Errorf("FallbackCause(%q, %q) = %q, %q; want %q, %q", tc.kind, tc.reason, cause, next, tc.cause, tc.next)
		}
		if (cause == "") != (next == "") {
			t.Errorf("FallbackCause(%q, %q): a cause without a next step, or the reverse", tc.kind, tc.reason)
		}
	}
}

func TestTopReason(t *testing.T) {
	for _, tc := range []struct {
		reasons map[string]int
		want    string
	}{
		{nil, ""},
		{map[string]int{"": 4}, ""},
		{map[string]int{"": 4, "HTTP 403": 1}, "HTTP 403"}, // an empty reason is passed over
		{map[string]int{"timeout": 2, "HTTP 403": 3}, "HTTP 403"},
		{map[string]int{"timeout": 2, "HTTP 403": 2}, "HTTP 403"}, // a tie goes by the text
	} {
		if got := TopReason(tc.reasons); got != tc.want {
			t.Errorf("TopReason(%v) = %q, want %q", tc.reasons, got, tc.want)
		}
	}
}

// A fallback finding carries its top reason's cause and next step.
// A cause's row counts every item whose reason shares it, not the top
// reason's alone (D176): 404 and 410 are both the page gone, a
// timeout and a network error both the site down; another cause's items and
// an empty reason stay out.
func TestFallbacksCountTheWholeCauseRow(t *testing.T) {
	var notes [][]mod.Note
	for _, r := range []string{"HTTP 404", "HTTP 404", "HTTP 410", "HTTP 403", ""} {
		notes = append(notes, []mod.Note{{Kind: mod.NoteExcerpt, Reason: r}})
	}
	fs := Fallbacks(noteSamples(notes), 12)
	if len(fs) != 1 {
		t.Fatalf("findings = %+v", fs)
	}
	f := fs[0]
	reasons, n := f.CauseReasons()
	if f.Reason != "HTTP 404" || f.Cause != causeGone || f.CauseCount != 3 || n != 3 || !slices.Equal(reasons, []string{"HTTP 404", "HTTP 410"}) {
		t.Errorf("finding %+v, reasons %q n %d; want 404 and 410, 3 items", f, reasons, n)
	}

	down := Finding{Check: mod.NoteExcerpt, Reasons: map[string]int{"timeout": 2, "network error": 2, "HTTP 500": 5}, Reason: "network error", Cause: causeDown}
	if reasons, n := down.CauseReasons(); n != 4 || !slices.Equal(reasons, []string{"network error", "timeout"}) {
		t.Errorf("down: %q %d, want both reasons, 4 items", reasons, n)
	}
	// No cause: the top reason alone; no reason: nothing.
	if reasons, n := (Finding{Reasons: map[string]int{"HTTP 500": 4, "x": 1}, Reason: "HTTP 500"}).CauseReasons(); n != 4 || !slices.Equal(reasons, []string{"HTTP 500"}) {
		t.Errorf("no cause: %q %d", reasons, n)
	}
	if reasons, n := (Finding{Reasons: map[string]int{"": 4}}).CauseReasons(); n != 0 || reasons != nil {
		t.Errorf("no reason: %q %d", reasons, n)
	}
}

func TestFallbacksNameTheCause(t *testing.T) {
	notes := [][]mod.Note{
		{{Kind: mod.NoteExcerpt, Reason: "HTTP 403"}},
		{{Kind: mod.NoteExcerpt, Reason: "HTTP 403"}},
		{{Kind: mod.NoteExcerpt, Reason: "timeout"}},
		{{Kind: mod.NoteAIFailed, Reason: "bad-answer"}},
		{{Kind: mod.NoteAIFailed, Reason: "bad-answer"}},
		{{Kind: mod.NoteAIFailed, Reason: "bad-answer"}},
	}
	fs := Fallbacks(noteSamples(notes), 12)
	if len(fs) != 2 {
		t.Fatalf("findings = %+v", fs)
	}
	ai, ex := fs[0], fs[1]
	if ex.Check != mod.NoteExcerpt || ex.Reason != "HTTP 403" || ex.Cause != causeBlocked || ex.Next != nextBlocked {
		t.Errorf("excerpt finding = %+v", ex)
	}
	if ai.Check != mod.NoteAIFailed || ai.Reason != "bad-answer" || ai.Cause != "" || ai.Next != "" {
		t.Errorf("ai-failed finding = %+v", ai)
	}
}

// D172: the two reasons #readability gained for an answer that is not a
// page.
func TestFallbackCauseNewReasons(t *testing.T) {
	cause, next := FallbackCause(mod.NoteExcerpt, "not a web page")
	if cause != "the link is a file or media, not a page" || next != "Nothing to fix if the feed links files: acknowledge it with ok=<feed>:excerpt." {
		t.Errorf("not a web page = %q, %q", cause, next)
	}
	cause, next = FallbackCause(mod.NoteExcerpt, "challenge page")
	if wc, wn := FallbackCause(mod.NoteExcerpt, "HTTP 403"); cause != wc || next != wn || cause == "" {
		t.Errorf("challenge page = %q, %q; want HTTP 403's %q, %q", cause, next, wc, wn)
	}
}
