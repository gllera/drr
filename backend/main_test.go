package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	kongyaml "github.com/alecthomas/kong-yaml"
	"gopkg.in/yaml.v3"
)

// readConfig resolves the YAML config source in precedence order: the inline
// $DRR_CONFIG_INLINE bytes, else the $DRR_CONFIG file, else the
// $XDG_CONFIG_HOME/drr/drr.yaml fallback; a missing file is empty, not an error.
func TestReadConfig(t *testing.T) {
	t.Run("inline_wins_over_path", func(t *testing.T) {
		t.Setenv("DRR_CONFIG_INLINE", "store: inline\n")
		t.Setenv("DRR_CONFIG", "/should/not/be/read.yaml")
		data, err := readConfig()
		if err != nil {
			t.Fatalf("readConfig: %v", err)
		}
		if string(data) != "store: inline\n" {
			t.Errorf("data = %q, want the inline bytes", data)
		}
	})

	t.Run("path_over_xdg_fallback", func(t *testing.T) {
		t.Setenv("DRR_CONFIG_INLINE", "")
		dir := t.TempDir()
		path := filepath.Join(dir, "cfg.yaml")
		if err := os.WriteFile(path, []byte("store: fromfile\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DRR_CONFIG", path)
		// An XDG file that must be ignored because DRR_CONFIG is set.
		xdg := t.TempDir()
		if err := os.MkdirAll(filepath.Join(xdg, "drr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(xdg, "drr", "drr.yaml"), []byte("store: fromxdg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("XDG_CONFIG_HOME", xdg)

		data, err := readConfig()
		if err != nil {
			t.Fatalf("readConfig: %v", err)
		}
		if string(data) != "store: fromfile\n" {
			t.Errorf("data = %q, want the DRR_CONFIG file bytes", data)
		}
	})

	t.Run("xdg_fallback", func(t *testing.T) {
		t.Setenv("DRR_CONFIG_INLINE", "")
		t.Setenv("DRR_CONFIG", "")
		xdg := t.TempDir()
		if err := os.MkdirAll(filepath.Join(xdg, "drr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(xdg, "drr", "drr.yaml"), []byte("store: fromxdg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("XDG_CONFIG_HOME", xdg)

		data, err := readConfig()
		if err != nil {
			t.Fatalf("readConfig: %v", err)
		}
		if string(data) != "store: fromxdg\n" {
			t.Errorf("data = %q, want the XDG-fallback bytes", data)
		}
	})

	t.Run("missing_file_is_empty_not_error", func(t *testing.T) {
		t.Setenv("DRR_CONFIG_INLINE", "")
		t.Setenv("DRR_CONFIG", filepath.Join(t.TempDir(), "does-not-exist.yaml"))
		data, err := readConfig()
		if err != nil {
			t.Fatalf("readConfig on a missing file must not error: %v", err)
		}
		if len(data) != 0 {
			t.Errorf("data = %q, want empty (missing file)", data)
		}
	})
}

// configResolver: env > yaml, and the scoped (moved) flags resolve from their
// TOP-LEVEL drr.yaml key regardless of command depth — the boxes' existing
// config files keep working with zero edits — while per-command flags can
// never be captured by a stray top-level key.
func TestConfigResolver(t *testing.T) {
	type fetchCmd struct {
		NotifyAfter int    `env:"DRR_NOTIFY_AFTER"` // scoped: in scopedYAMLFlags
		Interval    string ``                       // per-command: NOT in the set
	}
	type resolverCLI struct {
		Store string   `env:"DRR_STORE"`
		Fetch fetchCmd `cmd:""`
	}
	yamlSrc := []byte("store: fromyaml\nnotify-after: 42\ninterval: fromtoplevel\n")

	parse := func(t *testing.T, args []string) *resolverCLI {
		t.Helper()
		inner, err := kongyaml.Loader(bytes.NewReader(yamlSrc))
		if err != nil {
			t.Fatalf("kongyaml.Loader: %v", err)
		}
		var root map[string]any
		if err := yaml.Unmarshal(yamlSrc, &root); err != nil {
			t.Fatalf("yaml.Unmarshal: %v", err)
		}
		var c resolverCLI
		parser, err := kong.New(&c, kong.Name("test"), kong.Resolvers(configResolver(inner, root)))
		if err != nil {
			t.Fatalf("kong.New: %v", err)
		}
		if _, err := parser.Parse(args); err != nil {
			t.Fatalf("parse: %v", err)
		}
		return &c
	}

	t.Run("env_wins_over_yaml", func(t *testing.T) {
		t.Setenv("DRR_STORE", "fromenv")
		if got := parse(t, []string{"fetch"}).Store; got != "fromenv" {
			t.Errorf("Store = %q, want fromenv (env beats the config file)", got)
		}
	})

	t.Run("empty_env_falls_through_to_yaml", func(t *testing.T) {
		t.Setenv("DRR_STORE", "")
		if got := parse(t, []string{"fetch"}).Store; got != "fromyaml" {
			t.Errorf("Store = %q, want fromyaml (empty env falls through)", got)
		}
	})

	t.Run("scoped_flag_reads_top_level_key_at_depth", func(t *testing.T) {
		// UNSET, not empty: kong's native env handling parses a set-but-empty
		// int env var and hard-errors before any resolver runs (pre-existing
		// kong behavior, unchanged by the move — only string flags fall through).
		if orig, ok := os.LookupEnv("DRR_NOTIFY_AFTER"); ok {
			os.Unsetenv("DRR_NOTIFY_AFTER")
			t.Cleanup(func() { os.Setenv("DRR_NOTIFY_AFTER", orig) })
		}
		if got := parse(t, []string{"fetch"}).Fetch.NotifyAfter; got != 42 {
			t.Errorf("NotifyAfter = %d, want 42 (top-level yaml key must reach the scoped flag)", got)
		}
	})

	t.Run("env_beats_top_level_key_for_scoped_flag", func(t *testing.T) {
		t.Setenv("DRR_NOTIFY_AFTER", "9")
		if got := parse(t, []string{"fetch"}).Fetch.NotifyAfter; got != 9 {
			t.Errorf("NotifyAfter = %d, want 9 (env beats yaml through the clause)", got)
		}
	})

	t.Run("per_command_flag_never_captured_by_top_level_key", func(t *testing.T) {
		if got := parse(t, []string{"fetch"}).Fetch.Interval; got != "" {
			t.Errorf("Interval = %q, want empty (a stray top-level key must not leak into per-command flags)", got)
		}
	})
}

// A cron health check must be able to tell the failure CLASSES apart without
// scraping the message. A usage error is kong's own exit 80, before any
// command runs (TestForceIsFeedRmsOwnFlag pins it).
func TestExitCodeForClassifiesFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"lock contention", fmt.Errorf("create lock file: %w", os.ErrExist), exitLocked},
		{"validation", fmt.Errorf("3 issue(s) found: %w", errValidation), exitValidation},
		{"store missing", fmt.Errorf("open drr.db: %w", fs.ErrNotExist), exitStoreIO},
		{"store permission", fmt.Errorf("open store: %w", fs.ErrPermission), exitStoreIO},
		{"anything else", errors.New("bad recipe reference"), exitGeneric},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := exitCodeFor(c.err); got != c.want {
				t.Errorf("exitCodeFor(%v) = %d, want %d", c.err, got, c.want)
			}
		})
	}
}

// drr has only the local filesystem backend: every command refuses a data dir
// spelled as a URL before anything opens it (validateLocalStore, called from
// main and from store migrate).
func TestValidateLocalStore(t *testing.T) {
	for _, ok := range []string{"packs", "/srv/drr", "./data", "rel/dir", "/tmp/a:b"} {
		if err := validateLocalStore(ok); err != nil {
			t.Errorf("validateLocalStore(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"s3://bucket/prefix", "sftp://host/path", "https://cdn.example.com/store", "http://h/x", "file:///srv/drr"} {
		err := validateLocalStore(bad)
		if err == nil || !strings.Contains(err.Error(), "local directory") {
			t.Errorf("validateLocalStore(%q) = %v, want a local-directory refusal", bad, err)
		}
	}
}

// D226: a config key no flag reads is listed, so startup
// WARNs it instead of dropping a misspelled setting in silence. The lookup
// replays the resolver's: a command's flag nests under its path (or takes
// its flat dashed key when no map shadows it), a scoped flag is read at the
// top level only, an unknown map is listed once, not its children, and the
// secrets section and a key with no value are never listed.
func TestUnknownConfigKeys(t *testing.T) {
	var cli CLI
	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatal(err)
	}
	unknown := func(src string) []string {
		t.Helper()
		var root map[string]any
		if err := yaml.Unmarshal([]byte(src), &root); err != nil {
			t.Fatal(err)
		}
		return unknownConfigKeys(parser.Model, root)
	}
	const typos = `store: /srv/drr
workers: 4
ai-key-file: /etc/drr/ai-key
ai-key-fil: /etc/drr/ai-key
summary-batch: true
serve:
  addr: 127.0.0.1:8089
  interval: 5m
  intervall: 5m
serve-addr: 127.0.0.1:1
fetch:
  cache-dir: /var/cache/drr
feed:
  add:
    title: T
    titel: T
sevre:
  addr: 127.0.0.1:1
notify:
servr:
secrets:
  tg:
    TOKEN: x
`
	want := []string{"ai-key-fil", "feed.add.titel", "fetch.cache-dir", "serve-addr", "serve.intervall", "sevre"}
	if got := unknown(typos); !slices.Equal(got, want) {
		t.Errorf("unknown keys = %q, want %q", got, want)
	}
	// What the resolver does read is never listed: the flat dashed key when
	// no map shadows it, and a whole flag group's empty map.
	if got := unknown("serve-addr: 127.0.0.1:1\nmcp: {}\ncategorize-model: x\n"); len(got) != 0 {
		t.Errorf("unknown keys = %q, want none", got)
	}

	// $DRR_CONFIG_INLINE goes the same way, and the warnings go to slog
	// (stderr), never to stdout, which stdio `drr mcp` speaks JSON-RPC on.
	t.Setenv("DRR_CONFIG_INLINE", typos)
	data, err := readConfig()
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	lines, _ := tapLog(t, "config key")
	out := captureCmdStdout(t)
	warnUnknownConfigKeys(parser.Model, root)
	for _, k := range want {
		select {
		case l := <-lines:
			if !strings.HasPrefix(l, "config key "+k+" sets nothing") {
				t.Errorf("warning %q, want one for %s", l, k)
			}
		default:
			t.Fatalf("no warning for %s", k)
		}
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", out)
	}
}
