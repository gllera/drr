package mod

import (
	"context"
	"testing"
)

// FuzzPipelineBoundsTheTree pins D110 on the content pipeline: content
// the guard passes parses into no more clones than scanTree charged it,
// which the clone budget caps (checkCharged), and a <p> block after it
// clones no more than the weight the scan holds active (checkBlockCharged);
// content it flags defuses into a copy it passes, and defusing that copy
// changes nothing; and the pipeline's DOM and string steps run over either
// without error, their output held to the same checks whenever the guard
// passes it.
func FuzzPipelineBoundsTheTree(f *testing.F) {
	for _, src := range ordinaryBodies() {
		f.Add(src[:min(len(src), 4<<10)])
	}
	for _, src := range hostileBodies() {
		f.Add(src[:min(len(src), 4<<10)])
	}
	f.Add(pile(40, 2<<10, boldID))
	f.Add(popped(40, 2<<10, func(i int) string { return boldID(i) + "<table><tr><td></b></td></tr></table>" }))
	f.Add(`<svg><desc><p>x</desc></svg><style><b id=1></style>`)
	f.Add(`<math><mi><b>x</b></mi></math><textarea><b id="1"></textarea>`)
	f.Add(`<a href="/1"><table><td><a href="/2"><table><td><p>x<p>x`)
	f.Add(`<p><nobr id=1><nobr id=2><div>x</nobr></div><p>x`)
	for _, root := range []string{"svg", "math"} {
		f.Add(pile(1, 2<<10, func(int) string { return linkPastForeignA(manyAttrs("a", 40), root) }))
	}

	ctx := context.Background()
	pipe, err := Compile([]string{"#unlazy", "#untrack", "#dedupmedia", "#embed", "#sanitize", "#minify"})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, content string) {
		if len(content) > 64<<10 {
			t.Skip()
		}
		if Amplifies(content) {
			out := Defuse(content)
			if Amplifies(out) {
				t.Fatalf("Defuse's copy still amplifies:\n in:  %q\n out: %q", content, out)
			}
			if again := Defuse(out); again != out {
				t.Fatalf("Defuse is not idempotent:\n once:  %q\n twice: %q", out, again)
			}
			content = out
		}
		checkCharged(t, "content", content)
		checkBlockCharged(t, content)

		item := &RawItem{Content: content, Link: "https://example.com/a/"}
		sess := NewSession(item)
		for _, st := range pipe.Steps() {
			if err := sess.Process(ctx, st); err != nil {
				t.Fatalf("%s on %q: %v", st.Token(), content, err)
			}
		}
		sess.Close()
		if !Amplifies(item.Content) {
			checkCharged(t, "pipeline output", item.Content)
		}
		checkBlockCharged(t, item.Content)
	})
}
