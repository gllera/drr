package main

import (
	"log/slog"
	"syscall"
	"time"
)

// slowFeedChildCPU is the child-process CPU time a feed's fetch may spend
// before the cycle logs a "slow feed" line for it (D105).
const slowFeedChildCPU = 30 * time.Second

// childCPU is the user+system CPU time of every child this process has
// reaped so far (RUSAGE_CHILDREN). Zero when the call fails.
func childCPU() time.Duration {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ru) != nil {
		return 0
	}
	tv := func(t syscall.Timeval) time.Duration {
		return time.Duration(int64(t.Sec))*time.Second + time.Duration(int64(t.Usec))*time.Microsecond
	}
	return tv(ru.Utime) + tv(ru.Stime)
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// logSlowFeed logs an INFO "slow feed" line when the feed's own fetch (not
// its asset leader jobs, which run under the run context and count only in
// the cycle's child_cpu_s) spent slowFeedChildCPU or more in children.
func logSlowFeed(ch *Feed, wall, cpu time.Duration) {
	if cpu < slowFeedChildCPU {
		return
	}
	slog.Info("slow feed", "feed", ch, "duration_s", round1(wall.Seconds()), "child_cpu_s", round1(cpu.Seconds()))
}
