package mod

import (
	"context"
	"testing"
	"time"
)

// A subprocess run under a metered context charges its CPU time to the
// meter; one under another context charges nothing to it.
func TestRunSubprocessChargesTheContextsCPUMeter(t *testing.T) {
	ctx, m := WithCPUMeter(context.Background())
	// A busy loop in a shell: user CPU time the meter must see.
	if _, err := RunSubprocess(ctx, "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done", nil, "", nil); err != nil {
		t.Fatal(err)
	}
	if m.Total() <= 0 || m.Total() > time.Minute {
		t.Errorf("meter after a busy shell = %v, want a small positive CPU time", m.Total())
	}
	before := m.Total()
	if _, err := RunSubprocess(context.Background(), "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done", nil, "", nil); err != nil {
		t.Fatal(err)
	}
	if m.Total() != before {
		t.Errorf("a run under another context moved the meter: %v -> %v", before, m.Total())
	}
	if _, err := RunCommandTimeout(ctx, 0, "/bin/sh", "-c", "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done"); err != nil {
		t.Fatal(err)
	}
	if m.Total() <= before {
		t.Errorf("RunCommandTimeout did not charge the meter: %v", m.Total())
	}
}
