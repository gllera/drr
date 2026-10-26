package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/ingest"
)

func TestParseCheckupURL(t *testing.T) {
	p, err := parseCheckupURL("checkup:")
	if err != nil || p.Day != time.Monday || p.Hour != 7 || p.Min != 0 || len(p.OK) != 0 {
		t.Fatalf("defaults: %+v, %v", p, err)
	}
	p, err = parseCheckupURL("checkup:?day=sun&at=23:59")
	if err != nil || p.Day != time.Sunday || p.Hour != 23 || p.Min != 59 {
		t.Fatalf("day and at: %+v, %v", p, err)
	}
	p, err = parseCheckupURL("checkup:?ok=44:thin,x:failing")
	want := []checkupAck{{FeedID: 44, IsFeed: true, Check: "thin"}, {Tag: "x", Check: "failing"}}
	if err != nil || len(p.OK) != 2 || p.OK[0] != want[0] || p.OK[1] != want[1] {
		t.Fatalf("ok: %+v, %v", p.OK, err)
	}
	for _, c := range []struct{ raw, want string }{
		{"checkup:?day=moon", "day"},
		{"checkup:?at=7", "at"},
		{"checkup:?at=24:00", "at"},
		{"checkup:?at=-1:00", "at"},
		{"checkup:?at=07:-1", "at"},
		{"checkup:?at=-1:-1", "at"},
		{"checkup:?at=7:00", "at"},
		{"checkup:?at=07:60", "at"},
		{"checkup:?day=mon&day=tue", "times"},
		{"checkup:?ok=44:bogus", "bogus"},
		{"checkup:?ok=44", "ok"},
		{"checkup:?ok=044:thin", "leading zero"},
		{"checkup:?ok=,", "empty"},
		{"checkup:?foo=1", "unknown key"},
		{"https://example.com/", "checkup:"},
	} {
		if _, err := parseCheckupURL(c.raw); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one naming %q", c.raw, err, c.want)
		}
	}
}

func TestCheckupDue(t *testing.T) {
	p := checkupParams{Day: time.Monday, Hour: 7}
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ now, want string }{
		{"2026-10-28 10:00", "2026-10-26 07:00"}, // a Wednesday
		{"2026-10-26 06:59", "2026-10-19 07:00"},
		{"2026-10-26 07:00", "2026-10-26 07:00"},
	} {
		if got := checkupDue(p, at(c.now)); !got.Equal(at(c.want)) {
			t.Errorf("due at %s = %v, want %s", c.now, got, c.want)
		}
	}
	if got := checkupNextDue(p, at("2026-10-26 07:00")); !got.Equal(at("2026-11-02 07:00")) {
		t.Errorf("next due = %v", got)
	}
	if checkupCheckpointName(7) != "checkup-7" {
		t.Error("checkpoint name")
	}
}

func TestCheckupFeedValidation(t *testing.T) {
	refs := pipeRefs{recipes: map[string]Recipe{}, transforms: map[string]string{}}
	if err := normalizeFeed(&Feed{Title: "C", URL: "checkup:", Ingest: ingest.Checkup}, refs); err != nil {
		t.Fatalf("valid checkup feed: %v", err)
	}
	for _, c := range []struct {
		name string
		f    *Feed
		want string
	}{
		{"summarize", &Feed{Title: "C", URL: "checkup:", Ingest: ingest.Checkup, Summarize: true}, "summarize is not allowed"},
		{"checkup url on #feed", &Feed{Title: "C", URL: "checkup:"}, "#checkup"},
		{"web url", &Feed{Title: "C", URL: "https://example.com/f.xml", Ingest: ingest.Checkup}, "checkup:"},
		{"bad url", &Feed{Title: "C", URL: "checkup:?day=moon", Ingest: ingest.Checkup}, "day"},
	} {
		if err := normalizeFeed(c.f, refs); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one naming %q", c.name, err, c.want)
		}
	}
	if !validFeedURL("checkup:?day=fri") || validFeedURL("checkup:?day=moon") {
		t.Error("validFeedURL on checkup URLs")
	}
	if _, err := validateIngest("#checkup"); err != nil {
		t.Errorf("validateIngest: %v", err)
	}
}

func TestAcksJoinAcrossCheckupFeeds(t *testing.T) {
	db, _ := setupTestDB(t)
	read := func() []checkupAck {
		var acks []checkupAck
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			var err error
			acks, err = checkupAcks(ctx, db)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return acks
	}
	seedFeed(t, db, &Feed{Title: "W", URL: "http://x/w"})
	if got := read(); len(got) != 0 {
		t.Fatalf("no checkup feed: %+v", got)
	}
	seedFeed(t, db, &Feed{Title: "C1", URL: "checkup:?ok=44:thin", Ingest: ingest.Checkup})
	seedFeed(t, db, &Feed{Title: "C2", URL: "checkup:?day=fri&ok=x:failing,9:quiet", Ingest: ingest.Checkup})
	// A feed with a checkup URL but another ingest is not a checkup feed.
	seedFeed(t, db, &Feed{Title: "N", URL: "checkup:?ok=1:thin"})
	want := []checkupAck{
		{FeedID: 44, IsFeed: true, Check: "thin"},
		{Tag: "x", Check: "failing"},
		{FeedID: 9, IsFeed: true, Check: "quiet"},
	}
	if got := read(); !slices.Equal(got, want) {
		t.Fatalf("joined acks = %+v, want %+v", got, want)
	}
}
