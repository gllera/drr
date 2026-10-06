package engine

import "testing"

func TestEffectiveDedupDays(t *testing.T) {
	for _, tc := range []struct{ feed, store, want int }{
		{DedupDisabled, 90, DedupDisabled}, // the feed's off switch wins
		{7, 90, 7},                         // the feed's own horizon
		{0, 90, 90},                        // inherit the store default
		{0, 0, DefaultDedupDays},           // nothing set
		{-5, 0, DefaultDedupDays},          // other non-positive values are "unset"
	} {
		if got := EffectiveDedupDays(tc.feed, tc.store); got != tc.want {
			t.Errorf("EffectiveDedupDays(%d, %d) = %d, want %d", tc.feed, tc.store, got, tc.want)
		}
	}
}
