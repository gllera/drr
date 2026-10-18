package engine

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"

	"drr/mod"
)

// assetPrefix is the reserved directory for self-hosted media under the data
// dir; AssetKeys bails on content that does not even contain it.
const assetPrefix = "assets/"

// AssetKeyRe is the strict asset key grammar: assets/<2-hex>/<16-hex><ext>,
// extension optional. Anything else — drr.db, a schema-1 pack file left beside
// it, traversal attempts — is refused outright. It is the guard on every join
// of a key onto the data dir (assetPath).
var AssetKeyRe = regexp.MustCompile(`^assets/[0-9a-f]{2}/[0-9a-f]{16}(\.[A-Za-z0-9]+)?$`)

// AssetKeys returns every self-hosted asset key (assets/…) referenced by
// content's media/link attributes (mod's assetAttrs set, via the shared
// VisitAssetAttrs walk), sorted and unique. Candidates are validated against
// AssetKeyRe, not a bare prefix: adversarial feed content like
// `assets/../drr.db` must never become a key (a rejected key is simply not
// counted: leak-safe, never delete-unsafe). Unparseable HTML contributes
// nothing — the content is stored as-is, and an error here would wedge
// expiry forever. (srr's collectAssetRefs, db_expire.go, with a slice result.)
func AssetKeys(content string) []string {
	if content == "" || !strings.Contains(content, assetPrefix) {
		return nil
	}
	nodes, err := mod.ParseBodyFragment(content)
	if err != nil {
		return nil
	}
	var keys []string
	mod.VisitAssetAttrs(nodes, func(a *html.Attribute) {
		if AssetKeyRe.MatchString(a.Val) {
			keys = append(keys, a.Val)
		}
	})
	slices.Sort(keys)
	return slices.Compact(keys)
}
