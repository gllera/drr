package mod

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"drr/internal/jsonx"
)

// Tests for the processing notes on the pipe's item (D172).

func TestAddNoteOnePerStep(t *testing.T) {
	var i RawItem
	i.AddNote("#readability", NoteExcerpt, "HTTP 403")
	i.AddNote("#readability", NoteTruncated, "page longer than maxbody")
	if len(i.Notes) != 1 || i.Notes[0].Kind != "excerpt" {
		t.Fatalf("notes = %+v, want the first #readability note only", i.Notes)
	}
}

func TestAddNoteCaps(t *testing.T) {
	var i RawItem
	for n := 0; n < 9; n++ {
		i.AddNote("#s"+string(rune('0'+n)), NoteExcerpt, "r")
	}
	if len(i.Notes) != 8 {
		t.Fatalf("len = %d, want 8", len(i.Notes))
	}
	for _, n := range i.Notes {
		if n.Step == "#s8" {
			t.Fatal("the 9th note was kept")
		}
	}

	var j RawItem
	j.AddNote("#a", NoteExcerpt, strings.Repeat("é", 200))
	r := j.Notes[0].Reason
	if utf8.RuneCountInString(r) != 120 || !strings.HasSuffix(r, "…") {
		t.Fatalf("reason has %d runes, suffix ok = %v", utf8.RuneCountInString(r), strings.HasSuffix(r, "…"))
	}
}

func TestPageError(t *testing.T) {
	if got := PageError(nil); got != "" {
		t.Fatalf("PageError(nil) = %q", got)
	}
	notes := []Note{{"#ai", NoteAIFailed, "api"}, {"#readability", NoteExcerpt, "timeout"}}
	if got := PageError(notes); got != "timeout" {
		t.Fatalf("PageError = %q, want timeout", got)
	}
}

func TestLogFeed(t *testing.T) {
	ctx := context.Background()
	if logFeed(ctx) != nil {
		t.Fatal("unset logFeed is not nil")
	}
	if got := logFeed(WithLogFeed(ctx, 7)); got != 7 {
		t.Fatalf("logFeed = %v, want 7", got)
	}
}

// A replay logs the steps' fallbacks at the level it sets (D176); a
// fetch, which sets none, at WARN.
func TestLogLevel(t *testing.T) {
	if l := LogLevel(context.Background()); l != slog.LevelWarn {
		t.Errorf("default level = %v, want WARN", l)
	}
	if l := LogLevel(WithLogLevel(context.Background(), slog.LevelDebug)); l != slog.LevelDebug {
		t.Errorf("level = %v, want DEBUG", l)
	}
}

func TestNotesHiddenFromShellSteps(t *testing.T) {
	ctx := context.Background()
	orig := Note{"#readability", NoteExcerpt, "HTTP 403"}
	item := &RawItem{GUID: 1, Title: "t", Content: "c", Notes: []Note{orig}}

	if err := Process(ctx, "cat", item); err != nil {
		t.Fatal(err)
	}
	if len(item.Notes) != 1 || item.Notes[0] != orig {
		t.Fatalf("after cat: %+v", item.Notes)
	}

	forge := "printf '{\"guid\":1,\"title\":\"t\",\"content\":\"c\",\"link\":\"\",\"published\":null,\"raw\":null,\"notes\":[{\"step\":\"#x\",\"kind\":\"excerpt\",\"reason\":\"forged\"}]}'"
	if err := Process(ctx, forge, item); err != nil {
		t.Fatal(err)
	}
	if len(item.Notes) != 1 || item.Notes[0] != orig {
		t.Fatalf("after forging step: %+v", item.Notes)
	}

	b, err := jsonx.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, `"notes"`) || strings.Contains(s, `"Notes"`) {
		t.Fatalf("notes on the wire: %s", s)
	}
}
