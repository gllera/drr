package importer

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"drr/engine"
)

// buildAndVerify builds from into a fresh store and verifies it.
func buildAndVerify(t *testing.T, from string, o buildOptions, vo verifyOptions) (*verification, error) {
	t.Helper()
	st, s, b, err := buildInto(t, from, o, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return verify(context.Background(), st, from, s, b, vo)
}

func wantVerifyErr(t *testing.T, err error, substr string) {
	t.Helper()
	if !errors.Is(err, ErrVerify) || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want ErrVerify containing %q", err, substr)
	}
}

func TestVerifyPassesTheBasicStore(t *testing.T) {
	v, err := buildAndVerify(t, basicSrc(t).dir, testBuildOptions(), verifyOptions{sample: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if v.sampled != 3 || v.of != 3 || v.rules != 2 || v.hits != 3 || v.checkWarnings != 0 {
		t.Fatalf("verification %+v", v)
	}
}

func TestVerifyComparesEveryArticleAtSampleZero(t *testing.T) {
	o := testBuildOptions()
	o.sample = 0
	v, err := buildAndVerify(t, basicSrc(t).dir, o, verifyOptions{sample: 0})
	if err != nil {
		t.Fatal(err)
	}
	if v.sampled != 3 || v.of != 3 {
		t.Fatalf("compared %d of %d, want 3 of 3", v.sampled, v.of)
	}
}

func TestVerifyFailures(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func(s *srcStore)
	}{
		{"line count", "the walk yielded 5 lines, the manifest's total_art is 6", func(s *srcStore) {
			m := basicManifest()
			m.TotalArt = 6
			s.manifest(m)
		}},
		{"na (a walk longer than total_art)", "the delta segments hold 2 lines, the manifest's na is 1", func(s *srcStore) {
			s.data("data/2.gz", srcLine{F: 2, A: basicT - 10, C: "x"}, srcLine{F: 2, A: basicT - 9, C: "y"})
		}},
		{"empty delta segment", "delta segment data/3.gz is empty", func(s *srcStore) {
			m := basicManifest()
			m.Names["deltas"] = map[string]any{"s": "data", "r": []int{2, 3}}
			s.manifest(m)
			s.data("data/3.gz")
		}},
		{"per-feed count (a wrong xp)", "feed 0 has 2 rows, srr's total_art − xp is 1", func(s *srcStore) {
			m := basicManifest()
			f := m.Feeds[0]
			f.Expired = 1
			m.Feeds[0] = f
			s.manifest(m)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := basicSrc(t)
			c.edit(s)
			_, err := buildAndVerify(t, s.dir, testBuildOptions(), verifyOptions{sample: 1000})
			wantVerifyErr(t, err, c.want)
		})
	}
}

// TestVerifyFailsOnLostSeenRows drives V5 from the store side: a sidecar that
// repeats a (feed, hash) cannot, because ParseSeen keeps one entry per pair
// (srr's last-wins map), so both sides would count the deduplicated rows.
func TestVerifyFailsOnLostSeenRows(t *testing.T) {
	src := basicSrc(t)
	st, s, b, err := buildInto(t, src.dir, testBuildOptions(), engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Unix-day 40000 is past every row's horizon: the store loses the pool's
	// unflagged rows; bg's two window rows survive eviction (D92).
	if err := st.Write(ctx, func(tx *engine.Tx) error { return tx.EvictSeen(ctx, 40000) }); err != nil {
		t.Fatal(err)
	}
	_, err = verify(ctx, st, src.dir, s, b, verifyOptions{sample: 1000})
	wantVerifyErr(t, err, "V5: 2 seen rows imported, the sidecar has 5")
}

func TestVerifyComparesMembersWithTheRawSrrLines(t *testing.T) {
	_, err := buildAndVerify(t, basicSrc(t).dir, testBuildOptions(), verifyOptions{sample: 1000,
		beforeVerify: func(sample []sampled) {
			sample[0].raw = bytes.Replace(sample[0].raw, []byte(`"c":"`), []byte(`"c":"altered `), 1)
		}})
	wantVerifyErr(t, err, "V4: article")
}

func TestVerifyPassesATrailingGap(t *testing.T) {
	v, err := buildAndVerify(t, trailingGapSrc(t).dir, testBuildOptions(), verifyOptions{sample: 1000})
	if err != nil {
		t.Fatalf("a trailing gap failed verification (V3 needs the sequence at total_art − 1): %v", err)
	}
	if v.sampled != 3 || v.rules != 3 {
		t.Fatalf("verification %+v", v)
	}
}

func TestReportWarnsWhenTheStampIsRaised(t *testing.T) {
	_, s, b := mustBuild(t, decreasesSrc(t).dir, testBuildOptions())
	w := strings.Join(report(Options{}, s, b, &verification{}, nil).Warnings, "\n")
	if !strings.Contains(w, "fetched_at is 90, above srr's root t 0") {
		t.Fatalf("warnings %q lack the raised stamp (IMP-k)", w)
	}
	_, s, b = mustBuild(t, basicSrc(t).dir, testBuildOptions())
	if w := strings.Join(report(Options{}, s, b, &verification{}, nil).Warnings, "\n"); strings.Contains(w, "fetched_at is") {
		t.Fatalf("the basic store's stamp is its root t, yet the report warns: %q", w)
	}
}

func TestReportNamesTheDroppedRules(t *testing.T) {
	var out strings.Builder
	if _, err := (&Report{DroppedRules: []string{"nofloor", "nospec"}}).WriteTo(&out); err != nil {
		t.Fatal(err)
	}
	if want := "  watch      0 rules (0 hits); dropped: nofloor, nospec\n"; !strings.Contains(out.String(), want) {
		t.Fatalf("report lacks %q:\n%s", want, out.String())
	}
}
