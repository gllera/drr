package engine

import "context"

// tierBreakdownSQL counts the articles above an id by tier: a rowid range
// scan (D189).
const tierBreakdownSQL = `SELECT tier, count(*) FROM articles WHERE id > ? GROUP BY tier`

// TierBreakdown counts the articles fetched at or after since by TierBucket:
// bucket 0 the unscored, then tiers skip..must (D189). Read ones
// count; it is the overview's picture of how the sorter's window scored.
// fetched_at is non-decreasing in id (D1) and has no index of its own, so
// since is resolved to an id (LastIDFetchedBy) and the count is a rowid
// range scan.
func (t *Tx) TierBreakdown(ctx context.Context, since int64) (Buckets, error) {
	var b Buckets
	after := int64(-1) // every article, id 0 included, when none is older
	if id, ok, err := t.LastIDFetchedBy(ctx, since-1); err != nil {
		return b, err
	} else if ok {
		after = id
	}
	rows, err := t.tx.QueryContext(ctx, tierBreakdownSQL, after)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	for rows.Next() {
		var tier *int
		var n int64
		if err := rows.Scan(&tier, &n); err != nil {
			return b, err
		}
		b[TierBucket(tier)] += n
	}
	return b, rows.Err()
}
