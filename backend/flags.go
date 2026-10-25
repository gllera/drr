package main

import (
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"time"
)

// The scoped flag structs: the fetch-cycle and network knobs that used to sit
// on Globals and be flattened into every command's help. Each embedding
// command gets them as grouped flags; AfterApply (run by kong.Parse for the
// selected command only — never by tests calling Run/internals directly)
// copies the resolved values into the runtime `globals` and floors them.
// Commands that embed nothing run on seedScopedDefaults' seeds instead.

// scopedFlagNamesList names every flag the structs below, categorizeFlags
// (categorize.go), aiFlags and summaryFlags (ai.go) declare. It is BOTH the yaml-resolution allowlist
// (configResolver routes exactly these to their bare top-level drr.yaml key,
// so existing config files keep working at any command depth) and the
// help-noise test's pin. Adding a field to any scoped
// struct requires adding its flag name here — TestScopedFlagStructsAreListed
// fails on the mismatch in either direction (TestScopedFlagsAreNotGlobal only
// checks where the listed flags appear, so it cannot see a field missing from
// this list).
var scopedFlagNamesList = []string{
	"max-asset-size", "asset-process", "asset-peek", "asset-workers",
	"asset-process-timeout", "cache-dir", "cache-max-age",
	"fetch-backoff-max", "fetch-retry-max", "notify", "notify-after",
	"max-feed-size", "cmd-timeout", "allow-private-fetch",
	"categorize-key-file", "categorize-model", "categorize-effort",
	"categorize-calls", "categorize-timeout", "categorize-base-url",
	"ai-key-file", "ai-model", "ai-effort", "ai-thinking",
	"ai-timeout", "ai-daily-tokens", "ai-max-input", "ai-base-url",
	"summary-model", "summary-effort", "summary-thinking", "summary-timeout",
	"summary-daily-tokens", "summary-max-input", "summary-calls", "summary-max-calls",
	"summary-min-chars", "summary-base-url", "summary-batch", "summary-batch-every",
	"digest-model", "digest-effort", "digest-thinking", "digest-timeout",
	"digest-daily-tokens", "digest-max-input", "digest-base-url",
}

// cycleFlags: read only by a fetch cycle. Embedded in fetch, serve, mcp (and
// config, which prints resolved values).
type cycleFlags struct {
	MaxAssetSize        int           `default:"${maxAssetSize}"    env:"DRR_MAX_ASSET_SIZE" help:"Max self-hosted asset object size in KB."`
	AssetProcess        string        `env:"DRR_ASSET_PROCESS" help:"Command run on every self-hosted asset just before upload to process its bytes, e.g. transcode media. The cache file path is substituted for each {input} token, or appended as the final arg when absent. With a {output} token the command writes its result to that file and prints a {mimetype,extension} JSON to stdout, whose extension is checked against asset-peek's; without {output}, processed bytes are read from stdout. /assets/ serves an asset as the type its key's extension names and never with a Content-Encoding, so the result must be plain bytes in that format. Non-zero exit or empty output keeps the original. Skipped when the source is already uploaded. Empty disables. E.g. \"webify -m 720\" or \"conv -i {input} -o {output}\"."`
	AssetPeek           string        `env:"DRR_ASSET_PEEK" help:"Command run on every self-hosted asset (before the dedup check) to identify it: it receives the cache file path (substituted for each {input} token, or appended) and prints a {mimetype,extension,supported} JSON to stdout. The extension becomes the key's extension (so a transcoded asset carries its true output extension), which decides the Content-Type /assets/ serves; a peek that identifies nothing in a media-named file declines it as corrupt; supported=false hosts the original bytes and skips asset-process. A non-zero exit or invalid JSON falls back to the source extension. Empty disables. E.g. \"identify-asset {input}\"."`
	AssetWorkers        int           `env:"DRR_ASSET_WORKERS" default:"${nproc}" help:"Max assets processed concurrently across all feeds (peek/transcode/upload). Independent of --workers."`
	AssetProcessTimeout time.Duration `env:"DRR_ASSET_PROCESS_TIMEOUT" default:"0" help:"Timeout for a single asset-process or asset-peek command invocation (Go duration). 0 (the default) means unlimited — no deadline, since media transcoding can run arbitrarily long; the command is still bounded by run cancellation (SIGINT/SIGTERM). The shared --cmd-timeout governs ingest/mod commands only and never affects asset processing."`
	CacheDir            string        `default:"${cacheDir}"        env:"DRR_CACHE_DIR"     help:"Local download cache for external ingest media."`
	CacheMaxAge         time.Duration `env:"DRR_CACHE_MAX_AGE" default:"${cacheMaxAge}" help:"Delete ingest-cache files unused for longer than this, swept once a day in the --interval loop (at the first cycle end of each UTC day), at every run otherwise. A file a committed article consumed is removed sooner, at the end of its fetch cycle, every cycle; this sweep reclaims the rest: a dropped item's media, an interrupted download, the files a failed or discarded record kept for its retry. Cache reuse refreshes a file's mtime, so files still in use stay. 0 disables the sweep."`
	FetchBackoffMax     time.Duration `default:"${fetchBackoffMax}" env:"DRR_FETCH_BACKOFF_MAX" help:"Loop-only: cap the adaptive per-feed poll interval a dormant feed drifts to (grows as time-since-last-new/8 from --interval). 0 disables backoff (poll every feed every cycle, except that a feed's check_minutes gap still holds it, D135)."`
	FetchRetryMax       time.Duration `default:"${fetchRetryMax}" env:"DRR_FETCH_RETRY_MAX" help:"Loop-only: cap the retry interval of a FAILING feed (the loop interval doubles per consecutive failure up to this). Independent of --fetch-backoff-max, which caps dormant healthy feeds. 24h suits long-dead feeds (reached at streak 8). Needs backoff on (--fetch-backoff-max above 0); values below 1s fall back to the default."`
	Notify              string        `env:"DRR_NOTIFY" help:"Shell command run when a feed crosses --notify-after consecutive failures, and again when it recovers. Context arrives as SRR_NOTIFY_EVENT (fail|recover), _FEED, _FEED_ID, _URL, _ERROR, _STREAK. Empty (default) disables alerting."`
	NotifyAfter         int           `default:"${notifyAfter}" env:"DRR_NOTIFY_AFTER" help:"Consecutive failures before --notify fires (the crossing alerts once per outage)."`
}

func (f *cycleFlags) AfterApply() error {
	g := globals
	g.MaxAssetSize = f.MaxAssetSize
	g.AssetProcess, g.AssetPeek = f.AssetProcess, f.AssetPeek
	g.AssetWorkers, g.AssetProcessTimeout = f.AssetWorkers, f.AssetProcessTimeout
	g.CacheDir, g.CacheMaxAge = f.CacheDir, f.CacheMaxAge
	g.FetchBackoffMax, g.FetchRetryMax = f.FetchBackoffMax, f.FetchRetryMax
	g.Notify, g.NotifyAfter = f.Notify, f.NotifyAfter
	g.floorScoped()
	return nil
}

// netFlags: outbound-HTTP knobs shared by the cycle AND the probe paths
// (preview, subscribe-time discovery in feed add/upd -u/import).
type netFlags struct {
	MaxFeedSize       int           `short:"m" default:"${maxFeedSize}"     env:"DRR_MAX_FEED_SIZE" help:"Max feed download size in KB."`
	CmdTimeout        time.Duration `default:"0" env:"DRR_CMD_TIMEOUT" help:"Timeout for a single external ingest/mod command (Go duration). 0 (the default) means unlimited — no deadline; the command is still bounded by run cancellation (SIGINT/SIGTERM)."`
	AllowPrivateFetch bool          `env:"DRR_ALLOW_PRIVATE_FETCH" help:"Disable the SSRF guard, allowing fetches from private/loopback addresses. Security override — leave off unless you fetch LAN/localhost feeds."`
}

func (f *netFlags) AfterApply() error {
	g := globals
	g.MaxFeedSize = f.MaxFeedSize
	g.CmdTimeout = f.CmdTimeout
	g.AllowPrivateFetch = f.AllowPrivateFetch
	g.floorScoped()
	return nil
}

// formatFlag is the shared -f output-format flag of every record-listing verb
// (feed/recipe/watch ls+show), embedded anonymously so o.Format
// promotes. Unlike the scoped structs above it is per-command presentation, not
// a cycle knob: no AfterApply, no yaml resolution, not in scopedFlagNamesList.
type formatFlag struct {
	Format string `short:"f" default:"json" enum:"yaml,json" help:"Output format."`
}

// floorScoped enforces the value floors that used to live post-parse in
// main(): a zero/negative size cap would disable a guard (MaxFeedSize,
// MaxAssetSize), a zero worker count would stall the asset pool, and an empty
// cache dir would leave the ingest cache with no location.
// Idempotent; called by the seed and by every AfterApply.
func (g *Globals) floorScoped() {
	if g.MaxFeedSize < 1 {
		g.MaxFeedSize = defaultMaxFeedSize
	}
	if g.MaxAssetSize < 1 {
		g.MaxAssetSize = defaultMaxAssetSize
	}
	if g.AssetWorkers < 1 {
		g.AssetWorkers = runtime.NumCPU()
	}
	if g.FetchRetryMax < time.Second {
		g.FetchRetryMax = defaultFetchRetryMax
	}
	if g.CacheDir == "" {
		g.CacheDir = defaultCacheDir()
	}
}

// seedScopedDefaults fills the scoped knobs of the runtime globals with their
// compiled defaults overridden by DRR_* env vars. Runs BEFORE kong.Parse for
// every command: embedding commands overwrite via AfterApply with fully
// resolved (flag > env > yaml > default) values; a command that embeds none
// still reads defaults, never Go zero values. Yaml deliberately does NOT
// reach the seeds — a cycle knob in drr.yaml applies to the commands that
// declare the flag. A malformed env value warns and keeps the default.
func seedScopedDefaults(g *Globals) {
	g.MaxAssetSize = envInt("DRR_MAX_ASSET_SIZE", defaultMaxAssetSize)
	g.AssetProcess = envStr("DRR_ASSET_PROCESS", "")
	g.AssetPeek = envStr("DRR_ASSET_PEEK", "")
	g.AssetWorkers = envInt("DRR_ASSET_WORKERS", runtime.NumCPU())
	g.AssetProcessTimeout = envDur("DRR_ASSET_PROCESS_TIMEOUT", 0)
	g.CacheDir = envStr("DRR_CACHE_DIR", defaultCacheDir())
	g.CacheMaxAge = envDur("DRR_CACHE_MAX_AGE", defaultCacheMaxAge)
	g.FetchBackoffMax = envDur("DRR_FETCH_BACKOFF_MAX", defaultFetchBackoffMax)
	g.FetchRetryMax = envDur("DRR_FETCH_RETRY_MAX", defaultFetchRetryMax)
	g.Notify = envStr("DRR_NOTIFY", "")
	g.NotifyAfter = envInt("DRR_NOTIFY_AFTER", defaultNotifyAfter)
	g.MaxFeedSize = envInt("DRR_MAX_FEED_SIZE", defaultMaxFeedSize)
	g.CmdTimeout = envDur("DRR_CMD_TIMEOUT", 0)
	g.AllowPrivateFetch = envBool("DRR_ALLOW_PRIVATE_FETCH", false)
	g.floorScoped()
}

// env seed helpers: a set-and-nonempty env var wins when it parses; a
// malformed value warns and keeps the default (the seeded command asked
// nothing of the knob — kong still hard-errors where the flag is declared).
func envStr(name, def string) string {
	if v, ok := os.LookupEnv(name); ok && v != "" {
		return v
	}
	return def
}

func envVal[T any](name string, def T, parse func(string) (T, error)) T {
	v, ok := os.LookupEnv(name)
	if !ok || v == "" {
		return def
	}
	t, err := parse(v)
	if err != nil {
		slog.Warn("malformed env value; using default", "var", name, "value", v, "default", def)
		return def
	}
	return t
}

func envInt(name string, def int) int { return envVal(name, def, strconv.Atoi) }

func envDur(name string, def time.Duration) time.Duration {
	return envVal(name, def, time.ParseDuration)
}

func envBool(name string, def bool) bool { return envVal(name, def, strconv.ParseBool) }
