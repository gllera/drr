// D184: a dedup key folds text as the store folds a title, with
// every space dropped, tested from outside the package as assetkey_test.go
// tests the asset-key pattern, so that aitx need not import the store.
package aitx_test

import (
	"os"
	"strings"
	"testing"

	"drr/aitx"
	"drr/engine"
	"drr/internal/jsonx"
)

// foldKey copies engine.Fold: if the store's fold moved alone, a dedup key
// would stop matching what the reader and search call the same text. Every
// fold vector the reader is pinned to, and a few deal-shaped strings, agree.
func TestFoldKeyIsTheEnginesFold(t *testing.T) {
	raw, err := os.ReadFile("../engine/testdata/fold-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vs []struct{ In string }
	if err := jsonx.Unmarshal(raw, &vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) < 16 {
		t.Fatalf("read %d fold vectors, want at least srr's 16", len(vs))
	}
	ins := []string{"Lámpara LED 2x1 — 44,99 €", "Auriculares Ñandú-Pro (2ª gen.)", "ΣΟΦΟΣ σοφος", "İstanbul ẞ"}
	for _, v := range vs {
		ins = append(ins, v.In)
	}
	for _, in := range ins {
		if got, want := aitx.FoldKey(in), strings.ReplaceAll(engine.Fold(in), " ", ""); got != want {
			t.Errorf("FoldKey(%q) = %q, the engine's fold without spaces %q", in, got, want)
		}
	}
}
