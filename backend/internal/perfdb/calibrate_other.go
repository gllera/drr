//go:build !linux

package perfdb

import (
	"errors"
	"time"
)

var errNoAffinity = errors.New("perf calibration pins threads to CPUs, which needs Linux (the gate runs on gateway)")

// Calibrate needs Linux.
func Calibrate([]int) ([]time.Duration, error) { return nil, errNoAffinity }

// CurrentCPUs needs Linux.
func CurrentCPUs() ([]int, error) { return nil, errNoAffinity }
