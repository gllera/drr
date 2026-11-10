package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

// The CacheDir flag has no static default (its value is computed at runtime), so
// its cycleFlags field must carry a default:"${cacheDir}" tag wired to the kong
// var, and the AfterApply hook must land the resolved value in the runtime
// globals; otherwise `drr config` / --help print a blank cache-dir line. Parse
// the real CLI like main() does and assert the default reaches globals.
func TestCacheDirDefaultResolved(t *testing.T) {
	// Ensure no ambient env var masks the default (kong's native env: handling
	// treats even an empty DRR_CACHE_DIR as a value that overrides the default).
	if orig, ok := os.LookupEnv("DRR_CACHE_DIR"); ok {
		os.Unsetenv("DRR_CACHE_DIR")
		t.Cleanup(func() { os.Setenv("DRR_CACHE_DIR", orig) })
	}

	var cli CLI
	saved := globals
	globals = &cli.Globals // mirror main(): AfterApply writes into the parsed CLI
	t.Cleanup(func() { globals = saved })

	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	// Deliberately NOT seeded: the kong default + AfterApply chain alone must
	// fill the field for the embedding command.
	if _, err := parser.Parse([]string{"config"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := defaultCacheDir()
	if globals.CacheDir != want {
		t.Errorf("CacheDir default = %q, want %q (config/--help would print blank)", globals.CacheDir, want)
	}
	if filepath.Base(want) != "drr" {
		t.Errorf("cache dir %q is not <UserCacheDir>/drr", want)
	}
}

// `drr config` (no arg) appends a masked `secrets:` section: scopes and their
// keys listed, values rendered as the shared maskSecret placeholder so the raw
// value never leaks.
func TestConfigSecretsMaskedNoArg(t *testing.T) {
	globals = &Globals{Store: "packs"}
	secrets = map[string]map[string]string{
		"telegram": {"TOKEN": "supersecret", "API_HASH": "deadbeef"},
	}
	t.Cleanup(func() { secrets = nil })

	out := captureStdout(t, func() {
		if err := (&ConfigCmd{}).Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	if !strings.Contains(out, "secrets:\n") || !strings.Contains(out, "telegram:\n") {
		t.Errorf("missing secrets section / scope\n--- got ---\n%s", out)
	}
	if !strings.Contains(out, "TOKEN: ********") {
		t.Errorf("TOKEN not masked\n--- got ---\n%s", out)
	}
	if strings.Contains(out, "supersecret") || strings.Contains(out, "deadbeef") {
		t.Errorf("secret value leaked into output\n--- got ---\n%s", out)
	}
}

// No secrets configured ⇒ no `secrets:` section at all.
func TestConfigNoSecretsOmitsSection(t *testing.T) {
	globals = &Globals{Store: "packs"}
	secrets = nil

	out := captureStdout(t, func() {
		if err := (&ConfigCmd{}).Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	if strings.Contains(out, "secrets:") {
		t.Errorf("no-secrets config must omit the secrets section\n--- got ---\n%s", out)
	}
}

// `drr config secrets` prints the masked section; `drr config secrets.<scope>`
// one scope's masked entries; `drr config secrets.<scope>.<NAME>` just the
// masked value; an unknown scope or sub-key errors.
func TestConfigSecretsKeyLookup(t *testing.T) {
	globals = &Globals{Store: "packs"}
	secrets = map[string]map[string]string{"telegram": {"TOKEN": "supersecret"}}
	t.Cleanup(func() { secrets = nil })

	section := captureStdout(t, func() {
		if err := (&ConfigCmd{Key: "secrets"}).Run(); err != nil {
			t.Fatalf("Run(secrets): %v", err)
		}
	})
	if !strings.Contains(section, "telegram:") || !strings.Contains(section, "TOKEN: ********") || strings.Contains(section, "supersecret") {
		t.Errorf("section lookup not masked\n--- got ---\n%s", section)
	}

	scope := captureStdout(t, func() {
		if err := (&ConfigCmd{Key: "secrets.telegram"}).Run(); err != nil {
			t.Fatalf("Run(secrets.telegram): %v", err)
		}
	})
	if !strings.Contains(scope, "TOKEN: ********") || strings.Contains(scope, "supersecret") {
		t.Errorf("scope lookup not masked\n--- got ---\n%s", scope)
	}

	single := captureStdout(t, func() {
		if err := (&ConfigCmd{Key: "secrets.telegram.TOKEN"}).Run(); err != nil {
			t.Fatalf("Run(secrets.telegram.TOKEN): %v", err)
		}
	})
	if !strings.Contains(single, "********") || strings.Contains(single, "supersecret") {
		t.Errorf("single-key lookup not masked\n--- got ---\n%s", single)
	}

	if err := (&ConfigCmd{Key: "secrets.NOPE"}).Run(); err == nil {
		t.Error("unknown secret scope should error")
	}
	if err := (&ConfigCmd{Key: "secrets.telegram.NOPE"}).Run(); err == nil {
		t.Error("unknown secret key should error")
	}
}

// A conventional env tag (DRR_ + screaming-snake of the field name) is
// suppressed; a hand-rolled tag that breaks the convention is still shown.
func TestGlobalEnvName(t *testing.T) {
	type g struct {
		Workers int    `env:"DRR_WORKERS"`    // conventional → suppressed
		Custom  string `env:"DRR_OTHER_NAME"` // deviates from DRR_CUSTOM → shown
		NoEnv   string ``
	}
	tt := reflect.TypeFor[g]()
	if got := globalEnvName(tt.Field(0)); got != "" {
		t.Errorf("globalEnvName(Workers) = %q, want \"\" (conventional, suppressed)", got)
	}
	if got := globalEnvName(tt.Field(1)); got != "DRR_OTHER_NAME" {
		t.Errorf("globalEnvName(Custom) = %q, want DRR_OTHER_NAME", got)
	}
	if got := globalEnvName(tt.Field(2)); got != "" {
		t.Errorf("globalEnvName(NoEnv) = %q, want empty", got)
	}
}

// maskSecret renders an unset secret as empty and a set one as the fixed
// placeholder, never the value.
func TestMaskSecret(t *testing.T) {
	if got := maskSecret(""); got != "" {
		t.Errorf("maskSecret(\"\") = %v, want empty", got)
	}
	if got := maskSecret("hunter2"); got != "********" {
		t.Errorf("maskSecret(set) = %v, want ********", got)
	}
}

// drr has no remote store backends, so `drr config` prints no backend sections
// (srr printed s3:/sftp:/http: blocks from the store config registry).
func TestConfigPrintsNoBackendSections(t *testing.T) {
	globals = &Globals{Store: "packs"}
	out := captureStdout(t, func() {
		if err := (&ConfigCmd{}).Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	for _, gone := range []string{"s3:\n", "sftp:\n", "http:\n", "https:\n"} {
		if strings.Contains(out, gone) {
			t.Errorf("config output still carries the %q section\n--- got ---\n%s", gone, out)
		}
	}
	if err := (&ConfigCmd{Key: "s3.region"}).Run(); err == nil || !strings.Contains(err.Error(), "unknown config key") {
		t.Errorf("config s3.region = %v, want unknown config key", err)
	}
}

// `drr config` prints every flag group the command takes, the summary and
// digest settings (D156, D159) included, and answers each by name: it took
// --summary-* and --digest-* and printed neither.
func TestConfigPrintsTheSummaryAndDigestFlags(t *testing.T) {
	saved := globals
	globals = &Globals{Store: "/srv/drr"}
	t.Cleanup(func() { globals = saved })
	cmd := &ConfigCmd{
		Summary: summaryFlags{SummaryModel: "claude-test-summary", SummaryBatch: true},
		Digest:  digestFlags{DigestModel: "claude-test-digest"},
	}
	out := captureStdout(t, func() {
		if err := cmd.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	for _, want := range []string{"\nsummary-model: claude-test-summary\n", "\nsummary-batch: true\n", "\ndigest-model: claude-test-digest\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("drr config lacks %q:\n%s", want, out)
		}
	}
	for key, want := range map[string]string{"summary-model": "claude-test-summary\n", "digest-model": "claude-test-digest\n"} {
		cmd.Key = key
		got := captureStdout(t, func() {
			if err := cmd.Run(); err != nil {
				t.Errorf("config %s: %v", key, err)
			}
		})
		if got != want {
			t.Errorf("config %s = %q, want %q", key, got, want)
		}
	}
}

// D14 and D8: `drr config` prints every knob a command can still set, and
// none of srr's retired ones — the pack size, the delta-tail and batch caps,
// the GC window, and the global --force.
func TestConfigPrintsNoRetiredKnobs(t *testing.T) {
	g := &Globals{Store: "/srv/drr"}
	seedScopedDefaults(g)
	saved := globals
	globals = g
	t.Cleanup(func() { globals = saved })
	out := captureStdout(t, func() {
		if err := (&ConfigCmd{}).Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	for _, gone := range []string{"pack-size:", "max-deltas:", "max-delta-bytes:", "max-batch-bytes:", "keep-manifests:", "force:"} {
		if strings.Contains(out, gone) {
			t.Errorf("config output still prints %q\n--- got ---\n%s", gone, out)
		}
	}
	for _, kept := range []string{"store: /srv/drr", "max-asset-size:", "notify-after:", "max-feed-size:"} {
		if !strings.Contains(out, kept) {
			t.Errorf("config output lacks %q\n--- got ---\n%s", kept, out)
		}
	}
}
