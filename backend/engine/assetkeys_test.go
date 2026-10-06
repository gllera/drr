package engine

import (
	"slices"
	"testing"
)

func TestAssetKeys(t *testing.T) {
	content := `<img src="assets/aa/1111111111111111.webp">` +
		`<video src="assets/bb/2222222222222222.webm" poster="assets/cc/3333333333333333.webp"></video>` +
		`<audio src="assets/dd/4444444444444444.opus"></audio>` +
		`<a href="assets/ee/5555555555555555.pdf">doc</a>` +
		`<img src="https://x.example/ext.jpg"><a href="relative/path.html">r</a>` +
		// assets/-prefixed but NOT the strict key grammar: traversal attempts
		// and malformed hashes must never be harvested — the sweep unlinks
		// what these keys name, so a loose prefix check would delete outside
		// assets/.
		`<img src="assets/../drr.db"><a href="assets/../../etc/passwd">t</a>` +
		`<img src="assets/aa/UPPERCASE.webp"><img src="assets/aa/1111.webp">` +
		// A repeat within one article counts once.
		`<img src="assets/aa/1111111111111111.webp">`
	want := []string{
		"assets/aa/1111111111111111.webp",
		"assets/bb/2222222222222222.webm",
		"assets/cc/3333333333333333.webp",
		"assets/dd/4444444444444444.opus",
		"assets/ee/5555555555555555.pdf",
	}
	if got := AssetKeys(content); !slices.Equal(got, want) {
		t.Fatalf("AssetKeys = %v, want %v (sorted, unique)", got, want)
	}
	// The fast path and empty content contribute nothing.
	for _, c := range []string{"", "<p>no asset refs at all</p>", "<p>assets/aa/1111111111111111.webp in text</p>"} {
		if got := AssetKeys(c); len(got) != 0 {
			t.Errorf("AssetKeys(%q) = %v, want none", c, got)
		}
	}
}

func TestAssetKeyRe(t *testing.T) {
	for key, want := range map[string]bool{
		"assets/aa/0123456789abcdef":      true,
		"assets/aa/0123456789abcdef.webp": true,
		"assets/aa/0123456789abcdef.MP4":  true,
		"assets/aa/0123456789ABCDEF.webp": false,
		"assets/a/0123456789abcdef.webp":  false,
		"assets/aa/0123456789abcde.webp":  false,
		"assets/../drr.db":                false,
		"drr.db":                          false,
		"packs/0.gz":                      false,
		"assets/aa/0123456789abcdef.we/b": false,
	} {
		if got := AssetKeyRe.MatchString(key); got != want {
			t.Errorf("AssetKeyRe(%q) = %v, want %v", key, got, want)
		}
	}
}
