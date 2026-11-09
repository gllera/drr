package engine

import (
	"context"
	"fmt"
	"strings"
)

// Relevance tiers (D189): every article carries a tier scored by
// the categories sorter against the operator's profile. 0 (skip) is a value;
// a nil *int, SQL NULL, is unscored. Never test a tier for truthiness.
const (
	// NoTier is the "no tier" argument of a patch (clears) or a parse.
	NoTier = -1

	TierSkip  = 0
	TierMaybe = 1
	TierRead  = 2
	TierMust  = 3

	// TierBuckets is the per-row unread buckets: unscored, then each tier.
	TierBuckets = 5
)

var tierNames = [...]string{"skip", "maybe", "read", "must"}

// TierBucket is t's bucket index: 0 for unscored, tier+1 otherwise. A value
// outside 0..3, which no write stores (corruption only), counts as unscored,
// as store check's recount has it, so a counter move never indexes past the
// buckets.
func TierBucket(t *int) int {
	if t == nil || *t < TierSkip || *t > TierMust {
		return 0
	}
	return *t + 1
}

// validTier reports whether t is a tier a write may store: nil or 0..3.
func validTier(t *int) bool { return t == nil || (*t >= TierSkip && *t <= TierMust) }

// utMoves is the five relative bucket moves an unread move carries on a
// counted row (feeds, watch_rules, categories), one placeholder per bucket in
// order: the args are Buckets.args (D189).
const utMoves = `ut0 = ut0 + ?, ut1 = ut1 + ?, ut2 = ut2 + ?, ut3 = ut3 + ?, ut4 = ut4 + ?`

// TierName is the name of tier t, "" when t is not a tier.
func TierName(t int) string {
	if t < 0 || t >= len(tierNames) {
		return ""
	}
	return tierNames[t]
}

// ParseTierName is the tier named s; "none" is NoTier.
func ParseTierName(s string) (int, bool) {
	if s == "none" {
		return NoTier, true
	}
	for i, n := range tierNames {
		if n == s {
			return i, true
		}
	}
	return 0, false
}

// Buckets is a row's unread counts by TierBucket.
type Buckets [TierBuckets]int64

// AtOrAbove is the unread count of tier min and above: min 0 is every
// bucket, unscored included; min >= 1 is buckets min+1..4.
func (b Buckets) AtOrAbove(min int) int64 {
	from := 0
	if min >= 1 {
		from = min + 1
	}
	var n int64
	for i := from; i < TierBuckets; i++ {
		n += b[i]
	}
	return n
}

// sum is every bucket's count: a row's unread, or an unread move.
func (b Buckets) sum() int64 { return b.AtOrAbove(TierSkip) }

// args is b as utMoves' arguments, in bucket order.
func (b Buckets) args() []any { return []any{b[0], b[1], b[2], b[3], b[4]} }

// EffectiveTier is the branch id's own tier, else the nearest ancestor's,
// else nil. The result is a fresh copy.
func EffectiveTier(cats []Category, id int64) *int {
	by := make(map[int64]Category, len(cats))
	for _, c := range cats {
		by[c.ID] = c
	}
	for id != TopLevel {
		c, ok := by[id]
		if !ok {
			return nil
		}
		if c.Tier != nil {
			v := *c.Tier
			return &v
		}
		id = c.Parent
	}
	return nil
}

// Profile is the stored relevance profile, "" when none.
func (t *Tx) Profile(ctx context.Context) (string, error) {
	v, ok, err := t.settingRow(ctx, "rprofile")
	if err != nil || !ok {
		return "", err
	}
	b, ok := settingText(v)
	if !ok {
		return "", fmt.Errorf("settings rprofile: unexpected value %v (%T)", v, v)
	}
	return string(b), nil
}

// SetProfile stores s trimmed; "" deletes the row. changed is whether the
// stored value differs from before. The tree moves (ctv, gen) only when the
// new value is non-empty and differs: the window is scored again, whereas
// clearing leaves the scored tiers as they are. Clearing still moves gen:
// the state's rprof flips, and gen is in its ETag (D189).
func (t *Tx) SetProfile(ctx context.Context, s string) (changed bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	s = strings.TrimSpace(s)
	old, err := t.Profile(ctx)
	if err != nil {
		return false, err
	}
	if s == old {
		return false, nil
	}
	if s == "" {
		if _, err := t.tx.ExecContext(ctx, `DELETE FROM settings WHERE key = 'rprofile'`); err != nil {
			return false, err
		}
		_, err = t.bump(ctx, "gen")
		return true, err
	}
	if err := t.setSetting(ctx, "rprofile", s); err != nil {
		return false, err
	}
	return true, t.bumpTree(ctx)
}
