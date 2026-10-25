package main

import (
	"context"
	"log/slog"
	"sync"

	"drr/aitx"
)

// summaryUsageMu makes each syncSummaryUsage's take, write and SyncDay one
// step in the process (D158): two callers' writes cannot land in
// one order and their SyncDays in the other, which would leave the engine's
// day on the older total until the next sync.
var summaryUsageMu sync.Mutex

// syncSummaryUsage adds the engine's unflushed tokens to the store's day and
// sets the engine's day to the store's total (D158, spec §5.6). A
// failed write WARNs and costs those tokens their persistence, not their
// place in the in-memory count. A nil eng does nothing. Calls are serialized
// (summaryUsageMu); none runs inside a session.
func syncSummaryUsage(ctx context.Context, eng *aitx.Engine) {
	if eng == nil {
		return
	}
	summaryUsageMu.Lock()
	defer summaryUsageMu.Unlock()
	day, n := eng.TakeUnflushed()
	var total int64
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var err error
		total, err = db.tx.AddSummaryTokens(ctx, day, n)
		return err
	})
	if err != nil {
		slog.Warn("summary usage not saved", "tokens", n, "err", err)
		return
	}
	eng.SyncDay(day, total)
}
