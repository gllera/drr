// Package doctor holds the coverage of a stored article against the page it
// came from (CoverageOf, D176): the score the flight recorder and replay give
// an article. The feed doctor's content checks were parked (D178, tag
// feed-doctor-full).
//
// It is pure: no store and no network. Callers read the article and its page
// and hand them in. Its words and blocks are mod's (Words, Blocks), the one
// notion #strip shares, and its folding is engine.Fold's.
package doctor
