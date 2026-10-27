package doctor

import (
	"fmt"
	"slices"
	"testing"
)

// D176: check 5, the median coverage of the sampled articles.
func TestLowCoverage(t *testing.T) {
	mk := func(shares ...float64) []CoverageSample {
		var s []CoverageSample
		for i, v := range shares {
			s = append(s, CoverageSample{Article: int64(i + 10), Share: v, Missing: fmt.Sprintf("missing block %d", i)})
		}
		return s
	}
	got := LowCoverage(mk(0.3, 0.5, 0.9))
	if len(got) != 1 {
		t.Fatalf("findings = %+v, want one", got)
	}
	f := got[0]
	if f.Check != "coverage" || !slices.Equal(f.Samples, []int64{10}) || f.Block != "missing block 0" || f.Count != 3 || f.Of != 3 {
		t.Errorf("finding = %+v, want the worst article (10) and its missing block", f)
	}
	// An even count: the mean of the two middle values (0.2, 0.9) is 0.55.
	if got := LowCoverage(mk(0.1, 0.2, 0.9, 1.0)); len(got) != 1 {
		t.Errorf("even count 0.1 0.2 0.9 1.0: %+v, want one finding", got)
	}
	if LowCoverage(mk(0.7, 0.8, 0.9, 1.0)) != nil {
		t.Error("even count with a mean of 0.85 must not be low")
	}
	if LowCoverage(mk(0.85, 0.9, 0.95)) != nil {
		t.Error("a median of 0.9 must not be low")
	}
	if LowCoverage(mk(0.1, 0.2)) != nil {
		t.Error("MinSample-1 samples must give no finding")
	}
	if LowCoverage(nil) != nil {
		t.Error("no samples must give no finding")
	}
	if LowCoverage(mk(0.8, 0.8, 0.8)) != nil {
		t.Error("a median of exactly CoverageMin is not below it")
	}
}
