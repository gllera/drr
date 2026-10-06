package main

import (
	"reflect"
	"strings"
	"testing"
)

// D19: gen-ts emits only what Go still owns — the article member's wire shape.
// srr's static contract (the format constants, the pack-name grammar, the
// manifest types, the binary layouts and their Go twin) is frozen in
// frontend/src/js/format.legacy.ts and no longer generated.
func TestGenerateTSEmitsOnlyTheArticleMember(t *testing.T) {
	ts, err := generateTS()
	if err != nil {
		t.Fatalf("generateTS: %v", err)
	}
	src := string(ts)
	var exports []string
	for line := range strings.SplitSeq(src, "\n") {
		if strings.HasPrefix(line, "export ") {
			exports = append(exports, line)
		}
	}
	if len(exports) != 1 || exports[0] != "export interface IArticleWire {" {
		t.Fatalf("exports = %q, want only the IArticleWire interface", exports)
	}
	for _, field := range []string{"   f: number // FeedID", "   a: number // FetchedAt", "   c: string // Content", "   g?: string // Lang"} {
		if !strings.Contains(src, field+"\n") {
			t.Errorf("IArticleWire lacks %q:\n%s", field, src)
		}
	}
	if !strings.Contains(src, "format.legacy.ts") {
		t.Error("the generated header does not point at the frozen format.legacy.ts")
	}
	if _, ok := reflect.TypeFor[GenTSCmd]().FieldByName("OutGo"); ok {
		t.Error("gen-ts still has the Go layout output (--out-go)")
	}
}
