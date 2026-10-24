package main

import (
	"encoding/json/jsontext"
	"math"
	"net/http"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The category admin routes and the overview's category blocks
// (D136, the categories design §6.1).

func TestCategoryRoutes(t *testing.T) {
	setupTestDB(t)
	mux := newMux()
	rec := doReq(t, mux, "POST", "/api/categories", `{"name":"science","description":"Research"}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"id":0}` {
		t.Fatalf("POST = %d %s, want the id 0 (a body with no parent is top level)", rec.Code, rec.Body)
	}
	rec = doReq(t, mux, "POST", "/api/categories", `{"parent":0,"name":" space ","description":"Rockets"}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"id":1}` {
		t.Fatalf("POST child = %d %s", rec.Code, rec.Body)
	}
	if rec = doReq(t, mux, "POST", "/api/categories", `{"parent":0,"name":"planets"}`); rec.Code != http.StatusOK {
		t.Fatalf("POST second child = %d %s", rec.Code, rec.Body)
	}
	// Siblings are alphabetical (D139): planets before space.
	if rec = doReq(t, mux, "PUT", "/api/categories/1", `{"description":"Telescopes"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
	}
	got := categoryLs(t)
	if len(got) != 3 || got[1].Path != "science/planets" || got[1].Pos != 0 ||
		got[2].Path != "science/space" || got[2].Description != "Telescopes" || got[2].Pos != 1 {
		t.Fatalf("after the writes, ls = %+v (the name was trimmed)", got)
	}
	rec = doReq(t, mux, "DELETE", "/api/categories/0", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"deleted","hits":0}` {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if got = categoryLs(t); len(got) != 0 {
		t.Fatalf("after DELETE, ls = %+v", got)
	}
}

func TestCategoryRouteStatuses(t *testing.T) {
	setupTestDB(t)
	mux := newMux()
	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"a"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/categories", `{"name":"a/b"}`, 400},
		{"POST", "/api/categories", `{"name":""}`, 400},
		{"POST", "/api/categories", `{"name":"` + strings.Repeat("x", 65) + `"}`, 400},
		{"POST", "/api/categories", `{"name":"ok","description":"` + strings.Repeat("x", 601) + `"}`, 400},
		{"POST", "/api/categories", `{"name":"A"}`, 400}, // a sibling, ignoring case
		{"POST", "/api/categories", `{"name":"x","parent":9}`, 404},
		{"POST", "/api/categories", `not json`, 400},
		{"PUT", "/api/categories/0", `{"name":"b/c"}`, 400},
		{"PUT", "/api/categories/0", `{"name":"b"}`, 200},
		{"PUT", "/api/categories/9", `{"name":"b"}`, 404},
		{"PUT", "/api/categories/x", `{"name":"b"}`, 400},
		{"DELETE", "/api/categories/9", "", 404},
		{"DELETE", "/api/categories/-1", "", 400},
		{"DELETE", "/api/categories/x", "", 400},
	} {
		if rec := doReq(t, mux, tc.method, tc.path, tc.body); rec.Code != tc.want {
			t.Errorf("%s %s %s = %d (%s), want %d", tc.method, tc.path, tc.body, rec.Code, rec.Body, tc.want)
		}
	}
	rec := doReq(t, mux, "POST", "/api/categories", `{"name":"a/b"}`)
	if !strings.Contains(rec.Body.String(), `category name \"a/b\" must not contain \"/\"`) {
		t.Errorf("the 400's message = %s", rec.Body)
	}
}

// A negative id names no branch (the sentinel -1 is No category): PUT and
// DELETE refuse it alike with a 400 before the store is touched (D136). The
// refusal comes from updateCategory/removeCategory, so it goes through
// writeErr and is logged with its path under D113, as a source refusal is
// (D145).
func TestCategoryRoutesRefuseANegativeID(t *testing.T) {
	setupTestDB(t)
	mux := newMux()
	logs := captureLogs(t)
	for _, method := range []string{"PUT", "DELETE"} {
		for _, id := range []string{"-1", "-2"} {
			body := ""
			if method == "PUT" {
				body = `{"name":"x"}`
			}
			rec := doReq(t, mux, method, "/api/categories/"+id, body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"category id must be 0 or greater"`) {
				t.Errorf("%s /api/categories/%s = %d %s, want a 400 naming the rule", method, id, rec.Code, rec.Body)
			}
		}
	}
	for _, want := range []string{"admin api error", "path=/api/categories/-1", "category id must be 0 or greater"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the refused id's log lacks %q:\n%s", want, logs)
		}
	}
}

func TestCategoryRoutesAnswer409WhenTheStoreIsBusy(t *testing.T) {
	setupTestDB(t)
	mux := newMux()
	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"a"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	release := holdStoreLock(t)
	defer release()
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/categories", `{"name":"b"}`},
		{"PUT", "/api/categories/0", `{"name":"c"}`},
		{"DELETE", "/api/categories/0", ""},
	} {
		if rec := doReq(t, mux, tc.method, tc.path, tc.body); rec.Code != http.StatusConflict {
			t.Errorf("%s %s while locked = %d (%s), want 409", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
}

// A branch with more hits than one session's budget is deleted in several
// sessions of its own, and the confirmation sums them.
func TestDeleteCategoryRunsInBudgetedSessions(t *testing.T) {
	sortFixture(t, 7, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	if _, err := newTestSorter(t, fake.srv.URL, 10).round(ctx, 0, math.MaxInt64, 10); err != nil {
		t.Fatal(err)
	}
	old := categoryBatchBudget
	categoryBatchBudget = 2
	t.Cleanup(func() { categoryBatchBudget = old })
	between := 0
	betweenCategoryBatches = func() { between++ }
	t.Cleanup(func() { betweenCategoryBatches = nil })
	rec := doReq(t, newMux(), "DELETE", "/api/categories/0", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"deleted","hits":7}` {
		t.Fatalf("DELETE = %d %s, want 7 hits", rec.Code, rec.Body)
	}
	// 7 hits at 2 a session: three sessions that left rows, then a fourth.
	if between != 3 {
		t.Fatalf("%d sessions ended before the last, want 3", between)
	}
	rec = doReq(t, newMux(), "GET", "/api/overview", "")
	var ov overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Categories) != 0 || ov.Uncategorized.Total != 7 || ov.Uncategorized.Unread != 7 {
		t.Fatalf("overview after = %+v / %+v, want no branch and the 7 articles uncategorized", ov.Categories, ov.Uncategorized)
	}
}

func TestOverviewCarriesCategoriesAndSortingOff(t *testing.T) {
	sortFixture(t, 3, "science", "sport")
	desc := "Research and discoveries"
	if err := updateCategory(ctx, 0, engine.CategoryPatch{Description: &desc}); err != nil {
		t.Fatal(err)
	}
	if _, err := addCategory(ctx, engine.NewCategory{Parent: 0, Name: "space", Description: "Rockets"}); err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	var raw map[string]jsontext.Value
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	t.Logf("categories: %s\nuncategorized: %s\nsorting: %s", raw["categories"], raw["uncategorized"], raw["sorting"])
	var ov overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Categories) != 3 || ov.Categories[0].Name != "science" || ov.Categories[0].Description != "Research and discoveries" ||
		ov.Categories[1].Name != "space" || ov.Categories[1].Parent != 0 || ov.Categories[2].Name != "sport" {
		t.Fatalf("categories = %+v, want science, space, sport depth first with descriptions", ov.Categories)
	}
	if ov.Uncategorized != (countsWire{}) {
		t.Fatalf("uncategorized = %+v, want zero before any sort", ov.Uncategorized)
	}
	if ov.Sorting == nil || *ov.Sorting != (sortStatusView{}) {
		t.Fatalf("sorting = %+v, want enabled false and all zero without a sorter", ov.Sorting)
	}
}

func TestOverviewSortingUnderASorter(t *testing.T) {
	sortFixture(t, 2, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	setProcSorter(t, s)
	if _, err := allRound(t, s); err != nil {
		t.Fatal(err)
	}
	var ov overviewView
	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	sv := ov.Sorting
	if sv == nil || !sv.Enabled || sv.Model != "claude-haiku-5-5" || sv.LastOK == 0 || sv.Failures != 0 || sv.LastError != "" ||
		sv.ConfigError != "" || sv.Unsortable != 0 || sv.Calls != 1 || sv.InputTokens != 900 || sv.OutputTokens != 40 {
		t.Fatalf("sorting = %+v", sv)
	}
	if len(ov.Categories) != 1 || ov.Categories[0].Total != 2 || ov.Categories[0].Unread != 2 {
		t.Fatalf("categories = %+v, want offers with its 2 hits", ov.Categories)
	}
}

// A pos member is no longer a field of the body: the strict decoder refuses
// it with a 400 and nothing changes, while a name still works (D139).
func TestCategoryRouteRefusesPos(t *testing.T) {
	setupTestDB(t)
	mux := newMux()
	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"a"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"pos":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT pos = %d %s, want 400", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"name":"x","pos":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT name+pos = %d %s, want 400", rec.Code, rec.Body)
	}
	if got := categoryLs(t); len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("after the refusals, ls = %+v, want a unchanged", got)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"name":"x"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT name = %d %s", rec.Code, rec.Body)
	}
}
