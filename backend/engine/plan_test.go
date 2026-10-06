package engine

import (
	"strings"
	"testing"
)

// The plan gate (spec §8): each query shape uses its named index. These run
// the production SQL constants, so a rewrite that loses the index fails here.

func TestPlanFeedsSavedJoinUsesArticlesSaved(t *testing.T) {
	s := openT(t, Options{})
	if plan := planOf(t, s, feedsSQL); !strings.Contains(plan, "articles_saved") {
		t.Errorf("Feeds() plan does not use articles_saved:\n%s", plan)
	}
}

func TestPlanExpiryUsesArticlesFeed(t *testing.T) {
	s := openT(t, Options{})
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{
		"probe":        {expireProbeSQL, []any{1, 5}},
		"ranged":       {expireBelowSQL, []any{1, 9, 7}},
		"whole window": {expireAllSQL, []any{1, 7}},
	} {
		if plan := planOf(t, s, q.sql, q.args...); !strings.Contains(plan, "articles_feed") {
			t.Errorf("expiry %s plan does not use articles_feed:\n%s", name, plan)
		}
	}
}

func TestPlanHitDeleteAndMarkUseTheWatchHitsKey(t *testing.T) {
	s := openT(t, Options{})
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{
		"per-article hit delete": {deleteHitsSQL, []any{3}},
		"mark's hit update":      {markHitsSQL, []any{1, "[1,2]", 1}},
	} {
		if plan := planOf(t, s, q.sql, q.args...); !strings.Contains(plan, "watch_hits USING PRIMARY KEY") {
			t.Errorf("%s plan does not use the watch_hits primary key:\n%s", name, plan)
		}
	}
}

func TestPlanSaveMaxUsesArticlesSaved(t *testing.T) {
	s := openT(t, Options{})
	if plan := planOf(t, s, saveSQL, 3); !strings.Contains(plan, "articles_saved") {
		t.Errorf("the save's max(saved) plan does not use articles_saved:\n%s", plan)
	}
}
