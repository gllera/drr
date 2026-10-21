package main

import (
	"fmt"
	"testing"

	"drr/engine"
)

// TestVersionPrintsSchema: `drr version` names the schema version the binary
// reads and writes beside its build version, so a deploy can tell an upgrade
// that migrates drr.db from one that does not before it installs anything
// (scripts/drr-deploy, D123). The two lines are the deploy's contract.
func TestVersionPrintsSchema(t *testing.T) {
	out := captureStdout(t, func() {
		if err := (&VersionCmd{}).Run(); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	want := fmt.Sprintf("Version: %s\nSchema: %d\n", version, engine.SchemaVersion)
	if out != want {
		t.Errorf("drr version printed %q, want %q", out, want)
	}
}
