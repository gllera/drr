package mod

import (
	"context"
	"log/slog"
	"unicode/utf8"
)

// Note records why a pipe step fell back on an item: #readability kept the
// feed's excerpt, #ai left the article as it was, and so on (D172).
// Notes travel with the item (RawItem.Notes) and never reach a shell step.
// The fetch stores only PageError(notes) in the article; a later plan records
// the rest.
//
// A note's Reason is a fixed phrase, never a URL, a query or an error's raw
// text.
type Note struct {
	Step   string `json:"step" jsonschema:"the pipe step that wrote the note, e.g. #readability"`
	Kind   string `json:"kind" jsonschema:"what happened: excerpt, truncated, ai-failed, strip-held or selfhost-kept"`
	Reason string `json:"reason" jsonschema:"a short fixed phrase saying why; no URL and no raw error text"`
}

// The kinds of note (D172).
const (
	NoteExcerpt      = "excerpt"       // the step could not get the page; the feed's excerpt stays
	NoteTruncated    = "truncated"     // the page was cut at its size limit
	NoteAIFailed     = "ai-failed"     // an #ai step failed; the article stays as it was
	NoteStripHeld    = "strip-held"    // a #strip step held back its removal
	NoteSelfhostKept = "selfhost-kept" // a #selfhost step kept a remote reference
)

const (
	maxNotes      = 8
	maxNoteReason = 120
)

// AddNote records a note on the item. A step keeps one note: a second note
// from the same step is dropped (a recipe's #readability plus the feed's own
// write once), as is any note past the 8th. A reason over 120 runes is cut to
// 119 plus an ellipsis.
func (i *RawItem) AddNote(step, kind, reason string) {
	if len(i.Notes) >= maxNotes {
		return
	}
	for _, n := range i.Notes {
		if n.Step == step {
			return
		}
	}
	if utf8.RuneCountInString(reason) > maxNoteReason {
		reason = string([]rune(reason)[:maxNoteReason-1]) + "…"
	}
	i.Notes = append(i.Notes, Note{Step: step, Kind: kind, Reason: reason})
}

// PageError is the reason of the first NoteExcerpt note, "" when there is
// none: the one note the fetch stores in the article.
func PageError(notes []Note) string {
	for _, n := range notes {
		if n.Kind == NoteExcerpt {
			return n.Reason
		}
	}
	return ""
}

type logFeedKey struct{}

// WithLogFeed returns ctx carrying the feed a step's WARN names as "feed"
// (an id or a label; the caller picks). Absent, logFeed reads back nil.
func WithLogFeed(ctx context.Context, feed any) context.Context {
	return context.WithValue(ctx, logFeedKey{}, feed)
}

// logFeed returns the value stamped by WithLogFeed, or nil when none is set.
func logFeed(ctx context.Context) any {
	return ctx.Value(logFeedKey{})
}

type logLevelKey struct{}

// WithLogLevel returns ctx under which the steps log their fallbacks (the
// WARNs a fetch writes for the operator) at level instead. A replay passes
// slog.LevelDebug (D176): its fallbacks are a recording's, not news.
func WithLogLevel(ctx context.Context, level slog.Level) context.Context {
	return context.WithValue(ctx, logLevelKey{}, level)
}

// LogLevel is the level of a step's fallback log under ctx: WithLogLevel's,
// else WARN.
func LogLevel(ctx context.Context) slog.Level {
	if l, ok := ctx.Value(logLevelKey{}).(slog.Level); ok {
		return l
	}
	return slog.LevelWarn
}
