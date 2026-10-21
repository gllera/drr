package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// notifyProbe points globals.Notify at a command that appends its SRR_NOTIFY_*
// context to a log file, and returns a reader for it.
func notifyProbe(t *testing.T, after int) func() []string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "notify.log")
	saved := globals
	globals = &Globals{
		Store:       t.TempDir(),
		Notify:      `printf '%s|%s|%s|%s\n' "$SRR_NOTIFY_EVENT" "$SRR_NOTIFY_FEED" "$SRR_NOTIFY_STREAK" "$SRR_NOTIFY_ERROR" >> ` + log,
		NotifyAfter: after,
	}
	t.Cleanup(func() { globals = saved })
	return func() []string {
		data, err := os.ReadFile(log)
		if err != nil {
			return nil
		}
		var out []string
		for l := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			if l != "" {
				out = append(out, l)
			}
		}
		return out
	}
}

// The alert fires on the CROSSING (streak == threshold) and once more on
// recovery — never on the failures in between, and never on a streak that was
// already past the threshold when the cycle started.
func TestNotifyFiresOnCrossingAndRecovery(t *testing.T) {
	read := notifyProbe(t, 3)
	ch := &Feed{Title: "Nitter", URL: "https://n.example/f"}

	step := func(streak int, ferr string) {
		t.Helper()
		rec := fetchedFeed{feed: ch, priorState: fetchState(ch)}
		ch.FailStreak, ch.FetchError = streak, ferr
		fireNotify(ctx, notifyAlertsFor(&rec))
	}

	step(1, "boom") // below threshold — silent
	step(2, "boom") // below threshold — silent
	if got := read(); len(got) != 0 {
		t.Fatalf("alerted below the threshold: %v", got)
	}

	step(3, "boom") // the crossing
	got := read()
	if len(got) != 1 || !strings.HasPrefix(got[0], "fail|Nitter|3|boom") {
		t.Fatalf("crossing alert = %v, want one fail|Nitter|3|boom", got)
	}

	step(4, "boom") // still down — must NOT re-alert
	step(9, "boom")
	if got := read(); len(got) != 1 {
		t.Fatalf("re-alerted during a continuing outage: %v", got)
	}

	step(0, "") // recovery
	got = read()
	if len(got) != 2 || !strings.HasPrefix(got[1], "recover|Nitter|0|") {
		t.Fatalf("recovery alert = %v, want a trailing recover|Nitter|0", got)
	}

	// A feed that never crossed the threshold must not send a recovery.
	step(1, "boom")
	step(0, "")
	if got := read(); len(got) != 2 {
		t.Errorf("recovery fired for a feed that never alerted: %v", got)
	}
}

// With no notify command configured the whole feature is inert — no subprocess,
// no per-feed work, even on a crossing that would otherwise alert.
func TestNotifyDisabledByDefault(t *testing.T) {
	saved := globals
	globals = &Globals{Store: t.TempDir()}
	t.Cleanup(func() { globals = saved })
	// The hook is watched where it would run: runNotify logs every alert it
	// delivers, so a tap that stays silent is what shows nothing was sent. An
	// empty alert list alone says only that none was owed, and would keep
	// passing if delivery stopped depending on it.
	logs, _ := tapNotify(t)

	ch := &Feed{Title: "X"}
	rec := fetchedFeed{feed: ch, priorState: fetchState(ch)}
	ch.FailStreak = 1
	alerts := notifyAlertsFor(&rec)
	if alerts != nil {
		t.Errorf("alerting is off, yet the cycle owes %v", alerts)
	}
	fireNotify(ctx, alerts)
	select {
	case l := <-logs:
		t.Errorf("alerting is off, yet the hook ran: %q", l)
	default: // fireNotify is synchronous, so anything it logged is here by now
	}
}

// Feed titles and error text are attacker-influenced: they must ride the
// environment, so shell metacharacters in them can never become code.
func TestNotifyDoesNotInterpolateFeedText(t *testing.T) {
	read := notifyProbe(t, 1)
	ch := &Feed{
		Title:      `"; touch /tmp/srr-pwned; echo "`,
		URL:        "https://evil.example/f",
		FetchError: "$(id)",
	}
	rec := fetchedFeed{feed: ch, priorState: fetchState(ch)}
	ch.FailStreak = 1
	fireNotify(ctx, notifyAlertsFor(&rec))

	got := read()
	if len(got) != 1 {
		t.Fatalf("alerts = %v, want exactly 1", got)
	}
	// The metacharacters arrive as literal data, unexpanded.
	if !strings.Contains(got[0], `"; touch /tmp/srr-pwned; echo "`) || !strings.Contains(got[0], "$(id)") {
		t.Errorf("payload was not passed literally: %q", got[0])
	}
	if _, err := os.Stat("/tmp/srr-pwned"); err == nil {
		os.Remove("/tmp/srr-pwned")
		t.Fatal("the feed title was executed as shell code")
	}
}

// logTap is a slog handler that forwards each log line whose message contains
// match (with its event, when it carries one) to a channel, so a test can
// follow which cycle reached which point without sleeping.
type logTap struct {
	c     chan<- string
	match string
}

func (logTap) Enabled(context.Context, slog.Level) bool { return true }

func (h logTap) Handle(_ context.Context, r slog.Record) error {
	if !strings.Contains(r.Message, h.match) {
		return nil
	}
	line := r.Message
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "event" {
			line += " " + a.Value.String()
		}
		return true
	})
	select {
	case h.c <- line:
	default: // never block the cycle being observed
	}
	return nil
}

func (h logTap) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h logTap) WithGroup(string) slog.Handler      { return h }

// tapLog routes slog's default logger into a logTap for match for one test
// and restores the previous logger on cleanup. It returns the tap's lines,
// and next, which waits for the next line and fails the test after 30 s.
func tapLog(t *testing.T, match string) (lines <-chan string, next func() string) {
	t.Helper()
	c := make(chan string, 16)
	prev := slog.Default()
	slog.SetDefault(slog.New(logTap{c: c, match: match}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return c, func() string {
		t.Helper()
		select {
		case l := <-c:
			return l
		case <-time.After(30 * time.Second):
			t.Fatalf("timed out waiting for a %q log line", match)
			return ""
		}
	}
}

// tapNotify is tapLog for the notify hook's lines.
func tapNotify(t *testing.T) (lines <-chan string, next func() string) {
	t.Helper()
	return tapLog(t, "notify")
}

// Alerts follow each feed's commits (D104, amending D12): the hook runs
// after the store lock is released, but a cycle returns only once its alerts
// are out and the process runs one cycle at a time, so a feed whose failure
// one cycle committed and whose recovery the next committed alerts fail, then
// recover — never leaving the operator a stale "fail" as the last word on a
// healthy feed. Cycle B, asked for while cycle A's fail alert is held, waits
// for it before it fetches.
func TestNotifyAlertsFollowEachFeedsCommits(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	alerts, gate := filepath.Join(dir, "notify.log"), filepath.Join(dir, "gate")
	// Every alert is recorded as "<feed id> <event>"; a fail alert then holds
	// its cycle until the test opens the gate.
	globals.Notify = `echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '` + alerts + `'
if [ "$SRR_NOTIFY_EVENT" = fail ]; then
	while [ ! -e '` + gate + `' ]; do sleep 0.01; done
fi`
	globals.NotifyAfter = 1
	var up atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	f := &Feed{Title: "F", URL: srv.URL}
	seedFeed(t, db, f)
	_, next := tapNotify(t)
	openGate := sync.OnceFunc(func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Errorf("open gate: %v", err)
		}
	})

	// Cycle A: the feed fails and crosses the threshold; its fail alert, and
	// with it cycle A, is held at the gate.
	waitA := startCycle(t, nil, nil, openGate)
	if l := next(); l != "feed notify fail" {
		t.Fatalf("cycle A's first notify line = %q, want the feed's fail alert", l)
	}
	// Cycle B, while A's alert is held: the feed is back, and B waits.
	up.Store(true)
	waited := make(chan struct{})
	waitB := startCycleWith(t, ctx, nil, sync.OnceFunc(func() { close(waited) }), nil, openGate)
	within(t, waited, "cycle B to wait for cycle A")
	openGate()
	if err := waitA(); err != nil {
		t.Fatalf("cycle A: %v", err)
	}
	if err := waitB(); err != nil {
		t.Fatalf("cycle B: %v", err)
	}
	if got, want := alertLines(t, alerts), []string{fmt.Sprintf("%d fail", f.id), fmt.Sprintf("%d recover", f.id)}; !slices.Equal(got, want) {
		t.Errorf("alerts delivered as %q, want %q (the feed's commit order)", got, want)
	}
}
