// Package doctor holds the content checks over a sample of a feed's
// articles (D173): thin bodies, a block repeated across articles,
// duplicate titles, and fallbacks counted from processing notes.
//
// It is pure: no store and no network. Callers read the sample and hand it
// in. Its words and blocks are mod's (Words, Blocks), the one notion #strip
// shares, and its folding is engine.Fold's. The thresholds are the spec's
// initial numbers; the corpus run sets the final ones.
package doctor
