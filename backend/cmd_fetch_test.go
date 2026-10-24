package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestNewFetchClientIdleConnTimeout verifies that the HTTP client/transport
// built for fetch cycles carries a finite IdleConnTimeout.  A zero timeout
// means the transport never closes idle connections on the client side, so
// in --interval mode each cycle would orphan a Transport whose readLoop
// goroutines keep sockets/FDs alive until the remote server closes them.
// 90 s matches the SSRF-guarded transport in mod/helper_ssrf.go.
func TestNewFetchClientIdleConnTimeout(t *testing.T) {
	c := newFetchClient(4)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport is %T, want *http.Transport", c.Transport)
	}
	if tr.IdleConnTimeout == 0 {
		t.Error("IdleConnTimeout is 0 (no client-side expiry); want a finite value (e.g. 90s)")
	}
	const want = 90 * time.Second
	if tr.IdleConnTimeout != want {
		t.Errorf("IdleConnTimeout = %v, want %v", tr.IdleConnTimeout, want)
	}
	// The connection pool is sized to the worker count so a burst of feed fetches
	// can reuse connections instead of exhausting file descriptors.
	if tr.MaxIdleConnsPerHost != 4 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 4 (== workers)", tr.MaxIdleConnsPerHost)
	}
	if tr.MaxConnsPerHost != 4 {
		t.Errorf("MaxConnsPerHost = %d, want 4 (== workers)", tr.MaxConnsPerHost)
	}
}

// filterTestFeeds is the fixture feed set for the include/exclude filter tests:
// a small hierarchical-tag store with an untagged feed and a `news2` decoy that
// must NOT match a `news` prefix selector.
func filterTestFeeds() map[int]*Feed {
	return map[int]*Feed{
		0: {id: 0, Tag: "news"},
		1: {id: 1, Tag: "news/tech"},
		2: {id: 2, Tag: "news2"}, // sibling that shares the "news" prefix but isn't under news/
		3: {id: 3, Tag: "sports"},
		4: {id: 4, Tag: ""}, // untagged
	}
}

func selectedIDs(feeds []*Feed) []int {
	ids := make([]int, len(feeds))
	for i, f := range feeds {
		ids[i] = f.id
	}
	sort.Ints(ids)
	return ids
}

func hasWarn(warnings []string, substr string) bool {
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

func TestMatchTagHierarchicalPrefix(t *testing.T) {
	cases := []struct {
		feedTag, sel string
		want         bool
	}{
		{"news", "news", true},           // exact
		{"news/tech", "news", true},      // child under the subtree
		{"news/world", "news", true},     // another child
		{"news2", "news", false},         // sibling sharing the prefix — the "/" guard rejects it
		{"news", "news/tech", false},     // parent is not matched by a child selector
		{"sports", "news", false},        // unrelated
		{"news/tech", "news/tech", true}, // exact deeper tag
	}
	for _, c := range cases {
		if got := matchTag(c.feedTag, c.sel); got != c.want {
			t.Errorf("matchTag(%q, %q) = %v, want %v", c.feedTag, c.sel, got, c.want)
		}
	}
}

func TestFeedFilterApply(t *testing.T) {
	t.Run("no selectors selects all feeds", func(t *testing.T) {
		sel, warns := feedFilter{}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{0, 1, 2, 3, 4}) {
			t.Errorf("selected %v, want all [0 1 2 3 4]", got)
		}
		if len(warns) != 0 {
			t.Errorf("warnings = %v, want none", warns)
		}
	})

	t.Run("include tag matches subtree by prefix", func(t *testing.T) {
		sel, warns := feedFilter{Tag: []string{"news"}}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{0, 1}) {
			t.Errorf("selected %v, want [0 1] (news + news/tech, not news2)", got)
		}
		if len(warns) != 0 {
			t.Errorf("warnings = %v, want none", warns)
		}
	})

	t.Run("include by feed id", func(t *testing.T) {
		sel, _ := feedFilter{Feed: []int{3}}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{3}) {
			t.Errorf("selected %v, want [3]", got)
		}
	})

	t.Run("include union of tag and feed id", func(t *testing.T) {
		sel, _ := feedFilter{Tag: []string{"news"}, Feed: []int{3}}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{0, 1, 3}) {
			t.Errorf("selected %v, want [0 1 3]", got)
		}
	})

	t.Run("exclude tag drops subtree from all", func(t *testing.T) {
		sel, _ := feedFilter{ExcludeTag: []string{"news"}}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{2, 3, 4}) {
			t.Errorf("selected %v, want [2 3 4] (news2 survives the prefix guard)", got)
		}
	})

	t.Run("exclude by feed id", func(t *testing.T) {
		sel, _ := feedFilter{ExcludeFeed: []int{3}}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{0, 1, 2, 4}) {
			t.Errorf("selected %v, want [0 1 2 4]", got)
		}
	})

	t.Run("include then exclude a child", func(t *testing.T) {
		sel, _ := feedFilter{Tag: []string{"news"}, ExcludeTag: []string{"news/tech"}}.apply(filterTestFeeds())
		if got := selectedIDs(sel); !slices.Equal(got, []int{0}) {
			t.Errorf("selected %v, want [0] (news kept, news/tech excluded)", got)
		}
	})

	t.Run("no-match include selector warns but does not error", func(t *testing.T) {
		sel, warns := feedFilter{Tag: []string{"typo"}}.apply(filterTestFeeds())
		if len(sel) != 0 {
			t.Errorf("selected %v, want none", selectedIDs(sel))
		}
		if !hasWarn(warns, "typo") {
			t.Errorf("warnings = %v, want a no-match warning mentioning \"typo\"", warns)
		}
	})

	t.Run("no-match exclude feed id warns", func(t *testing.T) {
		_, warns := feedFilter{ExcludeFeed: []int{99}}.apply(filterTestFeeds())
		if !hasWarn(warns, "99") {
			t.Errorf("warnings = %v, want a no-match warning mentioning 99", warns)
		}
	})

	t.Run("empty result warns and returns none", func(t *testing.T) {
		sel, warns := feedFilter{Tag: []string{"news"}, ExcludeTag: []string{"news"}}.apply(filterTestFeeds())
		if len(sel) != 0 {
			t.Errorf("selected %v, want none", selectedIDs(sel))
		}
		if !hasWarn(warns, "no feeds") {
			t.Errorf("warnings = %v, want an empty-result warning", warns)
		}
	})
}

// TestRunCycleSafeRecoversPanic guards the whole-cycle net: a panic anywhere in
// a fetch cycle OUTSIDE the per-feed fan-out (the cycle end and its steps)
// must become an error so the long-running `drr serve` loop / SSE goroutine
// survives, while a normal error passes through unchanged. The error and the
// log line name the work that panicked, so a feed commit's panic and an alert
// delivery's read apart from a cycle's.
func TestRunCycleSafeRecoversPanic(t *testing.T) {
	logs := captureLogs(t)
	if err := runCycleSafe("feed commit", func() error { panic("boom") }); err == nil || err.Error() != "feed commit panicked: boom" {
		t.Fatalf("panic converted to %v, want the error naming the feed commit", err)
	}
	if !strings.Contains(logs.String(), `msg="feed commit panicked; recovered"`) {
		t.Fatalf("no recovered-panic line naming the feed commit:\n%s", logs)
	}
	sentinel := fmt.Errorf("plain cycle error")
	// Identity, not errors.Is: "passes through unchanged" is the assertion, and
	// errors.Is would still pass if runCycleSafe wrapped the error.
	//nolint:errorlint // deliberate identity check
	if got := runCycleSafe("fetch cycle", func() error { return sentinel }); got != sentinel {
		t.Fatalf("runCycleSafe passthrough = %v, want %v", got, sentinel)
	}
}

// TestRunFeedFetchRecoversPanic guards that a panic while processing one feed's
// (third-party, attacker-influenced) content is recovered and recorded as that
// feed's error, rather than propagating out of the fan-out goroutine and
// crashing the whole process — the `drr serve` loop/SSE goroutines run outside
// net/http's per-request recover, so an unrecovered panic there takes the admin
// GUI and the fetch loop down together.
func TestRunFeedFetchRecoversPanic(t *testing.T) {
	ch := &Feed{id: 1, Title: "P", URL: "http://p.example/feed"}
	runFeedFetch(ch, func() { panic("boom") }) // must not propagate
	if ch.FetchError == "" {
		t.Fatal("panic was not recorded as a feed error")
	}
	if ch.FailStreak != 1 {
		t.Fatalf("FailStreak = %d, want 1", ch.FailStreak)
	}
}

// selectIn runs o.selectFeeds in a read session, at clock 0.
func selectIn(t *testing.T, o *FetchCmd) ([]*Feed, error) {
	t.Helper()
	var got []*Feed
	err := withDB(false, func(ctx context.Context, db *DB) error {
		var err error
		got, err = o.selectFeeds(ctx, db, 0)
		return err
	})
	return got, err
}

// TestSelectFeedsOnlyPathDedupsRepeatedIDs guards against a crafted
// /api/fetch?id=5&id=5: without dedup, selectFeeds returns the SAME *Feed
// pointer twice, so the fan-out races two goroutines on it and the aggregation
// writes that feed's new articles into the store twice.
func TestSelectFeedsOnlyPathDedupsRepeatedIDs(t *testing.T) {
	db, _ := setupTestDB(t)
	if err := db.AddFeed(&Feed{Title: "A", URL: "http://a.example/feed"}); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}

	got, err := selectIn(t, &FetchCmd{only: []int{0, 0}})
	if err != nil {
		t.Fatalf("selectFeeds(only=[0,0]): %v", err)
	}
	if len(got) != 1 || got[0].id != 0 {
		t.Fatalf("selectFeeds(only=[0,0]) = %v, want a single feed id 0 (deduped)", selectedIDs(got))
	}
}

func TestSelectFeedsOnlyPathUnknownIDErrors(t *testing.T) {
	db, _ := setupTestDB(t)
	if err := db.AddFeed(&Feed{Title: "A", URL: "http://a.example/feed"}); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}

	// Known id resolves.
	got, err := selectIn(t, &FetchCmd{only: []int{0}})
	if err != nil {
		t.Fatalf("selectFeeds(only=[0]): %v", err)
	}
	if len(got) != 1 || got[0].id != 0 {
		t.Fatalf("selectFeeds(only=[0]) = %v, want the single feed id 0", selectedIDs(got))
	}

	// Unknown id is a hard error (GUI single-feed contract), unlike the filter's warn.
	if _, err := selectIn(t, &FetchCmd{only: []int{999}}); err == nil {
		t.Error("selectFeeds(only=[999]) = nil error, want an unknown-id error")
	}
}

// backoffTestGlobals swaps in a Globals with the given backoff cap, restoring
// the previous value on cleanup (setupTestDB-style tests leave the field zero,
// so the fetch-path suites all run at full rate — the production default rides
// the kong tag, not the struct zero).
func backoffTestGlobals(t *testing.T, maxT time.Duration) {
	t.Helper()
	saved := globals
	g := Globals{FetchBackoffMax: maxT, FetchRetryMax: maxT}
	globals = &g
	t.Cleanup(func() { globals = saved })
}

func TestTargetInterval(t *testing.T) {
	const base, maxT = 300, 3600
	now := int64(1700000000)
	for _, tc := range []struct {
		name    string
		lastNew int64
		want    int64
	}{
		{"never produced stays at base", 0, base},
		{"produced in the future clamps to base", now + 10, base},
		{"just produced", now, base},
		{"quiet under 8x base stays at base", now - 2000, base}, // 2000/8 = 250 < 300
		{"quiet 40min starts drifting", now - 2400, base},       // exactly 8*base
		{"quiet 2h drifts to quiet/8", now - 7200, 900},
		{"quiet 8h caps", now - 8*3600, maxT},
		{"quiet 9 days caps", now - 9*86400, maxT},
	} {
		ch := &Feed{LastNew: tc.lastNew}
		if got := targetInterval(ch, now, base, maxT); got != tc.want {
			t.Errorf("%s: targetInterval = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestFilterDue(t *testing.T) {
	const base, maxT = 300, 3600
	now := int64(1700000000)
	feeds := []*Feed{
		// Active feed polled last cycle: due again (base elapsed).
		{id: 0, LastNew: now - 60, LastOK: now - base},
		// Dormant feed (quiet 2h → target 900) polled 5 min ago: skipped.
		{id: 1, LastNew: now - 7200, LastOK: now - base},
		// Same dormancy but 20 min since last poll: due.
		{id: 2, LastNew: now - 7200, LastOK: now - 1200},
		// Long-dormant but still healthy (streak 0), a day since the last poll:
		// past even the capped dormancy interval, so due.
		{id: 3, LastNew: now - 9*86400, LastOK: now - 86400},
		// Never-polled feed (LastOK 0): due.
		{id: 4},
	}
	got := selectedIDs(filterDue(feeds, nil, now, &backoff{base, maxT, maxT}))
	want := []int{0, 2, 3, 4}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("filterDue = %v, want %v", got, want)
	}
}

func TestBackoffActive(t *testing.T) {
	backoffTestGlobals(t, time.Hour)
	for _, tc := range []struct {
		name string
		cmd  FetchCmd
		maxT time.Duration
		want bool
	}{
		{"loop mode", FetchCmd{Interval: 5 * time.Minute}, time.Hour, true},
		{"one-shot run", FetchCmd{}, time.Hour, false},
		{"kill switch", FetchCmd{Interval: 5 * time.Minute}, 0, false},
		{"explicit tag selector", FetchCmd{Interval: 5 * time.Minute, Tag: []string{"news"}}, time.Hour, false},
		{"explicit feed selector", FetchCmd{Interval: 5 * time.Minute, Feed: []int{3}}, time.Hour, false},
		{"exclude selectors alone keep backoff", FetchCmd{Interval: 5 * time.Minute, ExcludeTag: []string{"x"}}, time.Hour, true},
	} {
		globals.FetchBackoffMax = tc.maxT
		if got := tc.cmd.backoffActive(); got != tc.want {
			t.Errorf("%s: backoffActive = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestFilterDueCheckGap pins D135: a feed's check_minutes only ever
// lengthens its wait, on the healthy and the failing clock alike: the loop
// waits max(interval, gap).
func TestFilterDueCheckGap(t *testing.T) {
	const base, maxT, retryMax = 600, 3600, 86400
	now := int64(1700000000)
	for _, tc := range []struct {
		name    string
		feed    Feed
		attempt int64
		want    bool
	}{
		{"active feed waits its gap", Feed{LastNew: now - 60, LastOK: now - 1800, CheckMinutes: 60}, 0, false},
		{"active feed due once the gap passed", Feed{LastNew: now - 60, LastOK: now - 3600, CheckMinutes: 60}, 0, true},
		{"gap shorter than the base changes nothing", Feed{LastNew: now - 60, LastOK: now - 600, CheckMinutes: 1}, 0, true},
		{"gap longer than the dormancy target wins", Feed{LastNew: now - 9*86400, LastOK: now - 7200, CheckMinutes: 360}, 0, false},
		{"never checked is due at once", Feed{CheckMinutes: 1440}, 0, true},
		{"failing feed waits its gap", Feed{FailStreak: 1, CheckMinutes: 60}, now - 1800, false},
		{"failing feed due once the gap passed", Feed{FailStreak: 1, CheckMinutes: 60}, now - 3600, true},
		{"failing feed's longer retry wins over its gap", Feed{FailStreak: 3, CheckMinutes: 60}, now - 3600, false},
		{"no gap, no change", Feed{LastNew: now - 60, LastOK: now - base}, 0, true},
	} {
		ch := tc.feed
		ch.id = 7
		got := len(filterDue([]*Feed{&ch}, map[int]int64{7: tc.attempt}, now, &backoff{base, maxT, retryMax})) == 1
		if got != tc.want {
			t.Errorf("%s: due = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestFilterDueGapAlone pins the gap with the backoff switched off (D135): a
// feed without a gap is always kept, even with its clock ahead of now, and a
// gapped one waits its gap on its health's clock.
func TestFilterDueGapAlone(t *testing.T) {
	now := int64(1700000000)
	feeds := []*Feed{
		{id: 0, LastOK: now + 60},                                     // no gap, clock stepped back: kept
		{id: 1, LastOK: now - 1800, CheckMinutes: 60},                 // gap not passed: dropped
		{id: 2, LastOK: now - 3600, CheckMinutes: 60},                 // gap passed: kept
		{id: 3, CheckMinutes: 1440},                                   // never checked: kept
		{id: 4, FailStreak: 2, LastOK: now - 86400, CheckMinutes: 60}, // failing: lastAttempt 30 min ago: dropped
	}
	got := selectedIDs(filterDue(feeds, map[int]int64{4: now - 1800}, now, nil))
	if fmt.Sprint(got) != "[0 2 3]" {
		t.Errorf("filterDue without the backoff = %v, want [0 2 3]", got)
	}
}

// TestFilterDueIsTheTwoPasses pins the one due test against the rule it
// replaced (D135, b839c80b): the backoff's pass (now - clock >= cadence, when
// the backoff is on), then the gap's (now - clock >= gap, when the feed has
// one), both on the feed's health's clock. Over every combination of the
// backoff on and off, the cadence below, at and above the gap, no gap, a gap
// and a negative one, a healthy and a failing feed, and the clock's age either
// side of each bound, ahead of now or never set, the selection is the same.
func TestFilterDueIsTheTwoPasses(t *testing.T) {
	const base, maxT, retryMax = 600, 3600, 86400
	now := int64(1700000000)
	on := &backoff{base, maxT, retryMax}
	type state struct {
		lastNew int64 // the healthy cadence: base, 1200 or maxT
		streak  int   // 0 healthy; 1 → 1200, 3 → 4800, 12 → retryMax
		minutes int   // the gap
		age     int64 // now - clock; now - 0 for a clock never set
	}
	var states []state
	for _, lastNew := range []int64{0, now - 60, now - 8*1200, now - 9*86400} {
		for _, streak := range []int{0, 1, 3, 12} {
			for _, minutes := range []int{-5, 0, 1, 10, 20, 60, 80, 1440} {
				for _, age := range []int64{-60, 0, 59, 60, 599, 600, 1199, 1200, 3599, 3600, 4799, 4800, 86399, 86400, now} {
					states = append(states, state{lastNew, streak, minutes, age})
				}
			}
		}
	}
	twoPasses := func(ch *Feed, clock int64, b *backoff) bool {
		if b != nil {
			cadence := targetInterval(ch, now, b.base, b.maxT)
			if ch.FailStreak > 0 {
				cadence = retryInterval(ch.FailStreak, b.base, b.retryMax)
			}
			if now-clock < cadence {
				return false
			}
		}
		gap := int64(ch.CheckMinutes) * 60
		return gap <= 0 || now-clock >= gap
	}
	kept := 0
	for _, st := range states {
		for _, b := range []*backoff{on, nil} {
			ch := &Feed{id: 7, LastNew: st.lastNew, FailStreak: st.streak, CheckMinutes: st.minutes, LastOK: now - st.age}
			attempts := map[int]int64{}
			clock := ch.LastOK
			if st.streak > 0 {
				// A failing feed's LastOK is frozen a day back; its clock is
				// this process's attempt.
				ch.LastOK, clock = now-86400, now-st.age
				attempts[7] = clock
			}
			want := twoPasses(ch, clock, b)
			got := len(filterDue([]*Feed{ch}, attempts, now, b)) == 1
			if got != want {
				t.Errorf("%+v, backoff %v: due = %v, want %v as the two passes", st, b != nil, got, want)
			}
			if got {
				kept++
			}
		}
	}
	// Both outcomes occur, so the grid is not trivially one-sided.
	if kept == 0 || kept == 2*len(states) {
		t.Fatalf("%d of %d selections kept: the grid tests nothing", kept, 2*len(states))
	}
}

func TestGapActive(t *testing.T) {
	backoffTestGlobals(t, time.Hour)
	for _, tc := range []struct {
		name string
		cmd  FetchCmd
		maxT time.Duration
		want bool
	}{
		{"loop mode", FetchCmd{Interval: 5 * time.Minute}, time.Hour, true},
		{"one-shot run", FetchCmd{}, time.Hour, false},
		{"kill switch keeps the gap", FetchCmd{Interval: 5 * time.Minute}, 0, true},
		{"a tag-filtered loop keeps the gap", FetchCmd{Interval: 5 * time.Minute, Tag: []string{"news"}}, time.Hour, true},
		{"a feed-filtered loop keeps the gap", FetchCmd{Interval: 5 * time.Minute, Feed: []int{3}}, time.Hour, true},
	} {
		globals.FetchBackoffMax = tc.maxT
		if got := tc.cmd.gapActive(); got != tc.want {
			t.Errorf("%s: gapActive = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A loop with an include selector (a unit's DRR_FETCH_TAG, say) still waits a
// feed's gap (D135), while the dormancy backoff stays off for it as before: a
// dormant feed polled a minute ago is selected, a gapped one is not.
func TestSelectFeedsFilteredLoopKeepsTheGap(t *testing.T) {
	backoffTestGlobals(t, time.Hour)
	db, _ := setupTestDB(t)
	now := int64(1700000000)
	for _, f := range []*Feed{
		{Title: "gap", URL: "http://a.example/feed", Tag: "slow", CheckMinutes: 60, LastOK: now - 1800},
		{Title: "dormant", URL: "http://b.example/feed", Tag: "slow", LastNew: now - 9*86400, LastOK: now - 60},
		{Title: "other", URL: "http://c.example/feed", Tag: "news"},
	} {
		if err := db.AddFeed(f); err != nil {
			t.Fatalf("AddFeed: %v", err)
		}
	}
	var got []*Feed
	err := withDB(false, func(ctx context.Context, db *DB) error {
		var err error
		got, err = (&FetchCmd{Interval: 10 * time.Minute, Tag: []string{"slow"}}).selectFeeds(ctx, db, now)
		return err
	})
	if err != nil {
		t.Fatalf("selectFeeds: %v", err)
	}
	if ids := selectedIDs(got); fmt.Sprint(ids) != "[1]" {
		t.Errorf("tag-filtered loop selected %v, want [1]", ids)
	}
}

// With the backoff off the loop still waits a feed's gap, a feed without one is
// kept exactly as before (whatever its clock says), and a person's fetch
// ignores the gap.
func TestSelectFeedsHonoursTheGapWithBackoffOff(t *testing.T) {
	backoffTestGlobals(t, 0)
	db, _ := setupTestDB(t)
	now := int64(1700000000)
	for _, f := range []*Feed{
		{Title: "gap", URL: "http://a.example/feed", CheckMinutes: 60, LastOK: now - 1800},
		{Title: "plain", URL: "http://b.example/feed", LastOK: now + 60},
		{Title: "failing", URL: "http://c.example/feed", CheckMinutes: 60, FailStreak: 1, LastOK: now + 60},
	} {
		if err := db.AddFeed(f); err != nil {
			t.Fatalf("AddFeed: %v", err)
		}
	}
	sel := func(o *FetchCmd) []int {
		t.Helper()
		var got []*Feed
		err := withDB(false, func(ctx context.Context, db *DB) error {
			var err error
			got, err = o.selectFeeds(ctx, db, now)
			return err
		})
		if err != nil {
			t.Fatalf("selectFeeds: %v", err)
		}
		return selectedIDs(got)
	}
	if got := sel(&FetchCmd{Interval: 10 * time.Minute}); fmt.Sprint(got) != "[1 2]" {
		t.Errorf("loop selected %v, want [1 2]", got)
	}
	if got := sel(&FetchCmd{only: []int{0, 1}}); fmt.Sprint(got) != "[0 1]" {
		t.Errorf("on-demand selected %v, want [0 1]", got)
	}
	// A failing feed with a gap: with the backoff off no retry interval
	// applies, so the gap alone holds it until 60 min after its last attempt.
	for _, tc := range []struct {
		age  int64
		want string
	}{{1800, "[1]"}, {3600, "[1 2]"}} {
		got := sel(&FetchCmd{Interval: 10 * time.Minute, lastAttempt: map[int]int64{2: now - tc.age}})
		if fmt.Sprint(got) != tc.want {
			t.Errorf("failing feed attempted %d s ago: loop selected %v, want %s", tc.age, got, tc.want)
		}
	}
}

// A failing feed backs off exponentially from the loop base, capped at maxT.
// The streak is clamped before the shift so a long outage can't overflow it.
func TestRetryInterval(t *testing.T) {
	const base, maxT = 300, 3600
	for _, tc := range []struct {
		name   string
		streak int
		want   int64
	}{
		{"first failure doubles", 1, 600},
		{"second failure", 2, 1200},
		{"third failure", 3, 2400},
		{"fourth failure hits the cap", 4, maxT},
		{"long outage stays at the cap", 50, maxT},
	} {
		if got := retryInterval(tc.streak, base, maxT); got != tc.want {
			t.Errorf("%s: retryInterval(%d) = %d, want %d", tc.name, tc.streak, got, tc.want)
		}
	}

	// A cap below the base must not make a failing feed poll MORE often than a
	// healthy one.
	if got := retryInterval(3, 300, 60); got != 300 {
		t.Errorf("retryInterval with maxT < base = %d, want the base 300", got)
	}
}

// The failure path counts from this process's own attempt clock (LastOK is
// frozen while a feed fails), so a dead feed is retried on the exponential
// cadence instead of every single cycle.
func TestFilterDueFailureBackoff(t *testing.T) {
	const base, maxT = 300, 3600
	now := int64(1700000000)

	// Streak 2 → retry every 1200s.
	failing := func(id int, sinceAttempt int64) ([]*Feed, map[int]int64) {
		return []*Feed{{id: id, FailStreak: 2, LastOK: now - 86400}},
			map[int]int64{id: now - sinceAttempt}
	}

	feeds, last := failing(7, 600)
	if got := selectedIDs(filterDue(feeds, last, now, &backoff{base, maxT, maxT})); len(got) != 0 {
		t.Errorf("feeds = %v, want the failing feed skipped 600s into a 1200s backoff", got)
	}

	feeds, last = failing(7, 1200)
	if got := selectedIDs(filterDue(feeds, last, now, &backoff{base, maxT, maxT})); fmt.Sprint(got) != "[7]" {
		t.Errorf("feeds = %v, want [7] once the backoff elapsed", got)
	}

	// No recorded attempt (fresh process) → one full poll, then backoff.
	feeds, _ = failing(7, 0)
	if got := selectedIDs(filterDue(feeds, nil, now, &backoff{base, maxT, maxT})); fmt.Sprint(got) != "[7]" {
		t.Errorf("feeds = %v, want [7]: a restart polls everything once", got)
	}

	// A success resets the streak, so the feed leaves the failure path entirely
	// and is governed by dormancy again — here: polled base ago, due.
	healthy := []*Feed{{id: 7, LastNew: now - 60, LastOK: now - base}}
	if got := selectedIDs(filterDue(healthy, map[int]int64{7: now}, now, &backoff{base, maxT, maxT})); fmt.Sprint(got) != "[7]" {
		t.Errorf("feeds = %v, want [7]: streak 0 ignores lastAttempt", got)
	}
}

// The feed fan-out must not open more than perHostConns connections to one
// host, however wide --workers is: feed sets cluster hard on a few hosts, and a
// synchronized burst from one IP is what datacenter WAFs score as a bot.
func TestHostGateCapsPerHostConcurrency(t *testing.T) {
	var mu sync.Mutex
	inFlight := map[string]int{}
	peak := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.URL.Query().Get("h")
		mu.Lock()
		inFlight[host]++
		if inFlight[host] > peak[host] {
			peak[host] = inFlight[host]
		}
		mu.Unlock()

		time.Sleep(20 * time.Millisecond) // hold the slot so overlap is observable

		mu.Lock()
		inFlight[host]--
		mu.Unlock()
	}))
	defer srv.Close()

	// 8 feeds sharing one hostname, plus 4 on distinct hostnames. The gate keys
	// on the URL's hostname, so distinct hostnames must not gate each other —
	// they all point at the same test server, and the `h` query param is what
	// the handler counts by.
	type feed struct{ host, url string }
	var feeds []feed
	for range 8 {
		feeds = append(feeds, feed{"shared", srv.URL + "?h=shared"})
	}
	for i := range 4 {
		h := fmt.Sprintf("solo%d", i)
		feeds = append(feeds, feed{h, srv.URL + "?h=" + h})
	}

	// The gate keys on url.Hostname(), and every URL above shares the httptest
	// host — so rewrite each feed's gate key to its logical host by gating on a
	// synthetic URL, which is exactly what the fan-out does with ch.URL.
	gate := &hostGate{}
	var wg sync.WaitGroup
	for _, f := range feeds {
		wg.Go(func() {
			release := gate.acquire("https://" + f.host + "/feed.xml")
			defer release()
			res, err := srv.Client().Get(f.url)
			if err != nil {
				t.Error(err)
				return
			}
			res.Body.Close()
		})
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if peak["shared"] > perHostConns {
		t.Errorf("peak concurrency on the shared host = %d, want <= %d", peak["shared"], perHostConns)
	}
	if peak["shared"] < 2 {
		t.Errorf("peak concurrency on the shared host = %d; the gate serialized more than it should", peak["shared"])
	}
	for i := range 4 {
		h := fmt.Sprintf("solo%d", i)
		if peak[h] != 1 {
			t.Errorf("peak on %s = %d, want 1 (one feed, one request)", h, peak[h])
		}
	}
}

// A feed URL the gate cannot key on must not block the fan-out: it falls
// through ungated and the fetch fails on its own terms.
func TestHostGateIgnoresUnparseableURL(t *testing.T) {
	gate := &hostGate{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range perHostConns + 3 {
			gate.acquire("not a url")() // acquire and immediately release
			gate.acquire("")()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("hostGate blocked on a URL with no host")
	}
}

// D103: feeds sharing one external ingest command (and grant) never overlap,
// whatever their hosts; the built-in ingest keeps perHostConns slots a host.
func TestAcquireFeedGatesExternalIngestToOneSlot(t *testing.T) {
	peakOf := func(feeds []*Feed, recipes map[string]Recipe) int {
		gate := &hostGate{}
		var mu sync.Mutex
		var cur, peak int
		var wg sync.WaitGroup
		for _, f := range feeds {
			wg.Go(func() {
				release := gate.acquireFeed(f, recipes)
				defer release()
				mu.Lock()
				cur++
				peak = max(peak, cur)
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				cur--
				mu.Unlock()
			})
		}
		wg.Wait()
		return peak
	}
	var ext, builtin []*Feed
	for i := range 6 {
		// Distinct hosts: only the shared command can serialize these.
		ext = append(ext, &Feed{URL: fmt.Sprintf("https://h%d.example.com/f", i), Ingest: "tg-ingest"})
		builtin = append(builtin, &Feed{URL: "https://same.example.com/f"})
	}
	if got := peakOf(ext, nil); got != 1 {
		t.Errorf("same external ingest: peak %d, want 1", got)
	}
	if got := peakOf(builtin, nil); got != perHostConns {
		t.Errorf("#feed on one host: peak %d, want %d", got, perHostConns)
	}
	// A recipe's ingest gates the same way; a different grant is another key.
	recipes := map[string]Recipe{"tg": {Ingest: "tg-ingest"}}
	viaRecipe := []*Feed{{URL: "https://a.example.com/f", Recipe: "tg"}, {URL: "https://b.example.com/f", Ingest: "tg-ingest"}}
	if got := peakOf(viaRecipe, recipes); got != 1 {
		t.Errorf("recipe and feed-level same command: peak %d, want 1", got)
	}
	granted := []*Feed{{URL: "https://a.example.com/f", Ingest: "tg-ingest", Secrets: []string{"one"}}, {URL: "https://b.example.com/f", Ingest: "tg-ingest", Secrets: []string{"two"}}}
	if got := peakOf(granted, nil); got != 2 {
		t.Errorf("same command, different grants: peak %d, want 2", got)
	}
}

// The failing branch has its own cap (--fetch-retry-max, D106): a raised
// retry cap lets a dead feed's cadence keep doubling past the dormancy cap,
// which the healthy branch still obeys.
func TestFilterDueRetryCapIsSeparate(t *testing.T) {
	const base, maxT, retryMax = 300, 3600, 86400
	now := int64(1700000000)
	// Streak 8 → 300<<8 = 76800s, under the 24h retry cap.
	failing := []*Feed{{id: 7, FailStreak: 8, LastOK: now - 86400}}
	last := map[int]int64{7: now - 7200} // past the old 1h cap, short of 76800
	if got := selectedIDs(filterDue(failing, last, now, &backoff{base, maxT, retryMax})); len(got) != 0 {
		t.Errorf("feeds = %v, want the failing feed skipped under the raised retry cap", got)
	}
	last[7] = now - 76800
	if got := selectedIDs(filterDue(failing, last, now, &backoff{base, maxT, retryMax})); fmt.Sprint(got) != "[7]" {
		t.Errorf("feeds = %v, want [7] once the doubled interval elapsed", got)
	}
	// Streak 12 is capped at retryMax, not beyond.
	failing[0].FailStreak = 12
	last[7] = now - retryMax
	if got := selectedIDs(filterDue(failing, last, now, &backoff{base, maxT, retryMax})); fmt.Sprint(got) != "[7]" {
		t.Errorf("feeds = %v, want [7] at the retry cap", got)
	}
	// The healthy branch keeps the dormancy cap: a quiet feed polled 2h ago
	// is due at maxT=1h whatever the retry cap is.
	healthy := []*Feed{{id: 8, LastNew: now - 9*86400, LastOK: now - 7200}}
	if got := selectedIDs(filterDue(healthy, nil, now, &backoff{base, maxT, retryMax})); fmt.Sprint(got) != "[8]" {
		t.Errorf("feeds = %v, want [8]: the retry cap never lengthens a healthy feed's interval", got)
	}
}

// A failing poll logs at ERROR only when the streak starts, crosses the alert
// threshold or the message changes; the rest are debug (D106).
func TestLogFeedFailureOnlyOnChange(t *testing.T) {
	saved := globals
	g := Globals{NotifyAfter: 5}
	globals = &g
	t.Cleanup(func() { globals = saved })

	for _, tc := range []struct {
		name      string
		prevErr   string
		prevSt    int
		msg       string
		streak    int
		wantError bool
	}{
		{"streak starts", "", 0, "boom", 1, true},
		{"same message, mid-streak", "boom", 2, "boom", 3, false},
		{"message changes", "boom", 2, "bang", 3, true},
		{"crosses the threshold", "boom", 4, "boom", 5, true},
		{"past the threshold", "boom", 5, "boom", 6, false},
	} {
		logs := captureLogs(t)
		c := &Feed{id: 1, Title: "T", URL: "http://t.example/feed", FetchError: tc.msg, FailStreak: tc.streak}
		logFeedFailure(c, tc.prevErr, tc.prevSt, errors.New(tc.msg))
		got := strings.Contains(logs.String(), "level=ERROR")
		if got != tc.wantError {
			t.Errorf("%s: ERROR logged = %v, want %v\n%s", tc.name, got, tc.wantError, logs)
		}
	}
}
