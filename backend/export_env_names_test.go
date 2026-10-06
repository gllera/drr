package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/mod"
)

// The configuration INPUTS are DRR_*; the names drr EXPORTS to child
// processes keep srr's spelling on purpose (spec §2.1, decision D24) —
// srr-toolbox scripts read them. This pins the notify hook's six names and a
// secret scope's names passing through verbatim in one place; SRR_ASSET_DIR
// (external pipe steps) is pinned by mod/main_test.go's
// TestModuleExternalAssetDir.
func TestExportedEnvNamesKeepSRRPrefix(t *testing.T) {
	testGlobals(t, Globals{})
	out := filepath.Join(t.TempDir(), "env.txt")
	globals.Notify = "env > " + out
	mod.SetSecrets(map[string]map[string]string{"tg": {"SRR_TG_SESSION": "s3cret"}})
	t.Cleanup(func() { mod.SetSecrets(nil) })

	ch := &Feed{id: 7, Title: "T", URL: "https://example.com/f", FetchError: "boom", FailStreak: 3}
	runNotify(context.Background(), ch, notifyFail)

	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	env := string(b)
	for _, want := range []string{
		"SRR_NOTIFY_EVENT=fail", "SRR_NOTIFY_FEED=T", "SRR_NOTIFY_FEED_ID=7",
		"SRR_NOTIFY_URL=https://example.com/f", "SRR_NOTIFY_ERROR=boom", "SRR_NOTIFY_STREAK=3",
		"SRR_TG_SESSION=s3cret",
	} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("notify env lacks %q", want)
		}
	}
	if strings.Contains(env, "DRR_NOTIFY_") || strings.Contains(env, "DRR_TG_") {
		t.Errorf("an exported name was renamed to DRR_:\n%s", env)
	}
}
