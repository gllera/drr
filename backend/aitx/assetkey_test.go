// D156: aitx's asset-key pattern is the engine's, tested from outside the
// package so that it holds even should engine come to import aitx.
package aitx_test

import (
	"testing"

	"drr/aitx"
	"drr/engine"
)

// D156: a summary gives a self-hosted picture an image id when its src
// matches assetKey, which copies engine.AssetKeyRe so that aitx does not
// import the store. If the engine's key grammar moved alone, summaries would
// silently stop showing the article's own pictures: the two stay equal.
func TestAssetKeyIsTheEngines(t *testing.T) {
	if got, want := aitx.AssetKey.String(), engine.AssetKeyRe.String(); got != want {
		t.Fatalf("aitx's asset-key pattern is %q, the engine's %q: copy the engine's", got, want)
	}
}
