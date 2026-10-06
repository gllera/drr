// The content-hash asset key grammar: assets/<2hex>/<16hex><ext>. The one
// source string fmt.ts (ASSET_KEY), data.ts (ASSET_REF_RE) and sw-grammar.ts
// (RE_ASSET) build their own RegExps from, each with its own anchors and flags.
// A leaf with no imports, so no generated file can break the reader's load
// (D19).
export const ASSET_KEY_SRC = String.raw`assets/[0-9a-f]{2}/[0-9a-f]{16}(?:\.\w+)?`
