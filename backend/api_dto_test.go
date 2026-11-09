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
	if want := `{"v":2,"instance":"","gen":0,"rgen":0,"fetched_at":0,"last_id":-1,"feeds":{},"saved":[],"sf":[],"watch":{},"categories":{},"uncategorized":{"total":0,"unread":0,"ut":[0,0,0,0,0]},"csort":false,"cgen":0,"tgen":0,"rprof":false}`; empty != want {
		t.Errorf("empty state = %s, want %s", empty, want)
	}
	full := enc(stateWireOf(engine.State{
		Settings: engine.Settings{Instance: "abc", Gen: 3, RGen: 4, FetchedAt: 5, Profile: "zzprofile"},
		LastID:   9,
		Feeds:    []engine.StateFeed{{ID: 7, Title: "T", URL: "https://x.example/f", Total: 2, Unread: 1, UT: engine.Buckets{0, 0, 0, 1, 0}}},
		Saved:    []int64{9, 2},
		Watch:    []engine.WatchRule{{Name: "r", Spec: "title=/zzsecret/", Since: 6, Total: 2, Unread: 1, UT: engine.Buckets{1}}},
		Categories: []engine.Category{
			{ID: 3, Parent: engine.TopLevel, Name: "offers", Description: "zzdescription", Pos: 1, Total: 4, Unread: 2, Tier: new(engine.TierMust), UT: engine.Buckets{0, 1, 0, 0, 1}},
			{ID: 5, Parent: 3, Name: "shoes", Total: 1},
		},
		Uncategorized: engine.Category{ID: engine.NoCategory, Total: 7, Unread: 6, UT: engine.Buckets{2, 1, 1, 1, 1}},
	}, procState{}))
	for _, frag := range []string{
		`"feeds":{"7":{"title":"T","url":"https://x.example/f","tag":"","nt":false,"exp":0,"wm":0,"ferr":"","last_ok":0,"fail_streak":0,"last_new":0,"cb":0,"ab":0,"total":2,"unread":1,"ut":[0,0,0,1,0]}}`,
		`"saved":[9,2]`, `"watch":{"r":{"total":2,"unread":1,"ut":[1,0,0,0,0],"since":6}}`,
		`"categories":{"3":{"name":"offers","parent":-1,"pos":1,"total":4,"unread":2,"ut":[0,1,0,0,1]},"5":{"name":"shoes","parent":3,"pos":0,"total":1,"unread":0,"ut":[0,0,0,0,0]}}`,
		`"uncategorized":{"total":7,"unread":6,"ut":[2,1,1,1,1]}`,
		// D189: rprof says whether a profile is set; the profile's
		// text is management data and never ships here.
		`"rprof":true}`,
	} {
		if !strings.Contains(full, frag) {
			t.Errorf("state %s lacks %s", full, frag)
		}
	}
	if strings.Contains(full, "zzdescription") {
		t.Errorf("a category description reached the wire: %s", full)
	}
	if strings.Contains(full, "zzprofile") {
		t.Errorf("the relevance profile reached the wire: %s", full)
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
	// A card's tier is always present: null when unscored, and skip's 0 is a
	// value, never omitted (D189).
	page.At = &engine.Card{ID: 0, Feed: 3, W: 10}
	page.Cards = []engine.Card{*page.At, {ID: 1, Feed: 3, W: 11, Tier: new(0)}, {ID: 2, Feed: 3, W: 12, Tier: new(3)}}
	if got, want := enc(listAtWireOf(page)), `{"gen":1,"rgen":2,"cards":[{"id":0,"f":3,"w":10,"t":"","read":false,"tier":null},{"id":1,"f":3,"w":11,"t":"","read":false,"tier":0},{"id":2,"f":3,"w":12,"t":"","read":false,"tier":3}],"at":{"id":0,"f":3,"w":10,"t":"","read":false,"tier":null},"more_older":false,"more_newer":false,"newer_unread":0}`; got != want {
		t.Errorf("at= page = %s, want %s", got, want)
	}
	if got, want := enc(setLaneWireOf(engine.SetPage{Truncated: true})), `{"gen":0,"rgen":0,"cards":[],"truncated":true}`; got != want {
		t.Errorf("set lane = %s, want %s", got, want)
	}
	if got, want := enc(markWireOf(engine.MarkResult{RGen: 8})), `{"rgen":8,"changed":[],"unread":{},"ut":{},"watch":{},"wut":{},"cat":{},"cut":{}}`; got != want {
		t.Errorf("mark = %s, want %s", got, want)
	}
	mark := engine.MarkResult{RGen: 9, Changed: []int64{4},
		Unread: map[int]int64{7: 3}, UT: map[int]engine.Buckets{7: {0, 0, 1, 1, 1}},
		Watch: map[string]int64{"r": 1}, WatchUT: map[string]engine.Buckets{"r": {1}},
		Categories: map[int64]int64{engine.NoCategory: 2}, CatUT: map[int64]engine.Buckets{engine.NoCategory: {0, 2}}}
	if got, want := enc(markWireOf(mark)), `{"rgen":9,"changed":[4],"unread":{"7":3},"ut":{"7":[0,0,1,1,1]},"watch":{"r":1},"wut":{"r":[1,0,0,0,0]},"cat":{"-1":2},"cut":{"-1":[0,2,0,0,0]}}`; got != want {
		t.Errorf("mark = %s, want %s", got, want)
	}
}
