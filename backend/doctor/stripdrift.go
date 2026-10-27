package doctor

import (
	"fmt"

	"drr/engine"
	"drr/mod"
)

// StripSample is what #strip removed from one stored article: the HTML of
// each removed fragment as #strip keeps it (mod.RawItem.Stripped). Article is -1 for an item
// with no stored article (D177; doctor cannot import trace).
type StripSample struct {
	Article  int64
	Title    string
	Stripped []string
}

// removal is one signed block of one sample's removals.
type removal struct {
	occ    occurrence
	unique bool // enough words to be story text, if no other sample shares it
}

// StripDrift reports a #strip rule that removes text no other article's
// removals share. Boilerplate repeats across articles by definition, so a
// removal found in one article only, of at least StripDriftMinWords words, is
// likely story text. Each fragment is parsed tolerantly (a cut one may be
// malformed) and its blocks are signed as Repeated signs them, without the
// article's own host: a sample does not carry its link. It reads at most the
// first StripDriftMaxSample samples (callers pass the newest first), since it
// compares every sample with every other.
func StripDrift(s []StripSample) []Finding {
	s = s[:min(len(s), StripDriftMaxSample)]
	if len(s) < MinSample {
		return nil
	}
	blocks := make([][]removal, len(s))
	for i, sm := range s {
		title := engine.Fold(sm.Title)
		for _, frag := range sm.Stripped {
			for _, bl := range mod.Blocks(body(frag)) {
				o, words, ok := sign(bl, title, "")
				if !ok {
					continue
				}
				blocks[i] = append(blocks[i], removal{occ: o, unique: o.sig == "" && words >= StripDriftMinWords})
			}
		}
	}
	shared := func(self int, o occurrence) bool {
		for j := range blocks {
			if j == self {
				continue
			}
			for _, r := range blocks[j] {
				if alike(r.occ, o) {
					return true
				}
			}
		}
		return false
	}
	var count int
	var block string
	var ids []int64
	for i := range blocks {
		for _, r := range blocks[i] {
			if !r.unique || shared(i, r.occ) {
				continue
			}
			if count == 0 {
				block = cut(r.occ.text, maxBlockRunes)
			}
			count++
			if s[i].Article != -1 && len(ids) < 2 {
				ids = append(ids, s[i].Article)
			}
			break
		}
	}
	if count == 0 {
		return nil
	}
	return []Finding{{
		Check: "stripped", Count: count, Of: len(s), Block: block, Samples: ids,
		Text: fmt.Sprintf("#strip removed text found in no other article in %d of %d articles: likely story text.", count, len(s)),
	}}
}
