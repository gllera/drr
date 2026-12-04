package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// Card is one list row (spec §4.1's {id, f, w, t, read}) and its tier
// (D189).
type Card struct {
	ID    int64
	Feed  int
	W     int64 // published, else fetched_at (ArticleData.DisplayTime)
	Title string
	Read  bool
	Tier  *int // nil unscored; 0 (skip) is a value
}

// CursorKind is an ordered-lane request's cursor (spec §4.2).
type CursorKind uint8

// The cursors.
const (
	CursorAt CursorKind = iota
	CursorBefore
	CursorAfter
)

// AnchorKind is a CursorAt's anchor.
type AnchorKind uint8

// The anchors.
const (
	AtID AnchorKind = iota
	AtNewest
	AtOldest
	AtFirstUnread
)

// Cursor is one of at=…, before=<id>, after=<id>.
type Cursor struct {
	Kind   CursorKind
	Anchor AnchorKind // CursorAt only
	ID     int64      // AtID, CursorBefore, CursorAfter: 0 ≤ ID ≤ MaxCursorID
}

// PageQuery is one ordered-lane request.
type PageQuery struct {
	Lane   Lane // must be Ordered()
	Unread bool // unread=1: read = 0 at request time
	Cursor Cursor
	Limit  int // 1..MaxPageLimit
	// MinTier is the tier threshold (D189): 0 is no filter, 1..3
	// shows only the articles with tier >= MinTier (never an unscored one),
	// and every count and flag of the page is the filtered lane's.
	MinTier int
}

// Page is one ordered-lane response.
type Page struct {
	Gen, RGen int64  // read in the same transaction as the cards
	Cards     []Card // newest first; never nil
	// At is CursorAt's anchor card: nil when no row has the anchor id, when
	// the lane is empty for a named anchor, or when the lane token names no
	// feed, tag, rule or live branch (D56).
	At          *Card
	MoreOlder   bool
	MoreNewer   bool
	NewerUnread int // CursorAt and CursorAfter only; ≤ NewerUnreadCap; 0 on an empty page
}

// cardCols is every list statement's column list (published is NULL for 0),
// the tier last (D189).
const cardCols = `a.id, a.feed_id, coalesce(a.published, a.fetched_at), coalesce(a.title, ''), a.read, a.tier`

// laneSQL is one ordered lane kind's statements (design §3.2). Each pins its
// plan: INDEXED BY names the index, NOT INDEXED leaves the rowid, CROSS JOIN
// fixes the loop order, and the unread variants spell the literal read = 0 a
// partial index can be proved from. The T variants are their twins under a
// tier threshold (D189): the same loop over the tiered twin of the
// untiered statement's index (D203), with the threshold's test after
// the lane's filter, so its argument follows the lane's and precedes the
// cursor's. plan_lanes_test.go asserts every one.
type laneSQL struct {
	below, above, belowU, aboveU, newerUnread      string
	belowT, aboveT, belowUT, aboveUT, newerUnreadT string
	exists                                         string // "" for all: it always exists
}

// tierFilter is a threshold's test on the article row a (D189), the
// search's; a lane's is tierTest of its shape's tier column. It holds no
// read = 0, so it leaves a statement's partial index provable, and SQL's
// NULL >= ? is never true, so an unscored article never shows.
const tierFilter = ` AND a.tier >= ?`

// tierTest is a threshold's test on col, an article's tier or a hit's
// mirror of it.
func tierTest(col string) string { return ` AND ` + col + ` >= ?` }

// laneShape is the table design §3.2 generates the statements from.
type laneShape struct {
	from, fromU, filter, unread, idcol, exists string
	// countFrom replaces fromU in the newerUnread count alone ("" keeps
	// fromU). The watch and category lanes count from their partial unread
	// index without the join to articles, which reads one article page per
	// hit; the counts differ only for a hit whose article is gone, corruption
	// `store check` reports.
	countFrom string
	// fromT and fromUT are from and fromU over their indexes' tiered twins
	// (D203: the same keys then tier, partial on tier IS NOT NULL),
	// which hold the lane's scored members alone, so a threshold never reads
	// an unscored one; tier is the column the threshold tests in the twin,
	// the hit's own mirror of its article's tier in the watch and category
	// lanes. countFromT is countFrom's twin ("" keeps fromUT): those two
	// lanes count from the hits' twin alone.
	fromT, fromUT, tier, countFromT string
}

var laneShapes = map[LaneKind]laneShape{
	LaneAll: {
		from: `articles a NOT INDEXED`, fromU: `articles a INDEXED BY articles_unread_id`,
		filter: `1`, unread: `a.read = 0`, idcol: `a.id`,
		fromT: `articles a INDEXED BY articles_tier`, fromUT: `articles a INDEXED BY articles_unread_id_tier`, tier: `a.tier`,
	},
	LaneFeed: {
		from: `articles a INDEXED BY articles_feed`, fromU: `articles a INDEXED BY articles_unread`,
		filter: `a.feed_id = ?`, unread: `a.read = 0`, idcol: `a.id`,
		exists: `SELECT 1 FROM feeds WHERE id = ?`,
		fromT:  `articles a INDEXED BY articles_feed_tier`, fromUT: `articles a INDEXED BY articles_unread_tier`, tier: `a.tier`,
	},
	LaneTag: {
		from: `articles a INDEXED BY articles_feed`, fromU: `articles a INDEXED BY articles_unread`,
		filter: `a.feed_id IN (SELECT id FROM feeds WHERE tag = ?)`, unread: `a.read = 0`, idcol: `a.id`,
		exists: `SELECT 1 FROM feeds WHERE tag = ? LIMIT 1`,
		fromT:  `articles a INDEXED BY articles_feed_tier`, fromUT: `articles a INDEXED BY articles_unread_tier`, tier: `a.tier`,
	},
	LaneWatch: {
		from:   `watch_hits h INDEXED BY watch_rule CROSS JOIN articles a ON a.id = h.article_id`,
		fromU:  `watch_hits h INDEXED BY watch_unread CROSS JOIN articles a ON a.id = h.article_id`,
		filter: `h.rule = ?`, unread: `h.read = 0`, idcol: `h.article_id`,
		countFrom:  `watch_hits h INDEXED BY watch_unread`,
		exists:     `SELECT 1 FROM watch_rules WHERE name = ?`,
		fromT:      `watch_hits h INDEXED BY watch_rule_tier CROSS JOIN articles a ON a.id = h.article_id`,
		fromUT:     `watch_hits h INDEXED BY watch_unread_tier CROSS JOIN articles a ON a.id = h.article_id`,
		tier:       `h.tier`,
		countFromT: `watch_hits h INDEXED BY watch_unread_tier`,
	},
	// A branch's lane is the watch lane over category_hits (D136):
	// its hits hold the articles sorted into it and into its descendants,
	// rolled up at sort time. It exists for a live branch and for c:none, the
	// sentinel row, whose gone is always 0.
	LaneCategory: {
		from:   `category_hits h INDEXED BY category_lane CROSS JOIN articles a ON a.id = h.article_id`,
		fromU:  `category_hits h INDEXED BY category_unread CROSS JOIN articles a ON a.id = h.article_id`,
		filter: `h.category = ?`, unread: `h.read = 0`, idcol: `h.article_id`,
		countFrom:  `category_hits h INDEXED BY category_unread`,
		exists:     `SELECT 1 FROM categories WHERE id = ? AND gone = 0`,
		fromT:      `category_hits h INDEXED BY category_lane_tier CROSS JOIN articles a ON a.id = h.article_id`,
		fromUT:     `category_hits h INDEXED BY category_unread_tier CROSS JOIN articles a ON a.id = h.article_id`,
		tier:       `h.tier`,
		countFromT: `category_hits h INDEXED BY category_unread_tier`,
	},
}

// laneStmts is generated once from laneShapes.
var laneStmts = buildLaneStmts()

func buildLaneStmts() map[LaneKind]laneSQL {
	out := map[LaneKind]laneSQL{}
	for k, sh := range laneShapes {
		sel := func(from, extra, op, dir string) string {
			return `SELECT ` + cardCols + ` FROM ` + from + ` WHERE ` + sh.filter + extra + ` AND ` + sh.idcol + ` ` + op +
				` ? ORDER BY ` + sh.idcol + ` ` + dir + ` LIMIT ?`
		}
		count := func(from, extra string) string {
			return `SELECT count(*) FROM (SELECT 1 FROM ` + from + ` WHERE ` + sh.filter + extra + ` AND ` + sh.idcol +
				` > ? LIMIT ` + fmt.Sprint(NewerUnreadCap) + `)`
		}
		u, tf := ` AND `+sh.unread, tierTest(sh.tier)
		countFrom, countFromT := cmp.Or(sh.countFrom, sh.fromU), cmp.Or(sh.countFromT, sh.fromUT)
		out[k] = laneSQL{
			below:        sel(sh.from, "", "<", "DESC"),
			above:        sel(sh.from, "", ">", "ASC"),
			belowU:       sel(sh.fromU, u, "<", "DESC"),
			aboveU:       sel(sh.fromU, u, ">", "ASC"),
			newerUnread:  count(countFrom, u),
			belowT:       sel(sh.fromT, tf, "<", "DESC"),
			aboveT:       sel(sh.fromT, tf, ">", "ASC"),
			belowUT:      sel(sh.fromUT, tf+u, "<", "DESC"),
			aboveUT:      sel(sh.fromUT, tf+u, ">", "ASC"),
			newerUnreadT: count(countFromT, tf+u),
			exists:       sh.exists,
		}
	}
	return out
}

// cardSQL reads one article's card by rowid: the anchor card of a non-member.
const cardSQL = `SELECT ` + cardCols + ` FROM articles a NOT INDEXED WHERE a.id = ?`

// laneArgs is the lane's filter argument, if its statements take one.
func laneArgs(l Lane) []any {
	switch l.Kind {
	case LaneFeed:
		return []any{l.Feed}
	case LaneTag, LaneWatch:
		return []any{l.Name}
	case LaneCategory:
		return []any{l.Category}
	}
	return nil
}

// validate rejects a query main should never send: a set lane, a limit or
// an id out of range.
func (q PageQuery) validate() error {
	if !q.Lane.Ordered() {
		return fmt.Errorf("ListPage: %s is not an ordered lane", q.Lane)
	}
	if q.Limit < 1 || q.Limit > MaxPageLimit {
		return fmt.Errorf("ListPage: limit %d outside 1..%d", q.Limit, MaxPageLimit)
	}
	if q.MinTier < 0 || q.MinTier > TierMust {
		return fmt.Errorf("ListPage: tier %d outside 0..%d", q.MinTier, TierMust)
	}
	switch q.Cursor.Kind {
	case CursorAt:
		if q.Cursor.Anchor > AtFirstUnread {
			return fmt.Errorf("ListPage: unknown anchor %d", q.Cursor.Anchor)
		}
		if q.Cursor.Anchor != AtID {
			return nil
		}
	case CursorBefore, CursorAfter:
	default:
		return fmt.Errorf("ListPage: unknown cursor %d", q.Cursor.Kind)
	}
	if q.Cursor.ID < 0 || q.Cursor.ID > MaxCursorID {
		return fmt.Errorf("ListPage: id %d outside 0..%d", q.Cursor.ID, MaxCursorID)
	}
	return nil
}

// pager runs one request's statements: an ordered lane's, or a search's
// (D88), whose args lead with its match before the lane's own.
type pager struct {
	t    *Tx
	ls   laneSQL
	args []any // every statement's leading arguments; the pager appends x, n (after the threshold, if any)
	q    PageQuery
}

// pick is the one place a request chooses its statements: of a statement's
// plain, unread (U), tiered (T) and unread tiered (UT) variants, the one its
// unread filter and threshold name, with its arguments: the leading ones, the
// threshold for a T variant (D189), then rest. MinTier 0 runs the
// untiered statements as they were.
func (p *pager) pick(plain, u, t, ut string, rest ...any) (string, []any) {
	args := slices.Clone(p.args)
	if p.q.MinTier > 0 {
		plain, u = t, ut
		args = append(args, p.q.MinTier)
	}
	if p.q.Unread {
		plain = u
	}
	return plain, append(args, rest...)
}

// cards runs a card-column statement; the result is never nil.
func (t *Tx) cards(ctx context.Context, query string, args ...any) ([]Card, error) {
	out, err := queryAll(ctx, t.tx, func(r *sql.Rows, c *Card) error {
		return r.Scan(&c.ID, &c.Feed, &c.W, &c.Title, &c.Read, &c.Tier)
	}, query, args...)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Card{}
	}
	return out, nil
}

// below returns up to n members with id < x, newest first; above up to n with
// id > x, oldest first; both under the request's unread filter and
// threshold.
func (p *pager) below(ctx context.Context, x int64, n int) ([]Card, error) {
	q, args := p.pick(p.ls.below, p.ls.belowU, p.ls.belowT, p.ls.belowUT, x, n)
	return p.t.cards(ctx, q, args...)
}

func (p *pager) above(ctx context.Context, x int64, n int) ([]Card, error) {
	q, args := p.pick(p.ls.above, p.ls.aboveU, p.ls.aboveT, p.ls.aboveUT, x, n)
	return p.t.cards(ctx, q, args...)
}

// newerUnread counts the lane's unread members above x, whatever the
// request's unread filter (spec §4.2), under its threshold (D189),
// capped at NewerUnreadCap.
func (p *pager) newerUnread(ctx context.Context, x int64) (int, error) {
	q, args := p.pick(p.ls.newerUnread, p.ls.newerUnread, p.ls.newerUnreadT, p.ls.newerUnreadT, x)
	var n int
	err := p.t.tx.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// card is any row's card by id, nil when no row has it.
func (p *pager) card(ctx context.Context, id int64) (*Card, error) {
	var c Card
	err := p.t.tx.QueryRowContext(ctx, cardSQL, id).Scan(&c.ID, &c.Feed, &c.W, &c.Title, &c.Read, &c.Tier)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// laneExists reports whether the lane token names a feed, tag, rule or live
// branch. It takes the lane's own argument, not p.args, which for a search
// lead with the match.
func (p *pager) laneExists(ctx context.Context) (bool, error) {
	if p.ls.exists == "" {
		return true, nil
	}
	var one int
	err := p.t.tx.QueryRowContext(ctx, p.ls.exists, laneArgs(p.q.Lane)...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func reversed(c []Card) []Card {
	out := slices.Clone(c)
	slices.Reverse(out)
	return out
}

// ListPage answers one ordered-lane page (spec §4.2; algorithm design §3.3).
// Every statement runs in t's one read transaction. An invalid query is a
// programming error (main validates first) and returns an error.
func (t *Tx) ListPage(ctx context.Context, q PageQuery) (Page, error) {
	if err := q.validate(); err != nil {
		return Page{Cards: []Card{}}, err
	}
	p := &pager{t: t, ls: laneStmts[q.Lane.Kind], args: laneArgs(q.Lane), q: q}
	return p.run(ctx)
}

// run answers p's validated query: gen and rgen, then the cursor's page
// (design §3.3). ListPage and SearchPage share it (D88); a search never
// reaches the first_unread arm, which SearchPage refuses.
func (p *pager) run(ctx context.Context) (Page, error) {
	page := Page{Cards: []Card{}}
	st, err := p.t.Settings(ctx)
	if err != nil {
		return page, err
	}
	page.Gen, page.RGen = st.Gen, st.RGen
	q, limit := p.q, p.q.Limit
	switch {
	case q.Cursor.Kind == CursorBefore:
		err = p.before(ctx, &page, q.Cursor.ID, limit)
	case q.Cursor.Kind == CursorAfter:
		err = p.after(ctx, &page, q.Cursor.ID, limit, true)
	case q.Cursor.Anchor == AtNewest:
		err = p.newest(ctx, &page, limit)
	case q.Cursor.Anchor == AtOldest:
		// Step 5 from below every id: nothing lies below the oldest member,
		// so MoreOlder is false without a query.
		if err = p.after(ctx, &page, -1, limit, false); err == nil && len(page.Cards) > 0 {
			c := page.Cards[len(page.Cards)-1]
			page.At = &c
		}
	case q.Cursor.Anchor == AtFirstUnread:
		// The first unread member the request shows: u keeps the threshold,
		// so under one it is the first unread at or above it (D189).
		u := *p
		u.q.Unread = true
		var first []Card
		if first, err = u.above(ctx, -1, 1); err != nil {
			break
		}
		if len(first) == 0 {
			// Under the unread filter u is the request itself: no unread
			// member is no member, so the page is empty with no second scan
			// (D189). Showing read, it is the newest page.
			if !q.Unread {
				err = p.newest(ctx, &page, limit)
			}
			break
		}
		err = p.at(ctx, &page, first[0].ID, limit)
	default:
		err = p.at(ctx, &page, q.Cursor.ID, limit)
	}
	if err != nil {
		return Page{Cards: []Card{}}, err
	}
	return page, nil
}

// before is design §3.3 step 4: the limit members strictly below x.
func (p *pager) before(ctx context.Context, page *Page, x int64, limit int) error {
	b, err := p.below(ctx, x, limit+1)
	if err != nil {
		return err
	}
	page.Cards = b[:min(limit, len(b))]
	page.MoreOlder = len(b) > limit
	if len(page.Cards) > 0 {
		a, err := p.above(ctx, page.Cards[0].ID, 1)
		if err != nil {
			return err
		}
		page.MoreNewer = len(a) > 0
	}
	return nil
}

// after is step 5 plus step 6: the limit members strictly above x, then
// newer_unread above the newest of them. probeOlder runs MoreOlder's query.
func (p *pager) after(ctx context.Context, page *Page, x int64, limit int, probeOlder bool) error {
	a, err := p.above(ctx, x, limit+1)
	if err != nil {
		return err
	}
	page.Cards = reversed(a[:min(limit, len(a))])
	page.MoreNewer = len(a) > limit
	if len(page.Cards) == 0 {
		return nil
	}
	if probeOlder {
		b, err := p.below(ctx, page.Cards[len(page.Cards)-1].ID, 1)
		if err != nil {
			return err
		}
		page.MoreOlder = len(b) > 0
	}
	page.NewerUnread, err = p.newerUnread(ctx, page.Cards[0].ID)
	return err
}

// newest is at=newest: step 4 from above every id. Nothing lies above the
// lane's newest member, so MoreNewer and NewerUnread are 0 without a query.
func (p *pager) newest(ctx context.Context, page *Page, limit int) error {
	b, err := p.below(ctx, MaxCursorID+1, limit+1)
	if err != nil {
		return err
	}
	page.Cards = b[:min(limit, len(b))]
	page.MoreOlder = len(b) > limit
	if len(page.Cards) > 0 {
		c := page.Cards[0]
		page.At = &c
	}
	return nil
}

// at is step 3 for anchor a: up to ceil(limit/2) members at or below a, the rest
// above, each side filling the other's shortfall; At is a's own card, member
// or not, unless the lane token names nothing (D56).
func (p *pager) at(ctx context.Context, page *Page, a int64, limit int) error {
	B, err := p.below(ctx, a+1, limit+1)
	if err != nil {
		return err
	}
	A, err := p.above(ctx, a, limit+1)
	if err != nil {
		return err
	}
	hb := (limit + 1) / 2
	nb := min(len(B), max(hb, limit-len(A)))
	na := min(len(A), limit-nb)
	page.Cards = append(reversed(A[:na]), B[:nb]...)
	page.MoreOlder = len(B) > nb
	page.MoreNewer = len(A) > na
	if len(B) > 0 && B[0].ID == a {
		c := B[0]
		page.At = &c
	} else {
		if len(B) == 0 && len(A) == 0 {
			ok, err := p.laneExists(ctx)
			if err != nil {
				return err
			}
			if !ok {
				return nil // D56: an unknown token's empty page answers at: null
			}
		}
		if page.At, err = p.card(ctx, a); err != nil {
			return err
		}
	}
	if len(page.Cards) > 0 {
		page.NewerUnread, err = p.newerUnread(ctx, page.Cards[0].ID)
	}
	return err
}
