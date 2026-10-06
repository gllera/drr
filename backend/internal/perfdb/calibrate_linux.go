//go:build linux

package perfdb

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

// Calibrate runs the calibration loop pinned to each CPU in turn (this
// thread's affinity, restored afterwards) and returns each one's best time.
func Calibrate(cpus []int) ([]time.Duration, error) {
	c, err := newCalibrator(context.Background())
	if err != nil {
		return nil, err
	}
	defer c.close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var orig unix.CPUSet
	if err := unix.SchedGetaffinity(0, &orig); err != nil {
		return nil, err
	}
	defer func() { _ = unix.SchedSetaffinity(0, &orig) }()
	out := make([]time.Duration, len(cpus))
	for i, cpu := range cpus {
		var set unix.CPUSet
		set.Set(cpu)
		if err := unix.SchedSetaffinity(0, &set); err != nil {
			return nil, fmt.Errorf("pin to cpu %d: %w", cpu, err)
		}
		if out[i], err = c.best(5); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// CurrentCPUs is this process's affinity set (taskset's), ascending. It scans
// until it has found all set.Count() members: runtime.NumCPU() is the set's
// SIZE, and under taskset -c 20-23 the members lie far above it.
func CurrentCPUs() ([]int, error) {
	var set unix.CPUSet
	if err := unix.SchedGetaffinity(0, &set); err != nil {
		return nil, err
	}
	var out []int
	for cpu := 0; len(out) < set.Count(); cpu++ {
		if set.IsSet(cpu) {
			out = append(out, cpu)
		}
	}
	return out, nil
}
