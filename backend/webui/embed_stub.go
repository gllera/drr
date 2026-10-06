//go:build !webui

package webui

import "embed"

//go:embed stub
var stub embed.FS

// FS is the shell drr serve answers at "/". This untagged build embeds the stub.
var FS = mustSub(stub, "stub")

// Stub reports that FS is the committed stub, not the built bundle.
const Stub = true
