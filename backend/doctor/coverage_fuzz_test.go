package doctor

import "testing"

// FuzzCoverageOf scores arbitrary pages, content types, links and stored
// articles (D176). CoverageOf parses third parties' pages, with mod's
// parse and go-readability's extraction, on drr serve's goroutines, behind
// one recover (the main package's scoreCoverage) that no real input is known
// to reach: this target is what looks for one. A score it gives is a share in
// (0, 1] over a span of words. Its seeds are the probe shapes and the
// charset pages of D176's replay.
func FuzzCoverageOf(f *testing.F) {
	for _, c := range coverageShapes() {
		f.Add([]byte(c.page), "text/html; charset=utf-8", covLink, c.stored)
	}
	f.Add(m3Page(`<meta charset="utf-8">`), "text/html; charset=ISO-8859-1", covLink, m3Story)
	f.Add(m3Page(`<meta http-equiv="Content-Type" content="text/html; charset=UTF-8">`), "text/html; charset=windows-1252", "not a link", m3Story)
	f.Add(m3Page(""), "text/html; charset=ISO-8859-1", "", m3Story)
	f.Add(latin1Page(`<meta charset="utf-8">`), "text/html; charset=ISO-8859-1", covLink, latin1Story)
	f.Add(latin1Page(""), "", covLink, latin1Story)
	f.Fuzz(func(t *testing.T, page []byte, ctype, link, stored string) {
		if len(page) > 64<<10 || len(stored) > 64<<10 {
			t.Skip()
		}
		c, ok := CoverageOf(page, ctype, link, stored)
		if ok && (c.Share <= 0 || c.Share > 1 || c.SpanWords <= 0) {
			t.Fatalf("CoverageOf = %+v, true; want a share in (0, 1] over a span of words", c)
		}
	})
}
