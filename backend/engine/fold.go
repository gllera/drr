// Package engine owns drr's store (spec §3, design §1): every SQL statement
// over drr.db, the article bodies and their member encoding, title folding,
// asset-key harvesting, expiry, feed deletion, read state, `store check` and
// the low-level insert primitives the importer calls, plus the connection
// layer under it (open, pragmas, pools, schema, migrations: sqldb.go,
// schema.go) and the assets/ tree's five Asset* methods (assetstore.go). It
// has no globals, no network and no ingest/pipe execution.
package engine

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Fold is the title folding contract (srr's foldSearchText, verbatim): NFD →
// drop nonspacing marks → lowercase per rune → ς→σ → non-letter/number runes
// separate words → single-space joined. NFD-before-lowercase neutralizes the
// Go-simple vs JS-full case-mapping divergences (İ, ẞ); the ς→σ map patches
// JS's context-sensitive final sigma. The FTS index, `drr art -q`, the seen
// pool's title hash and the reader's fold() (search.ts) all share it;
// testdata/fold-vectors.json pins both sides.
func Fold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pending := false
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		r = unicode.ToLower(r)
		if r == 'ς' {
			r = 'σ'
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			pending = b.Len() > 0
			continue
		}
		if pending {
			b.WriteRune(' ')
			pending = false
		}
		b.WriteRune(r)
	}
	return b.String()
}
