package main

// This file is NOT compiled by drr: scripts/ is outside drr's backend module.
// scripts/srr-fixtures/generate.sh copies it into a temporary worktree of srr
// at the drr-fork-point tag (as backend/zz_livechain_fixture_test.go), where
// it runs inside srr's own package main beside TestChaosStore.

import (
	"os"
	"testing"
)

// TestChaosLiveChainFixture writes the fifth chaos fixture: seed 12345's
// chaos plan, then two forced delta cycles and NO final drain, so the store it
// leaves in SRR_CHAOS_OUT ends on a live delta chain (every TestChaosStore
// seed ends with na = 0, because its finish() always drains). The two cycles
// cannot consolidate: 2 segments < MaxDeltas 12, a few KB < MaxDeltaKB 1024,
// and no 5,000-article boundary is crossed.
func TestChaosLiveChainFixture(t *testing.T) {
	out := os.Getenv("SRR_CHAOS_OUT")
	if out == "" {
		t.Skip("set SRR_CHAOS_OUT (scripts/srr-fixtures/generate.sh)")
	}
	const seed, articles = 12345, 600
	// The identity recompression TestChaosStore uses, so this store's bytes
	// are reproducible exactly as the four chaos seeds' are.
	finalGzip = func(_ string, gz []byte) ([]byte, error) { return gz, nil }
	t.Cleanup(func() { finalGzip = gzipBest })
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	metaTailMemo.reset()
	plan := chaosPlan(seed, articles)
	c := newChaosRun(t, "livechain", seed, out, false)
	c.applyGlobals(plan[0])
	c.open()
	closed := false
	defer func() {
		if !closed {
			_ = c.db.Close(ctx)
		}
	}()
	for i, st := range plan {
		c.runStep(i, st)
	}
	// runStep indexes st.Picks[i] for every article, so each Picks literal
	// has exactly Articles entries.
	extra := []chaosStep{
		{Articles: 5, Picks: []int{0, 1, 2, 3, 4}, MaxDeltas: 12, MaxDeltaKB: 1024, Keep: keepManifests, Advance: 3600},
		{Articles: 6, Picks: []int{0, 1, 2, 3, 4, 5}, MaxDeltas: 12, MaxDeltaKB: 1024, Keep: keepManifests, Advance: 3600},
	}
	for k, st := range extra {
		c.runStep(len(plan)+k, st)
	}
	if c.db.core.numDeltas() < 2 || c.db.core.DeltaArticles == 0 {
		t.Fatalf("no live chain: nd=%d na=%d", c.db.core.numDeltas(), c.db.core.DeltaArticles)
	}
	// Close BEFORE writing the oracle, so no .locked lease (it records the
	// host name and pid) is left in the fixture. Close releases the lease and
	// keeps the in-memory core the oracle reads.
	closed = true
	if err := c.db.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	c.writeChaosOracle(articles)
	t.Logf("live chain: nd=%d na=%d total_art=%d", c.db.core.numDeltas(), c.db.core.DeltaArticles, c.db.core.TotalArticles)
}
