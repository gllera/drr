package main

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
)

// resetGlobals swaps in a fresh runtime carrier and restores the old one.
func resetGlobals(t *testing.T) *Globals {
	t.Helper()
	saved := globals
	globals = &Globals{}
	t.Cleanup(func() { globals = saved })
	return globals
}

// seedScopedDefaults must fill every scoped knob with compiled default or
// DRR_* env override — never leave a Go zero value, so a command that embeds
// no flag struct still runs on defaults (a zero MaxAssetSize would turn the
// asset size cap off).
func TestSeedScopedDefaults(t *testing.T) {
	t.Run("defaults_when_env_unset", func(t *testing.T) {
		g := resetGlobals(t)
		t.Setenv("DRR_MAX_ASSET_SIZE", "")
		t.Setenv("DRR_CACHE_MAX_AGE", "")
		t.Setenv("DRR_ALLOW_PRIVATE_FETCH", "")
		seedScopedDefaults(g)
		if g.MaxAssetSize != defaultMaxAssetSize {
			t.Errorf("MaxAssetSize = %d, want %d", g.MaxAssetSize, defaultMaxAssetSize)
		}
		if g.MaxFeedSize != defaultMaxFeedSize {
			t.Errorf("MaxFeedSize = %d, want %d", g.MaxFeedSize, defaultMaxFeedSize)
		}
		if g.CacheMaxAge != 72*time.Hour {
			t.Errorf("CacheMaxAge = %v, want 72h", g.CacheMaxAge)
		}
		if g.CmdTimeout != 0 {
			t.Errorf("CmdTimeout = %v, want 0 (unlimited)", g.CmdTimeout)
		}
		if g.AssetWorkers != runtime.NumCPU() {
			t.Errorf("AssetWorkers = %d, want nproc", g.AssetWorkers)
		}
		if g.CacheDir == "" {
			t.Error("CacheDir must never seed empty")
		}
		if g.NotifyAfter != 5 {
			t.Errorf("NotifyAfter = %d, want 5", g.NotifyAfter)
		}
	})

	t.Run("env_overrides", func(t *testing.T) {
		g := resetGlobals(t)
		t.Setenv("DRR_MAX_ASSET_SIZE", "7")
		t.Setenv("DRR_CACHE_MAX_AGE", "1h")
		t.Setenv("DRR_ALLOW_PRIVATE_FETCH", "true")
		t.Setenv("DRR_NOTIFY", "notify-send")
		seedScopedDefaults(g)
		if g.MaxAssetSize != 7 {
			t.Errorf("MaxAssetSize = %d, want 7 (env)", g.MaxAssetSize)
		}
		if g.CacheMaxAge != time.Hour {
			t.Errorf("CacheMaxAge = %v, want 1h (env)", g.CacheMaxAge)
		}
		if !g.AllowPrivateFetch {
			t.Error("AllowPrivateFetch = false, want true (env)")
		}
		if g.Notify != "notify-send" {
			t.Errorf("Notify = %q, want notify-send (env)", g.Notify)
		}
	})

	t.Run("malformed_env_keeps_default", func(t *testing.T) {
		g := resetGlobals(t)
		t.Setenv("DRR_MAX_ASSET_SIZE", "banana")
		t.Setenv("DRR_CMD_TIMEOUT", "not-a-duration")
		seedScopedDefaults(g)
		if g.MaxAssetSize != defaultMaxAssetSize {
			t.Errorf("MaxAssetSize = %d, want default on malformed env", g.MaxAssetSize)
		}
		if g.CmdTimeout != 0 {
			t.Errorf("CmdTimeout = %v, want default (0, unlimited) on malformed env", g.CmdTimeout)
		}
	})

	t.Run("zero_env_is_floored", func(t *testing.T) {
		// DRR_MAX_ASSET_SIZE=0 must not smuggle a zero past the seed (it
		// would turn the asset size cap off).
		g := resetGlobals(t)
		t.Setenv("DRR_MAX_ASSET_SIZE", "0")
		seedScopedDefaults(g)
		if g.MaxAssetSize != defaultMaxAssetSize {
			t.Errorf("MaxAssetSize = %d, want floor %d", g.MaxAssetSize, defaultMaxAssetSize)
		}
	})
}

// The AfterApply hooks copy kong-resolved values into globals and floor them —
// the same floors main() used to run post-parse.
func TestFlagStructsApply(t *testing.T) {
	t.Run("cycle_copies_and_floors", func(t *testing.T) {
		g := resetGlobals(t)
		f := cycleFlags{MaxAssetSize: 33, CacheDir: "/tmp/x", AssetWorkers: 2,
			CacheMaxAge: time.Hour, NotifyAfter: 9}
		if err := f.AfterApply(); err != nil {
			t.Fatal(err)
		}
		if g.MaxAssetSize != 33 || g.AssetWorkers != 2 || g.NotifyAfter != 9 {
			t.Errorf("copy failed: MaxAssetSize=%d AssetWorkers=%d NotifyAfter=%d", g.MaxAssetSize, g.AssetWorkers, g.NotifyAfter)
		}
		zero := cycleFlags{} // all zero → every floor fires
		if err := zero.AfterApply(); err != nil {
			t.Fatal(err)
		}
		if g.MaxAssetSize != defaultMaxAssetSize || g.AssetWorkers != runtime.NumCPU() || g.CacheDir == "" {
			t.Errorf("floors failed: %+v", *g)
		}
	})

	t.Run("net_copies_and_floors", func(t *testing.T) {
		g := resetGlobals(t)
		f := netFlags{MaxFeedSize: 0, CmdTimeout: time.Minute, AllowPrivateFetch: true}
		if err := f.AfterApply(); err != nil {
			t.Fatal(err)
		}
		if g.MaxFeedSize != defaultMaxFeedSize {
			t.Errorf("MaxFeedSize = %d, want floored default", g.MaxFeedSize)
		}
		if g.CmdTimeout != time.Minute || !g.AllowPrivateFetch {
			t.Errorf("copy failed: %+v", *g)
		}
	})
}

// --- parser-model pins -------------------------------------------------------

func newTestParser(t *testing.T) *kong.Kong {
	t.Helper()
	// The parser writes AfterApply values into the package globals; isolate.
	resetGlobals(t)
	var cli CLI
	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	return parser
}

// parseCLI parses args into a fresh CLI with main()'s kong options (minus the
// config resolver), pointing the process globals at it for the test, as
// main() does before ctx.Run().
func parseCLI(t *testing.T, args ...string) (*CLI, *kong.Context, error) {
	t.Helper()
	saved := globals
	t.Cleanup(func() { globals = saved })
	var cli CLI
	globals = &cli.Globals
	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	kctx, err := parser.Parse(args)
	return &cli, kctx, err
}

func nodeFlags(n *kong.Node) map[string]bool {
	names := map[string]bool{}
	for _, f := range n.Flags {
		names[f.Name] = true
	}
	return names
}

func findCmd(t *testing.T, n *kong.Node, path ...string) *kong.Node {
	t.Helper()
	for _, name := range path {
		var next *kong.Node
		for _, c := range n.Children {
			if c.Name == name {
				next = c
				break
			}
		}
		if next == nil {
			t.Fatalf("command %q not found under %q", name, n.Name)
		}
		n = next
	}
	return n
}

// flagName is the long flag kong derives from a struct field.
func flagName(f reflect.StructField) string {
	if name := f.Tag.Get("name"); name != "" {
		return name
	}
	return toKebab(f.Name)
}

// structFlagNames lists the long flags the given flag structs declare.
func structFlagNames(structs ...any) []string {
	var names []string
	for _, st := range structs {
		for f := range reflect.TypeOf(st).Fields() {
			names = append(names, flagName(f))
		}
	}
	return names
}

// The other half of the drift net, and the half that was missing: every flag
// the scoped STRUCTS declare must appear in scopedFlagNamesList. The list is
// the yaml-resolution allowlist, so a field added to a struct but not to the
// list keeps parsing and keeps showing in --help while silently losing its
// bare top-level drr.yaml key — a failure that lands on the operator, not the
// build. The tests below iterate the list, so they could never see it.
func TestScopedFlagStructsAreListed(t *testing.T) {
	listed := map[string]bool{}
	for _, n := range scopedFlagNamesList {
		listed[n] = true
	}
	declared := map[string]bool{}
	for _, st := range []any{cycleFlags{}, netFlags{}, categorizeFlags{}, aiFlags{}, summaryFlags{}, digestFlags{}} {
		rt := reflect.TypeOf(st)
		for f := range rt.Fields() {
			name := flagName(f)
			declared[name] = true
			if !listed[name] {
				t.Errorf("%s.%s declares --%s, which is missing from scopedFlagNamesList (its drr.yaml key will not resolve)",
					rt.Name(), f.Name, name)
			}
		}
	}
	for _, n := range scopedFlagNamesList {
		if !declared[n] {
			t.Errorf("scopedFlagNamesList names --%s, which no scoped struct declares", n)
		}
	}
}

// TestScopedFlagEnvNamesAreSeeded nets the OTHER axis: seedScopedDefaults
// restates every SRR_* name a second time, in string literals, so a typo there
// is invisible — the flag keeps working everywhere it is declared, and only the
// commands that embed no scoped struct quietly ignore the env var. That is
// exactly the class of bug seedScopedDefaults exists to prevent.
//
// The check is behavioural rather than textual: set every declared env var to a
// value distinguishable from the compiled default, seed a fresh Globals, and
// require the seed to have picked it up.
func TestScopedFlagEnvNamesAreSeeded(t *testing.T) {
	// Values that parse for every scoped type (int, duration, bool, string) and
	// that no compiled default uses.
	const probeInt, probeDur, probeStr = "7", "7h", "true"
	var g Globals
	for _, st := range []any{cycleFlags{}, netFlags{}} {
		rt := reflect.TypeOf(st)
		for f := range rt.Fields() {
			env := f.Tag.Get("env")
			if env == "" {
				t.Errorf("%s.%s declares no env var; every scoped flag has one", rt.Name(), f.Name)
				continue
			}
			gf := reflect.ValueOf(&g).Elem().FieldByName(f.Name)
			if !gf.IsValid() {
				t.Errorf("Globals has no %s field for %s.%s", f.Name, rt.Name(), f.Name)
				continue
			}
			var probe string
			switch {
			case f.Type == reflect.TypeFor[time.Duration]():
				probe = probeDur
			case f.Type.Kind() == reflect.Bool:
				probe = probeStr
			case f.Type.Kind() == reflect.Int:
				probe = probeInt
			default:
				probe = "probe-value"
			}
			t.Setenv(env, probe)
			g = Globals{}
			seedScopedDefaults(&g)
			if got := fmt.Sprint(gf.Interface()); got == "" || got == fmt.Sprint(reflect.Zero(f.Type).Interface()) {
				t.Errorf("%s=%s did not reach Globals.%s (seedScopedDefaults left it %v) — the env name is misspelled in one of the two places that state it",
					env, probe, f.Name, gf.Interface())
			}
			os.Unsetenv(env)
		}
	}
}

// The help-noise regression pin: no cycle/gc/net flag may sit at the root
// (flattened into every command), each must appear where embedded, and a
// plain command must carry none of them. scopedFlagNamesList doubles as the
// yaml-resolution allowlist, so this test is also the struct<->list drift net.
func TestScopedFlagsAreNotGlobal(t *testing.T) {
	parser := newTestParser(t)
	root := nodeFlags(parser.Model.Node)
	for _, name := range scopedFlagNamesList {
		if root[name] {
			t.Errorf("--%s is a root (global) flag; it must live on its embedding commands only", name)
		}
	}
	// fetch embeds the cycle and network groups; the categorize group is
	// serve's and the sorter's (D136), never a fetch's.
	fetch := nodeFlags(findCmd(t, parser.Model.Node, "fetch"))
	for _, name := range structFlagNames(cycleFlags{}, netFlags{}) {
		if !fetch[name] {
			t.Errorf("drr fetch is missing --%s", name)
		}
	}
	for _, name := range structFlagNames(categorizeFlags{}) {
		if fetch[name] {
			t.Errorf("drr fetch carries --%s", name)
		}
	}
	feedRm := nodeFlags(findCmd(t, parser.Model.Node, "feed", "rm"))
	for _, name := range scopedFlagNamesList {
		if feedRm[name] {
			t.Errorf("drr feed rm --help still carries --%s", name)
		}
	}
	preview := nodeFlags(findCmd(t, parser.Model.Node, "preview"))
	if !preview["max-feed-size"] || preview["notify"] {
		t.Error("drr preview must carry netFlags and not cycleFlags")
	}
}

// The approved tree: fetch top-level, art lists directly, the store group
// holds export/import/dedup/migrate/check, and the old top-level forms are
// GONE.
func TestCommandTree(t *testing.T) {
	parser := newTestParser(t)
	if parser.Model.Name != "drr" {
		t.Errorf("app name = %q, want drr", parser.Model.Name)
	}
	rootCmds := map[string]bool{}
	for _, c := range parser.Model.Children {
		rootCmds[c.Name] = true
	}
	for _, want := range []string{"fetch", "art", "feed", "store", "asset",
		"recipe", "watch", "preview", "serve", "mcp",
		"config", "version"} {
		if !rootCmds[want] {
			t.Errorf("top-level command %q missing", want)
		}
	}
	for _, gone := range []string{"export", "dedup", "compact"} {
		if rootCmds[gone] {
			t.Errorf("top-level command %q must have moved under store", gone)
		}
	}
	// srr's top-level `import <config.json>` is `store import` (asserted
	// below), and `drr import srr`, the one-shot srr store importer, is
	// retired (D118): no top-level `import` parses.
	for _, args := range [][]string{{"import", "cfg.json"}, {"import", "srr", "--from", "s"}} {
		if _, err := parser.Parse(args); err == nil {
			t.Errorf("drr %s parsed: there is no top-level import (the config restore is drr store import)", strings.Join(args, " "))
		}
	}
	// Removed outright: drr embeds its reader, so `frontend update` (and its
	// `frontend` group) no longer exists, drr has no syndication, `inspect`
	// (srr's pack checker) is replaced by `store check`, and `import` went
	// with the importer.
	for _, gone := range []string{"frontend", "syndicate", "inspect", "import"} {
		if rootCmds[gone] {
			t.Errorf("top-level command %q must not exist", gone)
		}
	}
	store := findCmd(t, parser.Model.Node, "store")
	for _, want := range []string{"export", "import", "dedup", "migrate", "check"} {
		findCmd(t, store, want)
	}
	if !nodeFlags(findCmd(t, store, "check"))["repair"] {
		t.Error("drr store check carries no --repair")
	}
	// `store compact` is removed: drr has no compaction in v1 (spec §3.5).
	for _, c := range store.Children {
		if c.Name == "compact" {
			t.Error("store compact must not exist")
		}
	}
	// drr mcp takes the process's fetch exclusions (D13), not the loop's
	// include selection.
	mcpFlags := nodeFlags(findCmd(t, parser.Model.Node, "mcp"))
	for _, want := range []string{"exclude-feed", "exclude-tag"} {
		if !mcpFlags[want] {
			t.Errorf("mcp lacks --%s", want)
		}
	}
	for _, gone := range []string{"tag", "feed"} {
		if mcpFlags[gone] {
			t.Errorf("mcp must not take --%s (it fetches what the client names)", gone)
		}
	}
	// art is a leaf now (the old ls/fetch children are gone).
	art := findCmd(t, parser.Model.Node, "art")
	if len(art.Children) != 0 {
		t.Errorf("art must be a leaf command, has children: %v", art.Children)
	}
	// The reclaimed shorts.
	artFlags := map[string]rune{}
	for _, f := range art.Flags {
		artFlags[f.Name] = f.Short
	}
	if artFlags["since"] != 's' || artFlags["until"] != 'u' {
		t.Errorf("art --since/--until shorts = %q/%q, want s/u", artFlags["since"], artFlags["until"])
	}
}

// D8: --force is feed rm's own flag. The global --force (srr's override of its
// store lock file) is gone: drr's store lock is SQLite's, which no flag
// disables, so the flag survives only where it means "delete the articles
// too". A root-level --force is now a usage error, which kong exits with 80
// (its exitUsageError) before any command runs, not with drr's generic 1.
func TestForceIsFeedRmsOwnFlag(t *testing.T) {
	parser := newTestParser(t)
	if nodeFlags(parser.Model.Node)["force"] {
		t.Error("--force is still a root (global) flag")
	}
	if !nodeFlags(findCmd(t, parser.Model.Node, "feed", "rm"))["force"] {
		t.Error("drr feed rm carries no --force")
	}
	_, err := parser.Parse([]string{"--force", "version"})
	var pe *kong.ParseError
	if !errors.As(err, &pe) || pe.ExitCode() != 80 {
		t.Errorf("drr --force version = %v; want kong's usage error, which exits 80", err)
	}
	if _, err := newTestParser(t).Parse([]string{"feed", "rm", "--force", "3"}); err != nil {
		t.Errorf("drr feed rm --force 3: %v", err)
	}
}

// D14: srr's store-level knobs are gone with its pack engine — the pack size
// (drr keeps bodies in drr.db), the delta tail's two caps, the batch
// cap and the GC grace window. No command carries them, and passing one is a
// usage error rather than a silently ignored option.
func TestRetiredStoreKnobsAreGone(t *testing.T) {
	parser := newTestParser(t)
	gone := []string{"pack-size", "max-deltas", "max-delta-bytes", "max-batch-bytes", "keep-manifests"}
	for _, cmd := range []string{"fetch", "serve", "mcp", "config"} {
		flags := nodeFlags(findCmd(t, parser.Model.Node, cmd))
		for _, name := range gone {
			if flags[name] {
				t.Errorf("drr %s still carries --%s", cmd, name)
			}
		}
	}
	for _, name := range gone {
		if _, err := newTestParser(t).Parse([]string{"fetch", "--" + name, "3"}); err == nil {
			t.Errorf("drr fetch --%s 3 parsed; want an unknown-flag error", name)
		}
	}
}

// D10: the data dir defaults to /srv/drr, and -o's help says what lives there.
func TestStoreFlagDefaultsToTheDataDir(t *testing.T) {
	if orig, ok := os.LookupEnv("DRR_STORE"); ok {
		os.Unsetenv("DRR_STORE")
		t.Cleanup(func() { os.Setenv("DRR_STORE", orig) })
	}
	var cli CLI
	saved := globals
	globals = &cli.Globals
	t.Cleanup(func() { globals = saved })
	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatalf("kong.New: %v", err)
	}
	if _, err := parser.Parse([]string{"version"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cli.Store != "/srv/drr" {
		t.Errorf("-o default = %q, want /srv/drr", cli.Store)
	}
	var help string
	for _, f := range parser.Model.Flags {
		if f.Name == "store" {
			help = f.Help
		}
	}
	if !strings.Contains(help, "drr.db, assets/") {
		t.Errorf("-o help = %q, want it to name drr.db and assets/", help)
	}
}

// The inbox pattern is gone (2b.5): `fetch` carries none of its flags, and
// passing one is a usage error rather than a silently ignored option.
func TestFetchHasNoSpoolFlags(t *testing.T) {
	parser := newTestParser(t)
	fetch := nodeFlags(findCmd(t, parser.Model.Node, "fetch"))
	for _, gone := range []string{"spool", "spool-name", "inbox-producers"} {
		if fetch[gone] {
			t.Errorf("drr fetch still carries --%s", gone)
		}
	}
	if _, err := parser.Parse([]string{"fetch", "--spool"}); err == nil {
		t.Error("drr fetch --spool parsed; want an unknown-flag error")
	}
}
