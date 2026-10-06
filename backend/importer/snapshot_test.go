package importer

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"drr/internal/srrimport"
)

func snap(t *testing.T, s *srcStore) (*snapshot, error) {
	t.Helper()
	return takeSnapshot(s.dir, snapshotSeams{})
}

func wantSnapErr(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want one containing %q", err, substr)
	}
	if errors.Is(err, os.ErrExist) {
		t.Fatalf("pre-flight error %v wraps os.ErrExist (exit 3 is the lock's alone)", err)
	}
}

func TestSnapshotReadsTheBasicStore(t *testing.T) {
	s, err := snap(t, basicSrc(t))
	if err != nil {
		t.Fatal(err)
	}
	if s.restarts != 0 || s.root.ManifestNum != 1 || s.root.FetchedAt != basicT {
		t.Fatalf("root %+v restarts %d", s.root, s.restarts)
	}
	if !slices.Equal(s.ids, []int{0, 2}) {
		t.Fatalf("ids %v, want [0 2]", s.ids)
	}
	if len(s.seen.Entries) != 4 || s.seen.Feeds[0].ETag != `"a-1"` {
		t.Fatalf("seen %+v", s.seen)
	}
	if s.cfg.DedupDays != 45 || s.cfg.Feeds[0].Recipe != "clip" {
		t.Fatalf("config %+v", s.cfg)
	}
	want := []keptRule{{"all", "title=/alpha/i", 0}, {"late", "content=/three/", 2}}
	if !slices.Equal(s.rules, want) {
		t.Fatalf("rules %+v, want %+v", s.rules, want)
	}
	if len(s.warnings) != 0 {
		t.Fatalf("warnings %v, want none", s.warnings)
	}
}

func TestSnapshotRefusesOtherFormats(t *testing.T) {
	t.Run("v0 root, store dedup default 45", func(t *testing.T) {
		s := basicSrc(t)
		s.put("db.gz", map[string]any{"seq": 13, "total_art": 5, "dd": 45, "feeds": map[string]any{}})
		_, err := snap(t, s)
		wantSnapErr(t, err, "store dedup --days 45")
		if !errors.Is(err, srrimport.ErrLegacyFormat) {
			t.Fatalf("err = %v, want ErrLegacyFormat", err)
		}
	})
	t.Run("v1 root, no dedup default", func(t *testing.T) {
		s := basicSrc(t)
		s.put("db.gz", map[string]any{"v": 1, "total_art": 5})
		_, err := snap(t, s)
		wantSnapErr(t, err, "migrate it to v3 first")
		wantSnapErr(t, err, "store dedup --days 30")
	})
	for _, v := range []int{2, 4} {
		t.Run("root v"+strconv.Itoa(v), func(t *testing.T) {
			s := basicSrc(t)
			s.put("db.gz", map[string]any{"v": v, "m": 1})
			_, err := snap(t, s)
			wantSnapErr(t, err, "reads format v3 only")
			if !errors.Is(err, srrimport.ErrUnsupportedFormat) {
				t.Fatalf("err = %v, want ErrUnsupportedFormat", err)
			}
		})
	}
	t.Run("manifest v4", func(t *testing.T) {
		s := basicSrc(t)
		s.manifest(srcManifest{V: 4, M: 1, Feeds: map[int]srcFeed{}})
		_, err := snap(t, s)
		if !errors.Is(err, srrimport.ErrUnsupportedFormat) {
			t.Fatalf("err = %v, want ErrUnsupportedFormat", err)
		}
	})
	t.Run("config v4", func(t *testing.T) {
		s := basicSrc(t)
		s.put("config.gz", map[string]any{"v": 4})
		_, err := snap(t, s)
		wantSnapErr(t, err, "config.gz")
	})
}

func TestSnapshotRefusesAnInconsistentManifest(t *testing.T) {
	for _, c := range []struct {
		name string
		man  srcManifest
	}{
		{"m disagrees with the root", srcManifest{M: 2, Feeds: map[int]srcFeed{}}},
		{"negative total_art", srcManifest{M: 1, TotalArt: -1, Feeds: map[int]srcFeed{}}},
		{"na above total_art", srcManifest{M: 1, TotalArt: 1, NA: 2, Feeds: map[int]srcFeed{}}},
		{"na without deltas", srcManifest{M: 1, TotalArt: 2, NA: 1, Names: map[string]any{}, Feeds: map[int]srcFeed{}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSrc(t)
			s.root(1, 1)
			m := c.man
			m.V = 3
			s.put("manifest/1.gz", m) // manifest/1.gz, whatever generation it declares
			if _, err := snap(t, s); err == nil {
				t.Fatal("an inconsistent manifest was accepted")
			}
		})
	}
}

func TestSnapshotRefusesDuplicateURLs(t *testing.T) {
	s := basicSrc(t)
	s.manifest(srcManifest{M: 1, TotalArt: 0, Feeds: map[int]srcFeed{
		0: {URL: urlA}, 7: {URL: urlC}, 12: {URL: urlA}, 40: {URL: urlA},
	}})
	_, err := snap(t, s)
	wantSnapErr(t, err, "one feed per URL (D4)")
	wantSnapErr(t, err, urlA+": feeds 0, 12, 40")
	if strings.Contains(err.Error(), urlC) {
		t.Fatalf("err %v lists a URL that is not duplicated", err)
	}
}

func TestSnapshotRefusesAFeedWithoutURL(t *testing.T) {
	s := basicSrc(t)
	s.manifest(srcManifest{M: 1, Feeds: map[int]srcFeed{0: {URL: urlA}, 3: {}}})
	wantSnapErr(t, must2(snap(t, s)), "srr feeds with no URL: 3")
}

// must2 keeps the error of a (value, error) pair.
func must2[T any](_ T, err error) error { return err }

func TestSnapshotWatchRules(t *testing.T) {
	t.Run("dropped halves warn", func(t *testing.T) {
		s := basicSrc(t)
		s.put("config.gz", map[string]any{"v": 3, "watch": map[string]string{"all": "title=/alpha/i", "nofloor": "title=/x/"}})
		s.manifest(srcManifest{M: 1, TotalArt: 5, NA: 1, WF: map[string]int{"all": 0, "nospec": 3},
			Names: map[string]any{"data": map[string]any{"b": 1, "r": [][2]int{{1, 1}}}, "deltas": map[string]any{"r": []int{2}}},
			Feeds: map[int]srcFeed{0: {URL: urlA}}})
		sn, err := snap(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if len(sn.rules) != 1 || sn.rules[0].name != "all" {
			t.Fatalf("rules %+v, want only `all`", sn.rules)
		}
		if !slices.Equal(sn.dropped, []string{"nofloor", "nospec"}) {
			t.Fatalf("dropped %v, want [nofloor nospec] (the report's watch line names them)", sn.dropped)
		}
		w := strings.Join(sn.warnings, "\n")
		for _, want := range []string{`"nofloor" has a pattern in config.gz but no floor`, `"nospec" has a floor in the manifest but no pattern`} {
			if !strings.Contains(w, want) {
				t.Fatalf("warnings %q lack %q", w, want)
			}
		}
	})
	t.Run("an uncompilable spec refuses", func(t *testing.T) {
		s := basicSrc(t)
		s.put("config.gz", map[string]any{"v": 3, "watch": map[string]string{"all": "title=/alpha/i", "late": "title=/(/"}})
		wantSnapErr(t, must2(snap(t, s)), "watch rule late:")
	})
}

func TestSnapshotRefusesANegativeStoreDedupDefault(t *testing.T) {
	s := basicSrc(t)
	s.put("config.gz", map[string]any{"v": 3, "dd": -1})
	wantSnapErr(t, must2(snap(t, s)), "dd = -1 is negative")
}

func TestSnapshotSeenSidecar(t *testing.T) {
	t.Run("corrupt refuses", func(t *testing.T) {
		s := basicSrc(t)
		s.put("seen/0.gz", "SEEN\x09junk")
		wantSnapErr(t, must2(snap(t, s)), "the seen sidecar seen/0.gz is corrupt")
	})
	t.Run("absent is an empty pool", func(t *testing.T) {
		s := basicSrc(t)
		s.manifest(srcManifest{M: 1, TotalArt: 5, NA: 1,
			Names: map[string]any{"data": map[string]any{"b": 1, "r": [][2]int{{1, 1}}}, "deltas": map[string]any{"r": []int{2}}},
			Feeds: map[int]srcFeed{0: {URL: urlA}}})
		sn, err := snap(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if len(sn.seen.Entries) != 0 || len(sn.seen.Feeds) != 0 {
			t.Fatalf("seen %+v, want empty", sn.seen)
		}
	})
	t.Run("named but missing is an IO error", func(t *testing.T) {
		s := basicSrc(t)
		if err := os.Remove(s.dir + "/seen/0.gz"); err != nil {
			t.Fatal(err)
		}
		if err := must2(snap(t, s)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v, want one wrapping ErrNotExist (exit 5)", err)
		}
	})
}

func TestSnapshotConfigWarnings(t *testing.T) {
	t.Run("absent config is defaults", func(t *testing.T) {
		s := basicSrc(t)
		if err := os.Remove(s.dir + "/config.gz"); err != nil {
			t.Fatal(err)
		}
		sn, err := snap(t, s)
		if err != nil {
			t.Fatal(err)
		}
		if sn.cfg.DedupDays != 0 || len(sn.cfg.Recipes) != 0 || len(sn.rules) != 0 {
			t.Fatalf("config %+v rules %+v, want defaults", sn.cfg, sn.rules)
		}
	})
	t.Run("out, a dangling recipe and absent feeds warn", func(t *testing.T) {
		s := basicSrc(t)
		s.put("config.gz", map[string]any{"v": 3,
			"out":   []any{map[string]any{"name": "digest"}},
			"feeds": map[int]any{0: map[string]any{"recipe": "gone"}, 5: map[string]any{"dd": 3}, 6: map[string]any{"dt": true}}})
		sn, err := snap(t, s)
		if err != nil {
			t.Fatal(err)
		}
		w := strings.Join(sn.warnings, "\n")
		for _, want := range []string{`"out" member is ignored`, `feed 0 names recipe "gone"`, "entries for 2 feeds absent from the manifest"} {
			if !strings.Contains(w, want) {
				t.Fatalf("warnings %q lack %q", w, want)
			}
		}
	})
	t.Run("corrupt config refuses", func(t *testing.T) {
		s := basicSrc(t)
		s.put("config.gz", "{not json")
		wantSnapErr(t, must2(snap(t, s)), "config.gz")
	})
}

// bumpManifest publishes manifest m — basicManifest with edit applied — and
// points db.gz at it.
func bumpManifest(s *srcStore, m int, edit func(*srcManifest)) {
	man := basicManifest()
	man.M = m
	edit(&man)
	s.manifest(man)
	s.root(m, basicT)
}

func TestSnapshotRestarts(t *testing.T) {
	t.Run("an id that changed URL restarts once", func(t *testing.T) {
		s := basicSrc(t)
		sn, err := takeSnapshot(s.dir, snapshotSeams{afterConfig: func(attempt int) {
			if attempt == 0 {
				bumpManifest(s, 2, func(m *srcManifest) {
					m.Feeds[2] = srcFeed{URL: "https://feeds.example.org/other", TotalArt: 1, AddIdx: 4}
				})
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if sn.restarts != 1 || sn.root.ManifestNum != 2 || sn.man.Feeds[2].URL != "https://feeds.example.org/other" {
			t.Fatalf("restarts %d, m %d, feed 2 %q", sn.restarts, sn.root.ManifestNum, sn.man.Feeds[2].URL)
		}
	})
	t.Run("a removed id restarts", func(t *testing.T) {
		s := basicSrc(t)
		sn, err := takeSnapshot(s.dir, snapshotSeams{afterConfig: func(attempt int) {
			if attempt == 0 {
				bumpManifest(s, 2, func(m *srcManifest) { delete(m.Feeds, 2) })
			}
		}})
		if err != nil || sn.restarts != 1 {
			t.Fatalf("restarts %v, err %v", sn, err)
		}
	})
	t.Run("a wf change restarts", func(t *testing.T) {
		s := basicSrc(t)
		sn, err := takeSnapshot(s.dir, snapshotSeams{afterConfig: func(attempt int) {
			if attempt == 0 {
				bumpManifest(s, 2, func(m *srcManifest) { m.WF["late"] = 4 })
			}
		}})
		if err != nil || sn.restarts != 1 || sn.floors["late"] != 4 {
			t.Fatalf("snapshot %+v, err %v", sn, err)
		}
	})
	t.Run("config rewritten inside the read restarts", func(t *testing.T) {
		s := basicSrc(t)
		sn, err := takeSnapshot(s.dir, snapshotSeams{afterManifest: func(attempt int) {
			if attempt == 0 {
				s.put("config.gz", map[string]any{"v": 3, "dd": 9, "watch": map[string]string{"all": "title=/alpha/i", "late": "content=/three/"}})
			}
		}})
		if err != nil || sn.restarts != 1 || sn.cfg.DedupDays != 9 {
			t.Fatalf("snapshot %+v, err %v", sn, err)
		}
	})
	t.Run("a new feed alone does not restart", func(t *testing.T) {
		s := basicSrc(t)
		sn, err := takeSnapshot(s.dir, snapshotSeams{afterConfig: func(attempt int) {
			if attempt == 0 {
				bumpManifest(s, 2, func(m *srcManifest) { m.Feeds[9] = srcFeed{URL: "https://feeds.example.com/new"} })
			}
		}})
		if err != nil || sn.restarts != 0 || sn.root.ManifestNum != 1 || len(sn.ids) != 2 {
			t.Fatalf("snapshot %+v, err %v", sn, err)
		}
	})
	t.Run("permanent churn refuses after 3 restarts", func(t *testing.T) {
		s := basicSrc(t)
		attempts := 0
		_, err := takeSnapshot(s.dir, snapshotSeams{afterManifest: func(attempt int) {
			attempts++
			s.put("config.gz", map[string]any{"v": 3, "dd": attempt + 1})
		}})
		wantSnapErr(t, err, "changed under 4 consecutive snapshots")
		if attempts != 4 {
			t.Fatalf("%d attempts, want 4", attempts)
		}
	})
}
