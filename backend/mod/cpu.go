package mod

import (
	"context"
	"os"
	"sync/atomic"
	"time"
)

// CPUMeter sums the user+system CPU time of the subprocesses that ran under
// a context it was attached to (WithCPUMeter), read from each one's
// ProcessState once it was reaped. Safe for concurrent use.
type CPUMeter struct{ ns atomic.Int64 }

// Total is the CPU time charged so far.
func (m *CPUMeter) Total() time.Duration { return time.Duration(m.ns.Load()) }

type cpuMeterKey struct{}

// WithCPUMeter returns ctx carrying a fresh meter and the meter: every
// RunSubprocess/RunCommandTimeout under the returned context charges it. A
// job that runs under another context (the asset leaders, which outlive any
// one feed) is not charged to it.
func WithCPUMeter(ctx context.Context) (context.Context, *CPUMeter) {
	m := &CPUMeter{}
	return context.WithValue(ctx, cpuMeterKey{}, m), m
}

// chargeCPU adds a reaped process's CPU time to ctx's meter, if any.
func chargeCPU(ctx context.Context, ps *os.ProcessState) {
	if ps == nil {
		return
	}
	if m, _ := ctx.Value(cpuMeterKey{}).(*CPUMeter); m != nil {
		m.ns.Add(int64(ps.UserTime() + ps.SystemTime()))
	}
}
