// Package webui holds the reader and admin shell drr serve embeds (spec §2.2).
// A `-tags webui` build compiles in the real bundle the Makefile's embed-fe
// step copies into dist/; every untagged build (vet, test, race, lint, gen-ts)
// compiles a committed one-page stub instead and needs no Node toolchain.
package webui

import "io/fs"

// StubMarker is the meta tag every stub page carries; the -tags webui test
// asserts the real bundle does not.
const StubMarker = `<meta name="drr-webui" content="stub">`

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
