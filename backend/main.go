package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"drr/engine"
	"drr/ingest"
	"drr/mod"

	"github.com/alecthomas/kong"
	kongyaml "github.com/alecthomas/kong-yaml"
	"gopkg.in/yaml.v3"
)

var version = "development"
var globals *Globals

// Size-global defaults, single-sourced: each is fed to kong as a default via
// kong.Vars (so it shows in --help) AND used as the post-parse floor below, so
// the literal lives in exactly one place per field.
const (
	defaultMaxFeedSize  = 5000
	defaultMaxAssetSize = 25000

	// The scoped-knob defaults seedScopedDefaults also seeds. They live here
	// for the same reason as the two above: the kong tag and the seed are
	// two consumers of one value, and nothing compares them — a default
	// changed in the tag alone would give `drr fetch` one value and a
	// non-embedding command that still reaches the writer another.
	defaultCacheMaxAge     = 72 * time.Hour
	defaultFetchBackoffMax = time.Hour
	defaultFetchRetryMax   = time.Hour
	defaultNotifyAfter     = 5
)

type Globals struct {
	Workers int    `short:"w" default:"${nproc}" env:"DRR_WORKERS" help:"Number of concurrent downloads."`
	Store   string `short:"o" default:"/srv/drr" env:"DRR_STORE" help:"Data directory (drr.db, assets/)."`
	Debug   bool   `short:"d" env:"DRR_DEBUG" help:"Enable debug mode."`

	// Scoped knobs — no longer global flags (kong:"-"). Their kong
	// declarations live on the shared structs in flags.go, embedded by the
	// commands that read them (fetch, serve, mcp, preview,
	// feed add/upd/import, config); every other command runs on
	// seedScopedDefaults' default+env seeds. This struct stays the single
	// runtime carrier the fetch path, notify.go and the mod applies read,
	// and `drr config` prints every knob.
	MaxFeedSize         int           `kong:"-"`
	MaxAssetSize        int           `kong:"-"`
	AssetProcess        string        `kong:"-"`
	AssetPeek           string        `kong:"-"`
	AssetWorkers        int           `kong:"-"`
	AssetProcessTimeout time.Duration `kong:"-"`
	CacheDir            string        `kong:"-"`
	CacheMaxAge         time.Duration `kong:"-"`
	FetchBackoffMax     time.Duration `kong:"-"`
	FetchRetryMax       time.Duration `kong:"-"`
	CmdTimeout          time.Duration `kong:"-"`
	AllowPrivateFetch   bool          `kong:"-"`
	Notify              string        `kong:"-"`
	NotifyAfter         int           `kong:"-"`
}

type FeedGroup struct {
	Add    AddCmd    `cmd:"" help:"Subscribe to a new RSS feed."`
	Upd    UpdCmd    `cmd:"" help:"Update an existing feed."`
	Rm     RmCmd     `cmd:"" help:"Unsubscribe from feed(s)."`
	Ls     LsCmd     `cmd:"" help:"List feeds."`
	Show   ShowCmd   `cmd:"" help:"Print one feed's record."`
	Edit   EditCmd   `cmd:"" help:"Open a feed record in $EDITOR and apply on save."`
	Apply  ApplyCmd  `cmd:"" help:"Upsert feeds from JSON (object or array)."`
	Import ImportCmd `cmd:"" help:"Import opml feeds file."`
	Export ExportCmd `cmd:"" help:"Export feeds as OPML (inverse of import)."`
}

type StoreGroup struct {
	Edit    StoreEditCmd    `cmd:"" help:"Edit the whole store configuration as one YAML document in $VISUAL or $EDITOR: every change is listed, a deletion with its cost, and applied only once confirmed."`
	Export  ExportAllCmd    `cmd:"" help:"Write the whole store configuration (feeds, recipes, watch rules, transforms, categories, relevance profile, default duplicate window) as JSON, or YAML with -f yaml."`
	Import  ImportAllCmd    `cmd:"" help:"Restore a configuration written by 'drr store export', JSON or YAML (feeds matched by url; fetch state untouched; nothing deleted)."`
	Dedup   DedupCmd        `cmd:"" help:"Print or set the default duplicate window (in days)."`
	Migrate StoreMigrateCmd `cmd:"" help:"Create or migrate drr.db in the data dir to this binary's schema version."`
	Check   StoreCheckCmd   `cmd:"" help:"Check the store's consistency: drr.db's integrity, the title index, every counter and asset reference (exit 4 on an inconsistency). --repair rewrites what a recount can fix."`
	Backup  StoreBackupCmd  `cmd:"" help:"Write a consistent copy of drr.db into DIR while drr runs (SQLite's VACUUM INTO); --assets also links the assets it references. Restore DIR/drr.db and DIR/assets/ together."`
	Vacuum  StoreVacuumCmd  `cmd:"" help:"Rebuild drr.db without its free pages and print its size before and after. It holds the write lock for the whole run (seconds per 100,000 articles) and needs about twice the file free: run it with drr stopped or at a quiet moment."`
}

type CLI struct {
	Globals
	Fetch     FetchCmd       `cmd:"" help:"Fetch feed articles (one cycle, or a loop with --interval)."`
	Art       ArtCmd         `cmd:"" aliases:"a" help:"List stored articles."`
	Feed      FeedGroup      `cmd:"" aliases:"f" help:"Feed management."`
	StoreCmd  StoreGroup     `cmd:"" name:"store" help:"Store-level operations: config edit/export/import, dedup default, migrate, check, backup, vacuum."`
	Asset     AssetGroup     `cmd:"" help:"Self-hosted asset tooling (repair a stored object)."`
	Recipe    RecipeGroup    `cmd:"" help:"Manage processing recipes (named {ingest, pipe} bundles)."`
	Trace     TraceGroup     `cmd:"" help:"The flight recorder: list, inspect, replay and keep the recorded fetches."`
	Watch     WatchGroup     `cmd:"" help:"Manage keyword watchlists (named per-article match rules)."`
	Transform TransformGroup `cmd:"" help:"Manage AI transforms (named specs a #ai pipe step runs)."`
	Category  CategoryGroup  `cmd:"" help:"Manage the category tree the articles are sorted into."`
	Preview   PreviewCmd     `cmd:"" aliases:"p" help:"Preview processed feed articles in a browser."`
	Serve     ServeCmd       `cmd:"" help:"Serve the reader, its read API, the admin API and /assets/ (and optionally the fetch loop)."`
	Mcp       McpCmd         `cmd:"" help:"Serve the drr MCP tool interface over stdio."`
	Config    ConfigCmd      `cmd:"" aliases:"c" help:"Print resolved configuration."`
	GenTS     GenTSCmd       `cmd:"" name:"gen-ts" hidden:"" help:"Generate frontend/src/js/format.gen.ts and config-schema.gen.ts from the Go declarations."`
	Version   VersionCmd     `cmd:"" help:"Print version information."`
}

type VersionCmd struct{}

// Run prints the build and the drr.db schema version it reads and writes. The
// Schema line is scripts/drr-deploy's contract: a deploy whose binary changes
// it migrates the store, one that keeps it only restarts (D123).
func (o *VersionCmd) Run() error {
	fmt.Println("Version:", version)
	fmt.Println("Schema:", engine.SchemaVersion)
	return nil
}

func fatal(msg string, attr ...any) {
	slog.Error(msg, attr...)
	os.Exit(1)
}

// readConfig returns YAML config bytes from $DRR_CONFIG_INLINE if set, otherwise
// reads the file at $DRR_CONFIG (default $XDG_CONFIG_HOME/drr/drr.yaml).
// A missing file yields empty bytes, not an error.
func readConfig() ([]byte, error) {
	if conf := os.Getenv("DRR_CONFIG_INLINE"); conf != "" {
		return []byte(conf), nil
	}

	configPath := os.Getenv("DRR_CONFIG")
	if configPath == "" {
		configDir := os.Getenv("XDG_CONFIG_HOME")
		if configDir == "" {
			home, _ := os.UserHomeDir()
			configDir = filepath.Join(home, ".config")
		}
		configPath = filepath.Join(configDir, "drr", "drr.yaml")
	}

	data, err := os.ReadFile(configPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading config %s: %w", configPath, err)
	}
	return data, nil
}

// defaultCacheDir computes the fallback ingest-media cache location used when
// --cache-dir/DRR_CACHE_DIR is unset: os.UserCacheDir()/drr (i.e. $XDG_CACHE_HOME
// or ~/.cache) → $TMPDIR/drr. Always non-empty. Registered as the kong ${cacheDir}
// var so this resolved path becomes the CacheDir flag default — visible in --help
// and `drr config` — and re-applied as the post-parse floor in main(), so
// globals.CacheDir is ALWAYS set (an explicitly empty `cache-dir:` in YAML would
// otherwise slip past the kong default). The cache is disposable (the store
// remains the source of truth), so a less-ideal location only costs re-downloads.
func defaultCacheDir() string {
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "drr")
	}
	return filepath.Join(os.TempDir(), "drr")
}

// scopedYAMLFlags routes the flags whose kong declarations moved off Globals
// (flags.go) to their bare TOP-LEVEL drr.yaml key. kong-yaml resolves a flag
// at its command path ("fetch-cache-dir"), which would orphan the top-level
// keys existing config files use; this set restores those — and ONLY those,
// so a stray top-level "interval:" or "tag:" can never be captured by a
// per-command flag.
var scopedYAMLFlags = toSet(scopedFlagNamesList)

// configResolver wraps the kong-yaml resolver with the two drr-specific rules:
// (1) an explicitly-set, non-empty DRR_* env var wins over the config file,
// restoring the documented precedence (CLI flag > env var > config file >
// default) — kong applies a flag's env: tag during Reset but does not record
// the value as "already set", so a later-running config resolver would
// otherwise silently override a DRR_*-provided value, e.g. a stale `store:`
// in drr.yaml beating DRR_STORE (CLI flags are unaffected: kong records those
// before resolvers run); (2) the scoped flags resolve from their bare
// top-level yaml key at any command depth.
func configResolver(inner kong.Resolver, root map[string]any) kong.Resolver {
	return kong.ResolverFunc(func(ctx *kong.Context, parent *kong.Path, flag *kong.Flag) (any, error) {
		for _, env := range flag.Tag.Envs {
			// A set-but-empty env var is treated as unset (matching the
			// DRR_CONFIG_INLINE convention) so a blank DRR_* doesn't suppress the
			// YAML/default value and leave the flag empty.
			if v, ok := os.LookupEnv(env); ok && v != "" {
				return nil, nil
			}
		}
		if scopedYAMLFlags[flag.Name] {
			return root[flag.Name], nil // nil when absent → the kong default applies
		}
		return inner.Resolve(ctx, parent, flag)
	})
}

// warnUnknownConfigKeys WARNs, on stderr through slog, each key of the YAML
// config that no flag reads (D226): a misspelled
// `serve: {intervall: 5m}` or `ai-key-fil:` is otherwise dropped in silence.
// A warning, not a refusal: an existing config may hold a stale key.
func warnUnknownConfigKeys(app *kong.Application, root map[string]any) {
	for _, k := range unknownConfigKeys(app, root) {
		slog.Warn("config key " + k + " sets nothing: no flag reads it there (misspelled, or at the wrong level?)")
	}
}

// unknownConfigKeys lists, sorted and dotted ("serve.intervall"), the keys of
// root that no flag of app reads, any command's (a key another command reads
// is not unknown). It replays the reads configResolver makes: a scoped flag
// reads its bare top-level key only, and every other flag reads what
// kongyaml.Loader's lookup finds at its command path. A key under one no flag
// descends into is not listed: its parent is. The secrets section has a shape
// of its own (parseSecrets), and a key with no value sets nothing either way.
func unknownConfigKeys(app *kong.Application, root map[string]any) []string {
	read, into := map[string]bool{}, map[string]bool{}
	var visit func(n *kong.Node, cmd []string)
	visit = func(n *kong.Node, cmd []string) {
		for _, f := range n.Flags {
			if scopedYAMLFlags[f.Name] {
				read["."+f.Name] = true
				continue
			}
			path := strings.Split(strings.Join(append(slices.Clone(cmd), f.Name), "-"), "-")
			markYAMLReads(root, "", path, read, into)
		}
		for _, c := range n.Children {
			visit(c, append(slices.Clone(cmd), c.Name))
		}
	}
	visit(app.Node, nil)
	read[".secrets"] = true
	var unknown []string
	var walk func(m map[string]any, at string)
	walk = func(m map[string]any, at string) {
		for k, v := range m {
			p := at + "." + k
			switch child, isMap := v.(map[string]any); {
			case read[p], v == nil:
			case into[p] && isMap:
				walk(child, p)
			default:
				unknown = append(unknown, p[1:])
			}
		}
	}
	walk(root, "")
	slices.Sort(unknown)
	return unknown
}

// markYAMLReads marks what kong-yaml's lookup of path reads in m (kongyaml
// v0.2.0's find): the first prefix of path, joined by "-", that is a map in m
// is descended into (into) with the rest of path, the whole map read when no
// path is left; with none, the key of the whole path is read.
func markYAMLReads(m map[string]any, at string, path []string, read, into map[string]bool) {
	for i := range path {
		k := strings.Join(path[:i+1], "-")
		if child, ok := m[k].(map[string]any); ok {
			if i+1 == len(path) {
				read[at+"."+k] = true
				return
			}
			into[at+"."+k] = true
			markYAMLReads(child, at+"."+k, path[i+1:], read, into)
			return
		}
	}
	read[at+"."+strings.Join(path, "-")] = true
}

// kongOptions is the single source of the CLI's kong configuration; the
// parser-model tests build the same tree main() parses. resolver may be nil
// (tests that don't exercise config resolution).
func kongOptions(resolver kong.Resolver) []kong.Option {
	opts := []kong.Option{
		kong.Vars{
			"nproc":        fmt.Sprint(runtime.NumCPU()),
			"maxFeedSize":  fmt.Sprint(defaultMaxFeedSize),
			"maxAssetSize": fmt.Sprint(defaultMaxAssetSize),
			// Rendered as whole hours, the form an operator writes and the
			// form --help showed before these two moved here (Duration.String
			// would print "72h0m0s").
			"cacheMaxAge":     fmt.Sprintf("%dh", defaultCacheMaxAge/time.Hour),
			"fetchBackoffMax": fmt.Sprintf("%dh", defaultFetchBackoffMax/time.Hour),
			"fetchRetryMax":   fmt.Sprintf("%dh", defaultFetchRetryMax/time.Hour),
			"notifyAfter":     fmt.Sprint(defaultNotifyAfter),
			"cacheDir":        defaultCacheDir(),
		},
		kong.Name("drr"),
		kong.Description("drr — an RSS reader with a server-read API."),
		kong.ShortUsageOnError(),
		kong.ConfigureHelp(kong.HelpOptions{
			Compact:             true,
			FlagsLast:           true,
			NoExpandSubcommands: true,
		}),
	}
	if resolver != nil {
		opts = append(opts, kong.Resolvers(resolver))
	}
	return opts
}

func main() {
	// Route all slog output (the default handler writes via the log package)
	// through the terminal status line, so a log record and the in-place fetch
	// stats line never garble each other. Pure passthrough when stderr isn't a
	// tty or no status is drawn.
	log.SetOutput(status)

	var cli CLI
	globals = &cli.Globals
	// Seed the scoped knobs (compiled default + DRR_* env) BEFORE Parse:
	// commands embedding the flag structs overwrite these via AfterApply with
	// fully-resolved values; the rest never run on Go zero values (flags.go).
	seedScopedDefaults(globals)

	configData, err := readConfig()
	if err != nil {
		fatal(err.Error())
	}

	resolver, err := kongyaml.Loader(bytes.NewReader(configData))
	if err != nil {
		fatal("parsing config", "err", err)
	}

	// The raw top-level document, for the scoped-flag clause in configResolver.
	var rootCfg map[string]any
	if err := yaml.Unmarshal(configData, &rootCfg); err != nil {
		fatal("parsing config", "err", err)
	}

	ctx := kong.Parse(&cli, kongOptions(configResolver(resolver, rootCfg))...)
	warnUnknownConfigKeys(ctx.Model, rootCfg) // stderr: stdio `drr mcp` owns stdout

	if secrets, err = parseSecrets(configData); err != nil {
		fatal("loading secrets", "err", err)
	}

	if globals.Debug {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	if globals.Store == "" {
		fatal("store path is required")
	}
	if err := validateLocalStore(globals.Store); err != nil {
		fatal(err.Error())
	}

	if globals.Workers < 1 {
		globals.Workers = runtime.NumCPU()
	}
	// The scoped-knob floors (MaxFeedSize/MaxAssetSize/AssetWorkers/CacheDir)
	// live in Globals.floorScoped (flags.go), run by the seed and by every
	// flag struct's AfterApply.

	// Identify this build to feed publishers: "drr/<version> (+repo)" is the
	// shape feed readers are expected to send, and the version is the same one
	// `drr version` prints.
	ingest.SetUserAgent(ingest.UserAgentFor(version))

	// Apply the resolved config into the mod package (its external-command
	// timeout + SSRF opt-out were formerly read straight from the environment).
	mod.CmdTimeout = globals.CmdTimeout
	mod.SetAllowPrivateFetch(globals.AllowPrivateFetch)
	// #selfhost enforces the asset size cap at download (KB → bytes).
	mod.MaxAssetSize = int64(globals.MaxAssetSize) * (1 << 10)
	// drr.yaml `secrets:` merged into external ingest/mod command environments.
	mod.SetSecrets(secrets)

	err = ctx.Run()
	// Every command shares the process's one store (openStore); it closes
	// once, here, whatever the command was and however it ended. serve and
	// mcp have waited for their fetch cycle by then (D104).
	closeStore()
	if err != nil {
		slog.Error(err.Error())
		os.Exit(exitCodeFor(err))
	}
}

// Exit codes. A cron health check must be able to tell "the store is broken"
// from "someone else holds the lock" from "I could not read the store" without
// scraping the message. A usage error never reaches them: kong exits 80 (its
// exitUsageError) before any command runs.
const (
	exitGeneric    = 1 // anything unclassified, and fatal()'s startup failures
	exitLocked     = 3 // another process (or in-process writer) holds the store
	exitValidation = 4 // drr store check found store inconsistencies
	exitStoreIO    = 5 // the store could not be read/written
)

// validateLocalStore refuses a data dir that is not a local directory: drr has
// only the local filesystem backend (spec §2.4), so an s3://, sftp:// or
// http(s):// store — or any other URL — is a configuration error, reported
// before anything opens it. main() calls it for every command; `store migrate`
// calls it again because its tests run it without main().
func validateLocalStore(dir string) error {
	if strings.Contains(dir, "://") {
		return fmt.Errorf("drr's data dir is a local directory, got %q", dir)
	}
	return nil
}

// errValidation marks a store-consistency failure (as opposed to a config or
// IO error), so `drr store check` exits with its own code and a cron health
// check can tell "the store is broken" from "I could not look". A refused
// category source (a claimed tag or feed, the cap, a missing feed) carries it
// too, so `category add|set` and `store import` exit 4 on a bad request.
var errValidation = errors.New("store validation failed")

func exitCodeFor(err error) int {
	switch {
	case errors.Is(err, os.ErrExist):
		return exitLocked
	case errors.Is(err, errValidation):
		return exitValidation
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return exitStoreIO
	}
	return exitGeneric
}
