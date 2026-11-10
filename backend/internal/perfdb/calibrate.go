package perfdb

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"drr/engine"
)

// MaxSpread is D61(c)'s limit: measuring is refused when the slowest pinned
// CPU takes more than this multiple of the fastest one's calibration time.
const MaxSpread = 1.15

// ParseCPUList parses a taskset-style list: "0-3", "0,2,4-5".
func ParseCPUList(s string) ([]int, error) {
	var out []int
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 0 {
			return nil, fmt.Errorf("cpu list %q: bad cpu %q", s, lo)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return nil, fmt.Errorf("cpu list %q: bad range %q", s, part)
			}
		}
		for c := a; c <= b; c++ {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cpu list %q is empty", s)
	}
	return out, nil
}

// CheckSpread is D61(c): an error ("environment unfit: …", naming the CPUs)
// when the slowest calibration exceeds MaxSpread × the fastest. On the
// development VM, vCPUs 14–29 ran 2.4× slower than 0–13 (design §11.3), and a
// pinned set that strays onto such cores would measure the host, not drr.
func CheckSpread(cpus []int, times []time.Duration) error {
	if len(cpus) != len(times) || len(cpus) == 0 {
		return fmt.Errorf("calibration: %d cpus, %d times", len(cpus), len(times))
	}
	fast, slow := 0, 0
	fastD, slowD := times[0], times[0]
	for i, d := range times {
		if d < fastD {
			fast, fastD = i, d
		}
		if d > slowD {
			slow, slowD = i, d
		}
	}
	if ratio := float64(slowD) / float64(fastD); ratio > MaxSpread {
		return fmt.Errorf("environment unfit: cpu %d takes %s, %.2f× cpu %d's %s (limit %.2f×) — pin to cpus of one speed",
			cpus[slow], slowD, ratio, cpus[fast], fastD, MaxSpread)
	}
	return nil
}

// calibrator is the fixed CPU-bound loop: Fold over the vocabulary, plus one
// FTS5 ranking over an in-memory index of generated titles.
type calibrator struct {
	v    *vocab
	db   *sql.DB
	conn *sql.Conn
}

func newCalibrator(ctx context.Context) (*calibrator, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	c := &calibrator{v: newVocab(1), db: db, conn: conn}
	if _, err := conn.ExecContext(ctx, `CREATE VIRTUAL TABLE t USING fts5(tf, tokenize='unicode61 remove_diacritics 0', prefix='3')`); err != nil {
		c.close()
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		c.close()
		return nil, err
	}
	for id := range int64(20_000) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO t(rowid, tf) VALUES (?, ?)`, id, engine.Fold(c.v.Title(id, 1, false))); err != nil {
			_ = tx.Rollback()
			c.close()
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *calibrator) close() {
	_ = c.conn.Close()
	_ = c.db.Close()
}

// once times one pass of the loop.
func (c *calibrator) once() (time.Duration, error) {
	start := time.Now()
	for _, w := range c.v.words {
		_ = engine.Fold(w)
	}
	var n int
	// context.Background: no interrupt goroutine, so the whole pass runs on
	// the calling (pinned) thread.
	err := c.conn.QueryRowContext(context.Background(),
		`SELECT count(*) FROM (SELECT rowid FROM t WHERE t MATCH '"con"*' ORDER BY rank, rowid DESC LIMIT 50)`).Scan(&n)
	return time.Since(start), err
}

// best is the fastest of n passes: the noise a calibration must ignore is
// all upward.
func (c *calibrator) best(n int) (time.Duration, error) {
	var b time.Duration
	for i := range n {
		d, err := c.once()
		if err != nil {
			return 0, err
		}
		if i == 0 || d < b {
			b = d
		}
	}
	return b, nil
}
