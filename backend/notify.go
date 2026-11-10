package main

import (
	"context"
	"log/slog"
	"strconv"

	"drr/mod"
)

// Feed-failure alerting. Each feed already carries a FailStreak vital, but
// nothing watched it — a whole host's feeds could die silently for days. This is the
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

// notifyAlertsFor lists the alerts a record owes — none or one, since a feed's
// write session passes its one record (D75): the feed crossed the threshold or
// recovered, comparing its streak with the one its guard record captured
// before the fetch (priorState). Nil when no notify command is configured, so
// the whole feature costs one check on the default path.
func notifyAlertsFor(rec *fetchedFeed) []notifyAlert {
	if globals.Notify == "" {
		return nil
	}
	threshold := max(globals.NotifyAfter, 1)
	ch, was := rec.feed, rec.priorState.FailStreak
	switch {
	case ch.FailStreak == threshold && was < threshold:
		// The crossing itself, exactly once per outage.
		return []notifyAlert{{ch, notifyFail}}
	case ch.FailStreak == 0 && was >= threshold:
		// Recovered from an outage we alerted about.
		return []notifyAlert{{ch, notifyRecover}}
	}
	return nil
}

// fireNotify runs the notify command for each alert, in order. Warn-only: a
// broken notify command must never affect the fetch outcome — the articles
// are already durable by now.
func fireNotify(ctx context.Context, alerts []notifyAlert) {
	for _, a := range alerts {
		runNotify(ctx, a.feed, a.event)
	}
}

// Alerts follow each feed's commits (D104, amending D12 and D75). The hook
// runs after the feed's session has committed, on a goroutine of its own once
// the worker has given back its host and worker slots (fetchResults.handOff),
// with no timeout by default (--cmd-timeout bounds it): a slow or hung hook
// delays no commit, no fetch and no other feed's alert, only its cycle's
// return. runFetch returns once its cycle's alerts are out, and the process
// runs one cycle at a time (fetchCycles), so the next cycle waits for them
// too, and a feed's alerts go out in the order its sessions committed: a
// recovery the next cycle committed never overtakes this cycle's "fail" for
// the same feed, which matters because crossing semantics are stateless, and
// nothing would ever correct an operator whose last alert says a healthy feed
// is down. Across feeds there is no order: each feed commits at most once a
// cycle, and the cycle's deliveries run side by side. A separate `drr fetch`
// process writing the same store keeps its own cycles, so alerts across
// processes stay unordered.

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
