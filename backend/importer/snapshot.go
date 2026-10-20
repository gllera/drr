package importer

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/internal/srrimport"
	"drr/mod"
)

// maxRestarts bounds the snapshot loop: a fourth consecutive change refuses
// (design §3.1, §13.2 Q7; D66-imp-f).
const maxRestarts = 3

// keptRule is a watch rule that has both a config.gz pattern and a manifest
// floor, and compiles (design §3.3 R4).
type keptRule struct {
	name, spec string
	floor      int64
}

// snapshot is one consistent read of the srr store (design §3.1): the root,
// the manifest it names, that manifest's seen sidecar and the config read
// inside the root bracket, plus what the pre-flight derived from them.
type snapshot struct {
	root     srrimport.Root
	man      *srrimport.Manifest
	seen     *srrimport.Seen
	cfg      *srrimport.Config
	restarts int
	// ids is man.Feeds' ids, ascending.
	ids []int
	// rules are the kept watch rules, by name; floors maps each to its wf.
	rules  []keptRule
	floors map[string]int64
	// dropped names the watch rules with only one half (a pattern or a
	// floor), by name: the report's "dropped:" (design §5).
	dropped []string
	// warnings are the pre-flight's non-fatal findings (design §3.3).
	warnings []string
}

// snapshotSeams are test seams: afterManifest runs after the manifest and
// its seen sidecar are read (before config.gz is re-read), afterConfig after
// config.gz is read (before db.gz is re-read). attempt counts from 0.
type snapshotSeams struct {
	afterManifest func(attempt int)
	afterConfig   func(attempt int)
}

// takeSnapshot reads the srr store at from until one read is consistent
// (design §3.1; spec §6 "Snapshot"; D66-imp-f), then runs the pre-flight
// refusals R1–R5 on it. Everything is read-only.
func takeSnapshot(from string, seams snapshotSeams) (*snapshot, error) {
	for attempt := 0; ; attempt++ {
		s, torn, err := readSnapshot(from, attempt, seams)
		if err != nil {
			return nil, err
		}
		if !torn {
			s.restarts = attempt
			if err := s.preflight(); err != nil {
				return nil, err
			}
			return s, nil
		}
		if attempt == maxRestarts {
			return nil, fmt.Errorf("the srr store at %s changed under %d consecutive snapshots: stop its fetch loop (or retry at a quieter moment)",
				from, maxRestarts+1)
		}
		slog.Info("the srr store changed during the snapshot; restarting it", "attempt", attempt+1)
	}
}

// readSnapshot is one attempt: C0, r1, M, S, C, r2 — and M2 when m moved.
// torn reports a read the restart rule rejects.
func readSnapshot(from string, attempt int, seams snapshotSeams) (*snapshot, bool, error) {
	c0, err := srrimport.ReadGzOptional(from, "config.gz")
	if err != nil {
		return nil, false, fmt.Errorf("srr store %s: %w", from, err)
	}
	r1, err := readRoot(from)
	if err != nil {
		return nil, false, err
	}
	man, err := srrimport.ReadManifest(from, r1.ManifestNum)
	if err != nil {
		return nil, false, versionErr(from, err)
	}
	seen, err := readSeen(from, man)
	if err != nil {
		return nil, false, err
	}
	if seams.afterManifest != nil {
		seams.afterManifest(attempt)
	}
	cb, err := srrimport.ReadGzOptional(from, "config.gz")
	if err != nil {
		return nil, false, fmt.Errorf("srr store %s: %w", from, err)
	}
	cfg, err := srrimport.DecodeConfig(cb)
	if err != nil {
		return nil, false, versionErr(from, err)
	}
	if seams.afterConfig != nil {
		seams.afterConfig(attempt)
	}
	r2, err := readRoot(from)
	if err != nil {
		return nil, false, err
	}
	torn := !bytes.Equal(c0, cb)
	if r2.ManifestNum != r1.ManifestNum {
		m2, err := srrimport.ReadManifest(from, r2.ManifestNum)
		if err != nil {
			return nil, false, versionErr(from, err)
		}
		for id, f := range man.Feeds {
			if g, ok := m2.Feeds[id]; !ok || g.URL != f.URL {
				torn = true
			}
		}
		if !maps.Equal(man.WatchFrom, m2.WatchFrom) {
			torn = true
		}
	}
	return &snapshot{root: r1, man: man, seen: seen, cfg: cfg}, torn, nil
}

// readRoot reads db.gz, turning srrimport's version gate into the operator's
// message (design §3.3 R1).
func readRoot(from string) (srrimport.Root, error) {
	r, err := srrimport.ReadRoot(from)
	if err != nil {
		return r, versionErr(from, err)
	}
	return r, nil
}

// versionErr adds R1's remedy to srrimport's version errors; every other
// error passes through, wrapped (IO keeps its exit code).
func versionErr(from string, err error) error {
	switch {
	case errors.Is(err, srrimport.ErrLegacyFormat):
		n := legacyDedupDays(from)
		return fmt.Errorf("srr store %s: %w — migrate it to v3 first with srr ≥ 4.8.0 on a COPY (or with srr's fetch loop stopped): `srr -o <copy> store dedup --days %d` (%d is the store's current dedup default, so the migration changes nothing else)",
			from, err, n, n)
	case errors.Is(err, srrimport.ErrUnsupportedFormat):
		return fmt.Errorf("srr store %s: %w — drr import srr reads format v3 only", from, err)
	}
	return fmt.Errorf("srr store %s: %w", from, err)
}

// legacyDedupDays is a pre-cutover root's `dd` (its store-wide dedup
// default), else the built-in default: the N of R1's migration command.
func legacyDedupDays(from string) int {
	data, err := srrimport.ReadGz(from, "db.gz")
	if err != nil {
		return engine.DefaultDedupDays
	}
	var l struct {
		DD int `json:"dd"`
	}
	if jsonx.Unmarshal(data, &l) != nil || l.DD <= 0 {
		return engine.DefaultDedupDays
	}
	return l.DD
}

// readSeen reads the seen sidecar the manifest names. Absent is legal (an
// empty pool); corrupt refuses (D66-imp-g): srr would degrade to an empty
// pool, which would silently drop every feed's etag/last_modified/window.
func readSeen(from string, man *srrimport.Manifest) (*srrimport.Seen, error) {
	key := ""
	if man.Names != nil {
		key = man.Names.SeenKey()
	}
	if key == "" {
		return &srrimport.Seen{}, nil
	}
	data, err := srrimport.ReadGz(from, key)
	if err != nil {
		return nil, fmt.Errorf("srr store %s: seen sidecar: %w", from, err)
	}
	s, err := srrimport.ParseSeen(data)
	if err != nil {
		return nil, fmt.Errorf("srr store %s: the seen sidecar %s is corrupt (%s): importing without it would drop every feed's etag, last_modified and window rows, so the first fetch would re-ingest; refusing",
			from, key, err.Error())
	}
	return s, nil
}

// preflight is design §3.3: R2–R5 refuse (R1, the versions, refused during
// the reads), the rest warns. Nothing is written on either side; every
// refusal precedes the leftovers deletion (D66-imp-c).
func (s *snapshot) preflight() error {
	s.ids = slices.Sorted(maps.Keys(s.man.Feeds))
	// R3 (checked first: an empty URL would otherwise group under R2), then
	// R2, D4: one feed per URL, exact string, as drr's UNIQUE compares.
	byURL := map[string][]int{}
	var noURL []string
	for _, id := range s.ids {
		u := s.man.Feeds[id].URL
		if u == "" {
			noURL = append(noURL, fmt.Sprint(id))
			continue
		}
		byURL[u] = append(byURL[u], id)
	}
	if len(noURL) > 0 {
		return fmt.Errorf("srr feeds with no URL: %s (drr requires one): fix them in srr, then re-run", strings.Join(noURL, ", "))
	}
	var dups []string
	for _, u := range slices.Sorted(maps.Keys(byURL)) {
		if ids := byURL[u]; len(ids) > 1 {
			dups = append(dups, fmt.Sprintf("  %s: feeds %s", u, joinInts(ids)))
		}
	}
	if len(dups) > 0 {
		return fmt.Errorf("drr requires one feed per URL (D4), and these srr feeds share one:\n%s\nfix them in srr with `srr feed rm` or `srr feed upd -u`, then re-run",
			strings.Join(dups, "\n"))
	}
	// R5: engine.SetDedupDays refuses a negative store default.
	if s.cfg.DedupDays < 0 {
		return fmt.Errorf("config.gz's store dedup default dd = %d is negative (srr and drr both refuse a negative store default): fix it with `srr store dedup --days N`, then re-run", s.cfg.DedupDays)
	}
	// R4: a rule is kept iff it has both a pattern and a floor (spec §6), and
	// a kept spec must compile (D66-imp-h).
	s.floors = map[string]int64{}
	var bad []string
	names := slices.Sorted(maps.Keys(s.cfg.Watch))
	for name := range s.man.WatchFrom {
		if _, ok := s.cfg.Watch[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		spec, hasSpec := s.cfg.Watch[name]
		floor, hasFloor := s.man.WatchFrom[name]
		switch {
		case !hasFloor:
			s.dropped = append(s.dropped, name)
			s.warnings = append(s.warnings, fmt.Sprintf("watch rule %q has a pattern in config.gz but no floor in the manifest: dropped", name))
			continue
		case !hasSpec:
			s.dropped = append(s.dropped, name)
			s.warnings = append(s.warnings, fmt.Sprintf("watch rule %q has a floor in the manifest but no pattern in config.gz: dropped", name))
			continue
		}
		if _, err := mod.ParseMatch(spec); err != nil {
			bad = append(bad, fmt.Sprintf("watch rule %s: %v", name, err))
			continue
		}
		s.rules = append(s.rules, keptRule{name: name, spec: spec, floor: int64(floor)})
		s.floors[name] = int64(floor)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s; fix it with `srr watch set` or remove it, then re-run", strings.Join(bad, "; "))
	}
	if len(s.cfg.Out) > 0 {
		s.warnings = append(s.warnings, `config.gz's "out" member is ignored: srr syndication slots have no meaning in drr`)
	}
	absent := 0
	for id := range s.cfg.Feeds {
		if _, ok := s.man.Feeds[id]; !ok {
			absent++
		}
	}
	if absent > 0 {
		s.warnings = append(s.warnings, fmt.Sprintf("config.gz has entries for %d feeds absent from the manifest: ignored", absent))
	}
	for _, id := range s.ids {
		r := s.cfg.Feeds[id].Recipe
		if _, ok := s.cfg.Recipes[r]; r != "" && r != "default" && !ok {
			s.warnings = append(s.warnings, fmt.Sprintf("feed %d names recipe %q, which config.gz does not define: drr resolves it to default, as srr does", id, r))
		}
	}
	return nil
}

func joinInts(ids []int) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, ", ")
}
