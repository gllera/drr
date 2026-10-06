//go:build webui

package webui

import "embed"

// dist/ is git-ignored and filled by `make embed-fe` (a copy of dist/drrf minus
// source maps); //go:embed fails to compile when it is missing, which is the
// point of the tag.
//
//go:embed all:dist
var dist embed.FS

// FS is the shell drr serve answers at "/": the built reader and admin bundle.
var FS = mustSub(dist, "dist")

// Stub reports that FS is the committed stub, not the built bundle.
const Stub = false
