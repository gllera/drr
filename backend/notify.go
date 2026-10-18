package main

import (
	"context"
	"log/slog"
	"strconv"
	"sync"

	"drr/mod"
)

// Feed-failure alerting. Each feed already carries a FailStreak vital, but
// nothing watched it — the 16 nitter feeds died silently for days. This is the
// missing last mile: an operator-supplied shell command (config `notify:`) run
// when a feed CROSSES the failure threshold and again when it recovers.
//
// Crossing semantics (streak == threshold exactly, not >=) make it stateless:
// one alert per outage, no "already alerted" bookkeeping to persist or get out
// of sync. A process restart mid-outage re-fires only if the streak crosses the
// threshold again, which is an acceptable duplicate for a much simpler model.
//
// Context rides the ENVIRONMENT, never string interpolation — a feed title or
// error message is attacker-influenced content, and splicing it into a shell
// command line is a command-injection hole.

// notifyEvent is the SRR_NOTIFY_EVENT value.
type notifyEvent string

const (
	notifyFail    notifyEvent = "fail"
	notifyRecover notifyEvent = "recover"
)

// notifyAlert is one alert a feed's fetch owes: the feed and the edge it
// crossed.
type notifyAlert struct {
	feed  *Feed
	event notifyEvent
}

// notifyAlerts lists the alerts the records owe — a feed's write session
// passes its one record (D75): every feed that crossed the threshold or
// recovered, comparing each one's streak with the one its guard record
// captured before the fetch (priorState). Nil when no notify command is
// configured, so the whole feature costs one check on the default path.
func notifyAlerts(fetched []fetchedFeed) []notifyAlert {
	if globals.Notify == "" {
		return nil
	}
	threshold := max(globals.NotifyAfter, 1)
	var alerts []notifyAlert
	for _, rec := range fetched {
		ch, was := rec.feed, rec.priorState.FailStreak
		switch {
		case ch.FailStreak == threshold && was < threshold:
			// The crossing itself, exactly once per outage.
			alerts = append(alerts, notifyAlert{ch, notifyFail})
		case ch.FailStreak == 0 && was >= threshold:
			// Recovered from an outage we alerted about.
			alerts = append(alerts, notifyAlert{ch, notifyRecover})
		}
	}
	return alerts
}

// fireNotify runs the notify command for each alert, in order. Warn-only: a
// broken notify command must never affect the fetch outcome — the articles
// are already durable by now.
func fireNotify(ctx context.Context, alerts []notifyAlert) {
	for _, a := range alerts {
		runNotify(ctx, a.feed, a.event)
	}
}

// Alerts are delivered in COMMIT order. The hook runs after the store lock is
// released, so the next writer can commit while an earlier feed session is
// still working through its alert — one subprocess per feed, no timeout by
// default. Sent as each session got to them, a recovery a later cycle
// committed would overtake an earlier session's "fail" for the same feed, and
// crossing semantics are stateless: nothing would ever correct an operator
// whose last alert says a healthy feed is down.
//
// So a feed session that owes an alert takes a turn while it still holds the
// store writer, after its SQL and before its COMMIT — the writer gate already
// serializes commits, so turn order IS commit order — and hands it to its
// worker as an alertDelivery, which waits for every earlier turn before
// delivering, on a goroutine of its own once the worker has given back its
// host and worker slots (D75). A session that fails after taking its turn
// (its COMMIT, or a panic) owes no alert: commitFeed's defer hands off the
// bare turn as a delivery with no alerts, while the worker still holds its
// slots, but the hand-off only starts that goroutine, so the place is passed
// on in order and the worker waits for nobody. Nothing is held across
// anyone's alerts: a slow or hung hook delays only the alerts queued behind
// it, never a commit, a fetch or the cycle end (runFetch returns once its
// alerts are out), and a session owing no alert takes no turn and waits for
// nobody.
//
// In-process only. The turns order the writers of THIS process (serve's loop,
// the admin page's fetch, drr_fetch); a separate `drr fetch` process writing
// the same store keeps its own, so alerts across processes stay unordered.
var notifyTurns struct {
	sync.Mutex
	last chan struct{} // the newest turn's next; nil before the first turn
}

// notifyTurn is one feed session's place in the alert order: prev closes when
// the turn before it is passed on (nil when there was none), next when this
// one is. A nil *notifyTurn is the session that owes no alert: both methods
// no-op.
type notifyTurn struct{ prev, next chan struct{} }

// alertDelivery is a feed session's place in the alert order and the alerts
// it owes: a committed session's, or a failed session's bare turn, which owes
// none. A nil *alertDelivery holds no turn.
type alertDelivery struct {
	turn   *notifyTurn
	alerts []notifyAlert
}

// deliver runs the hook for d's alerts behind every earlier turn, then passes
// the turn on, a panic included. The hook runs under WithoutCancel: a cycle
// shutting down still delivers the alerts it committed to send.
func (d *alertDelivery) deliver(ctx context.Context) {
	if d == nil {
		return
	}
	defer d.turn.done()
	d.turn.wait()
	fireNotify(context.WithoutCancel(ctx), d.alerts)
}

// takeNotifyTurn hands out the next place in the alert order. The caller must
// hold the store writer, with its writes done and its COMMIT next, and must
// pass the turn on (done, or a delivery handed off) on every path from here,
// or each later session's alerts wait on it forever.
func takeNotifyTurn() *notifyTurn {
	notifyTurns.Lock()
	defer notifyTurns.Unlock()
	t := &notifyTurn{prev: notifyTurns.last, next: make(chan struct{})}
	notifyTurns.last = t.next
	return t
}

// wait blocks until every earlier turn has been passed on, logging once when
// it has to, so an alert held up by a slow hook says why. Deliberately not
// cancellable: like the hook itself (WithoutCancel), a cycle shutting down
// still delivers the alerts its sessions already decided to send — in their
// place.
func (t *notifyTurn) wait() {
	if t == nil || t.prev == nil {
		return
	}
	select {
	case <-t.prev:
	default:
		slog.Info("notify waiting for an earlier commit's alerts")
		<-t.prev
	}
}

// done passes the turn on, after waiting for the turn before it. That wait is
// a safety net: every turn reaches done through deliver, which waits before
// firing — a hook that panicked and a failed session's bare turn included — so
// it returns at once; without it, a holder that had not waited would let the
// turns after its own overtake an earlier delivery still sending.
func (t *notifyTurn) done() {
	if t == nil {
		return
	}
	t.wait()
	close(t.next)
}

func runNotify(ctx context.Context, ch *Feed, event notifyEvent) {
	// The notify hook is operator-global config (--notify), trusted like the
	// drr.yaml that declares it — it gets EVERY secret scope, unlike per-feed
	// pipe/ingest commands, whose grant is the feed's `secrets` axis.
	env := append(mod.SubprocessEnv(mod.WithSecretScopes(ctx, mod.AllScopes())),
		"SRR_NOTIFY_EVENT="+string(event),
		"SRR_NOTIFY_FEED="+ch.Title,
		"SRR_NOTIFY_FEED_ID="+strconv.Itoa(ch.id),
		"SRR_NOTIFY_URL="+ch.URL,
		"SRR_NOTIFY_ERROR="+ch.FetchError,
		"SRR_NOTIFY_STREAK="+strconv.Itoa(ch.FailStreak),
	)
	slog.Info("feed notify", "event", event, "feed", ch, "streak", ch.FailStreak)
	if _, err := mod.RunSubprocess(ctx, globals.Notify, env, "", nil); err != nil {
		slog.Warn("notify command failed", "event", event, "feed", ch, "err", err)
	}
}
