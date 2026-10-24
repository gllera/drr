package main

import (
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The converters keep D56's presence rules at their zero values: every array
// and map is [] or {}, never null; at= carries at (null) and newer_unread
// (0); before= carries neither; after= carries newer_unread even at 0; a
// titleless card says "t": "". A rule's spec never reaches the wire.
func TestWireConverters(t *testing.T) {
	enc := func(v any) string {
		t.Helper()
		b, err := jsonx.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	empty := enc(stateWireOf(engine.State{LastID: -1}, procState{}))
	if want := `{"v":2,"instance":"","gen":0,"rgen":0,"fetched_at":0,"last_id":-1,"feeds":{},"saved":[],"sf":[],"watch":{},"categories":{},"uncategorized":{"total":0,"unread":0},"csort":false,"cgen":0}`; empty != want {
		t.Errorf("empty state = %s, want %s", empty, want)
	}
	full := enc(stateWireOf(engine.State{
		Instance: "abc", Gen: 3, RGen: 4, FetchedAt: 5,
		LastID: 9,
		Feeds:  []engine.StateFeed{{ID: 7, Title: "T", URL: "https://x.example/f", Total: 2, Unread: 1}},
		Saved:  []int64{9, 2},
		Watch:  []engine.WatchRule{{Name: "r", Spec: "title=/zzsecret/", Since: 6, Total: 2, Unread: 1}},
		Categories: []engine.Category{
			{ID: 3, Parent: engine.TopLevel, Name: "offers", Description: "zzdescription", Pos: 1, Total: 4, Unread: 2},
			{ID: 5, Parent: 3, Name: "shoes", Total: 1},
		},
		Uncategorized: engine.Category{ID: engine.NoCategory, Total: 7, Unread: 6},
	}, procState{}))
	for _, frag := range []string{
		`"feeds":{"7":{"title":"T","url":"https://x.example/f","tag":"","nt":false,"exp":0,"wm":0,"ferr":"","last_ok":0,"fail_streak":0,"last_new":0,"cb":0,"ab":0,"total":2,"unread":1}}`,
		`"saved":[9,2]`, `"watch":{"r":{"total":2,"unread":1,"since":6}}`,
		`"categories":{"3":{"name":"offers","parent":-1,"pos":1,"total":4,"unread":2},"5":{"name":"shoes","parent":3,"pos":0,"total":1,"unread":0}}`,
		`"uncategorized":{"total":7,"unread":6}`,
	} {
		if !strings.Contains(full, frag) {
			t.Errorf("state %s lacks %s", full, frag)
		}
	}
	if strings.Contains(full, "zzdescription") {
		t.Errorf("a category description reached the wire: %s", full)
	}
	if strings.Contains(full, "zzsecret") {
		t.Errorf("a rule's spec reached the wire: %s", full)
	}
	page := engine.Page{Gen: 1, RGen: 2}
	if got, want := enc(listAtWireOf(page)), `{"gen":1,"rgen":2,"cards":[],"at":null,"more_older":false,"more_newer":false,"newer_unread":0}`; got != want {
		t.Errorf("at= page = %s, want %s", got, want)
	}
	if got, want := enc(listPageWireOf(page, false)), `{"gen":1,"rgen":2,"cards":[],"more_older":false,"more_newer":false}`; got != want {
		t.Errorf("before= page = %s, want %s", got, want)
	}
	if got, want := enc(listPageWireOf(page, true)), `{"gen":1,"rgen":2,"cards":[],"more_older":false,"more_newer":false,"newer_unread":0}`; got != want {
		t.Errorf("after= page = %s, want %s", got, want)
	}
	page.At = &engine.Card{ID: 0, Feed: 3, W: 10}
	page.Cards = []engine.Card{*page.At}
	if got, want := enc(listAtWireOf(page)), `{"gen":1,"rgen":2,"cards":[{"id":0,"f":3,"w":10,"t":"","read":false}],"at":{"id":0,"f":3,"w":10,"t":"","read":false},"more_older":false,"more_newer":false,"newer_unread":0}`; got != want {
		t.Errorf("at= page = %s, want %s", got, want)
	}
	if got, want := enc(setLaneWireOf(engine.SetPage{Truncated: true})), `{"gen":0,"rgen":0,"cards":[],"truncated":true}`; got != want {
		t.Errorf("set lane = %s, want %s", got, want)
	}
	if got, want := enc(markWireOf(engine.MarkResult{RGen: 8})), `{"rgen":8,"changed":[],"unread":{},"watch":{},"cat":{}}`; got != want {
		t.Errorf("mark = %s, want %s", got, want)
	}
}
