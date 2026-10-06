package engine

// Dedup pool constants (srr seen.go, unchanged semantics).
const (
	// DefaultDedupDays is the horizon when neither the feed nor the store sets
	// one.
	DefaultDedupDays = 30
	// SeenFeedCap bounds one feed's retained seen rows: a feed over the cap
	// keeps its newest SeenFeedCap by day (ties by hash ascending).
	SeenFeedCap = 4096
	// DedupDisabled is the per-feed dd that turns the pool off for that feed;
	// EffectiveDedupDays returns it, and eviction drops the feed's rows.
	DedupDisabled = -1
)

// EffectiveDedupDays resolves a feed's dedup horizon in days: DedupDisabled
// when the feed opts out (feedDD == -1), the feed's own value when positive,
// else the store default when positive, else DefaultDedupDays. (srr's
// (*Feed).dedupDays, moved.)
func EffectiveDedupDays(feedDD, storeDD int) int {
	switch {
	case feedDD == DedupDisabled:
		return DedupDisabled
	case feedDD > 0:
		return feedDD
	case storeDD > 0:
		return storeDD
	default:
		return DefaultDedupDays
	}
}
