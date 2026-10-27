// Package doctor holds the content checks over a sample of a feed's
// articles (D173): thin bodies, a block repeated across articles,
// duplicate titles, and fallbacks counted from processing notes, each named
// with its likely cause and next step (cause.go, spec §4's table); and the
// coverage of a stored article against its page (coverage.go, D176); and
// the text a #strip rule removed from one article and from no other
// (stripdrift.go, D177).
//
// It is pure: no store and no network. Callers read the sample and hand it
// in. Its words and blocks are mod's (Words, Blocks), the one notion #strip
// shares, and its folding is engine.Fold's. The thresholds are the spec's
// initial numbers; the corpus run sets the final ones.
package doctor
