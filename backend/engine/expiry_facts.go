package engine

import (
	"context"
	"database/sql"
	"errors"
)

// ExpiryFacts is D6's remedy for a slow expiry phase. `make perf` measured
// one 5,000-row phase over production-size members at 1.5–1.8 s on gateway,
// against D61's 1 s ceiling, most of it spent reading and inflating members
// under the write lock. ExpiryFacts carries, per expiry candidate, what
// dropArticle would otherwise read from the member inside the write
// transaction — its ISIZE and its asset keys — collected BEFORE the
// transaction begins. A member is immutable and an id is never reused, so a
// fact stays true for as long as its row exists. dropArticle reads the member
// of any row it deletes without a fact: a candidate the collection did not
// see, or a member that would not decode then (D41). Opaque: only
// Store.CollectExpiryFacts makes one, so no caller can hand the engine a
// wrong ISIZE or key list.
type ExpiryFacts struct{ m map[int64]memberFacts }

// memberFacts is one member's ISIZE and asset keys.
type memberFacts struct {
	isize int64
	keys  []string
}

// Len is how many members the facts cover.
func (f ExpiryFacts) Len() int { return len(f.m) }

// The collection's candidate statements: Expire's delete subqueries as
// SELECTs (articles_feed; TestPlanExpiryFacts pins them).
const (
	collectBelowSQL = `SELECT id, pack, off, len FROM articles WHERE feed_id = ? AND id < ? AND saved IS NULL ORDER BY id LIMIT ?`
	collectAllSQL   = `SELECT id, pack, off, len FROM articles WHERE feed_id = ? AND saved IS NULL ORDER BY id LIMIT ?`
)

// CollectExpiryFacts finds, in one read transaction, the rows Expire(now,
// budget) would delete at this moment — the same feeds in id order, the same
// probe, the same limits — then, with that transaction ended, reads and
// decodes their members. A member that does not decode gets no fact.
func (s *Store) CollectExpiryFacts(ctx context.Context, now int64, budget int) (ExpiryFacts, error) {
	type candidate struct{ id, pack, off, n int64 }
	var cands []candidate
	err := s.Read(ctx, func(t *Tx) error {
		feeds, err := t.expiringFeeds(ctx)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			remaining := budget - len(cands)
			if remaining <= 0 {
				break
			}
			var first int64
			q, args := collectAllSQL, []any{f.id, remaining}
			switch err := t.tx.QueryRowContext(ctx, expireProbeSQL, f.id, now-f.exp*86400).Scan(&first); {
			case err == nil:
				q, args = collectBelowSQL, []any{f.id, first, remaining}
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
			rows, err := t.tx.QueryContext(ctx, q, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var c candidate
				if err := rows.Scan(&c.id, &c.pack, &c.off, &c.n); err != nil {
					rows.Close()
					return err
				}
				cands = append(cands, c)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ExpiryFacts{}, err
	}
	out := ExpiryFacts{m: make(map[int64]memberFacts, len(cands))}
	for _, c := range cands {
		if err := ctx.Err(); err != nil {
			return ExpiryFacts{}, err
		}
		if f, err := s.memberFacts(c.pack, c.off, c.n); err == nil {
			out.m[c.id] = f
		}
	}
	return out, nil
}

// UseExpiryFacts makes this transaction's deletes take a covered member's
// ISIZE and asset keys from f instead of reading the member.
func (t *Tx) UseExpiryFacts(f ExpiryFacts) { t.facts = f.m }

// memberFacts reads and decodes one member: its ISIZE and asset keys.
func (s *Store) memberFacts(pack, off, n int64) (memberFacts, error) {
	m, err := s.ReadMember(pack, off, n)
	if err != nil {
		return memberFacts{}, err
	}
	ad, isize, err := decodeMember(m)
	if err != nil {
		return memberFacts{}, err
	}
	return memberFacts{isize: isize, keys: AssetKeys(ad.Content)}, nil
}
