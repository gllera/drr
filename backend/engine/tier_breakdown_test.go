package engine

import "testing"

// D189: the breakdown counts the articles fetched since a time by
// TierBucket, read ones included.
func TestTierBreakdown(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://tb.example/f")
	arts := []tiered{{"a", nil}, {"b", tierOf(TierSkip)}, {"c", tierOf(TierMaybe)}, {"d", tierOf(TierRead)}, {"e", tierOf(TierMust)}, {"f", nil}}
	appendTiered(t, s, 100, feed, tiered{"old", tierOf(TierMust)})
	appendTiered(t, s, 1000, feed, arts...)
	var got Buckets
	mustRead(t, s, func(tx *Tx) (err error) { got, err = tx.TierBreakdown(ctx, 1000); return err })
	if want := (Buckets{2, 1, 1, 1, 1}); got != want {
		t.Fatalf("breakdown = %v, want %v", got, want)
	}
	mustRead(t, s, func(tx *Tx) (err error) { got, err = tx.TierBreakdown(ctx, 0); return err })
	if want := (Buckets{2, 1, 1, 1, 2}); got != want {
		t.Fatalf("since 0 = %v, want %v", got, want)
	}
}
