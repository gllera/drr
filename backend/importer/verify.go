package importer

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"strings"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/internal/srrimport"
)

// maxFailures caps the failures one verification check lists.
const maxFailures = 10

// verifyOptions are Run's options as the verification reads them.
type verifyOptions struct {
	// sample is how many members V4 compares; 0 compares every imported
	// article by walking the source again.
	sample int
	// beforeVerify runs on the reservoir before V4 (a seam: a test alters
	// one sampled raw line in memory, never a file under the open store).
	beforeVerify func(sample []sampled)
}

// verification is what the checks measured, for the report.
type verification struct {
	sampled, of   int
	rules         int
	hits          int64
	checkWarnings int
}

// failures collects one verification's findings.
type failures []string

func (f *failures) add(format string, args ...any) { *f = append(*f, fmt.Sprintf(format, args...)) }

// verify is design §5, run on the open store before it is closed: V1–V6 (V7
// ran during the build). Any finding fails the import with ErrVerify, which
// leaves .import/ for `drr -o <dir>/.import store check`.
func verify(ctx context.Context, st *engine.Store, from string, s *snapshot, b *built, o verifyOptions) (*verification, error) {
	var fails failures
	v := &verification{}
	total, na := s.man.TotalArticles, s.man.DeltaArticles
	// V1: the walk yields exactly total_art lines, na of them in the deltas,
	// and no delta segment is empty (tag:idx_read.go:121-160).
	if b.dataLines != total-na {
		fails.add("V1: the data positions hold %d lines, the manifest's total_art − na is %d", b.dataLines, total-na)
	}
	if b.deltaLines != na {
		fails.add("V1: the delta segments hold %d lines, the manifest's na is %d", b.deltaLines, na)
	}
	if b.lines != total {
		fails.add("V1: the walk yielded %d lines, the manifest's total_art is %d", b.lines, total)
	}
	for _, seg := range b.segments {
		if seg.lines == 0 {
			fails.add("V1: delta segment %s is empty", seg.key)
		}
	}
	err := st.Read(ctx, func(tx *engine.Tx) error {
		// V2: every feed's rows = srr's total_art − xp; Σ = imported.
		feeds, err := tx.Feeds(ctx)
		if err != nil {
			return err
		}
		got, sum := map[int]int{}, 0
		for _, f := range feeds {
			got[f.ID] = f.Total
			sum += f.Total
		}
		for _, id := range s.ids {
			p := s.man.Feeds[id]
			if want := p.TotalArt - p.Expired; got[id] != want {
				fails.add("V2: feed %d has %d rows, srr's total_art − xp is %d", id, got[id], want)
			}
		}
		if len(feeds) != len(s.ids) {
			fails.add("V2: %d feeds imported, the manifest has %d", len(feeds), len(s.ids))
		}
		if sum != b.imported {
			fails.add("V2: the feeds' rows sum to %d, the walk imported %d", sum, b.imported)
		}
		// V3: the sequences.
		last, err := tx.LastID(ctx)
		if err != nil {
			return err
		}
		if last != int64(total)-1 {
			fails.add("V3: the last article id is %d, srr's total_art − 1 is %d", last, total-1)
		}
		if n := len(s.ids); n > 0 && len(feeds) > 0 && feeds[len(feeds)-1].ID != s.ids[n-1] {
			fails.add("V3: the highest feed id is %d, the manifest's is %d", feeds[len(feeds)-1].ID, s.ids[n-1])
		}
		// V5: the seen rows.
		rows := 0
		if err := tx.LoadSeen(ctx, s.ids, func(int, uint32, int64, bool) { rows++ }); err != nil {
			return err
		}
		if rows != b.seenRows {
			fails.add("V5: %d seen rows imported, the sidecar has %d for the imported feeds", rows, b.seenRows)
		}
		rules, err := tx.WatchRules(ctx)
		if err != nil {
			return err
		}
		v.rules = len(rules)
		for _, r := range rules {
			v.hits += r.Total
		}
		// V4: members against srr's raw lines.
		if o.sample > 0 {
			if o.beforeVerify != nil {
				o.beforeVerify(b.sample)
			}
			v.of = b.imported
			for _, sm := range b.sample {
				v.sampled++
				if err := sameMember(ctx, tx, sm.id, sm.raw, &fails); err != nil {
					return err
				}
			}
			return nil
		}
		var keys []string
		if s.man.Names != nil {
			keys = append(s.man.Names.DataKeys(), s.man.Names.DeltaKeys()...)
		}
		_, _, err = walkSource(ctx, from, keys, 0, func(chron int64, raw []byte, ln srrimport.Line) error {
			if f, ok := s.man.Feeds[ln.FeedID]; !ok || chron < int64(f.AddIdx) {
				return nil
			}
			v.sampled++
			return sameMember(ctx, tx, chron, raw, &fails)
		})
		v.of = v.sampled
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("verify: %w", err)
	}
	// V6: the engine's own consistency check.
	rep, err := st.Check(ctx)
	if err != nil {
		return nil, fmt.Errorf("verify: store check: %w", err)
	}
	for _, e := range rep.Errors {
		fails.add("V6: store check: %s", e)
	}
	v.checkWarnings = len(rep.Warnings)
	if len(fails) > 0 {
		shown := fails
		if len(shown) > 3*maxFailures {
			shown = append(shown[:3*maxFailures:3*maxFailures], fmt.Sprintf("… and %d more", len(fails)-3*maxFailures))
		}
		return v, fmt.Errorf("%w:\n  %s", ErrVerify, strings.Join(shown, "\n  "))
	}
	return v, nil
}

// sameMember is V4 for one article: drr's member (EncodeMember of the built
// row's decoded body, tx.Article) and srr's raw line, both decoded
// generically (numbers kept as their literals), must be equal. srr's side
// never goes through srrimport.Lines, so a decoder bug cannot hide on both
// sides; the comparison is not byte equality, because older srr packs may
// escape HTML differently from D2's encoding.
func sameMember(ctx context.Context, tx *engine.Tx, id int64, raw []byte, fails *failures) error {
	ad, ok, err := tx.Article(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		fails.add("V4: article %d has no row", id)
		return nil
	}
	member, err := engine.EncodeMember(ad)
	if err != nil {
		return err
	}
	got, err := genericJSON(member)
	if err != nil {
		return err
	}
	want, err := genericJSON(raw)
	if err != nil {
		fails.add("V4: srr's line for article %d does not decode: %v", id, err)
		return nil
	}
	if !reflect.DeepEqual(got, want) {
		fails.add("V4: article %d: drr's member %s differs from srr's line %s", id, clip(member), clip(raw))
	}
	return nil
}

func genericJSON(b []byte) (map[string]any, error) {
	v, err := genericValue(jsonx.NewDecoder(bytes.NewReader(b)))
	if err != nil || v == nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not a JSON object")
	}
	return m, nil
}

// literal is a JSON number as written, so two numbers compare exactly even
// past float64's 53 bits (what v1's UseNumber kept, D96).
type literal string

// genericValue reads one value from d as maps, slices, strings, literals,
// bools and nil.
func genericValue(d *jsontext.Decoder) (any, error) {
	tok, err := d.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case '{':
		m := map[string]any{}
		for d.PeekKind() != '}' {
			name, err := d.ReadToken()
			if err != nil {
				return nil, err
			}
			if m[name.String()], err = genericValue(d); err != nil {
				return nil, err
			}
		}
		_, err := d.ReadToken()
		return m, err
	case '[':
		s := []any{}
		for d.PeekKind() != ']' {
			v, err := genericValue(d)
			if err != nil {
				return nil, err
			}
			s = append(s, v)
		}
		_, err := d.ReadToken()
		return s, err
	case '"':
		return tok.String(), nil
	case '0':
		return literal(tok.String()), nil
	case 't', 'f':
		return tok.Bool(), nil
	}
	return nil, nil // null
}

// clip shortens a JSON line for a failure message.
func clip(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "…"
	}
	return string(b)
}
