const { dirname, join } = require("node:path")
const { Transformer } = require("@parcel/plugin")

// design.html's skeleton is index.html's (D128). The design harness boots
// the REAL app, which needs index.html's exact .srr-* DOM, so the harness page
// carries no copy of it: it holds one placeholder comment, and this transformer
// (wired for design.html alone in .parcelrc) puts index.html's marked region
// there, markers and comments included, byte for byte, before Parcel's own HTML
// pipeline sees the page. index.html is watched, so the dev server rebuilds
// design.html when it changes. A missing or doubled placeholder or marker fails
// the build rather than serving a harness with no skeleton.
const START = "<!-- srr:skeleton:start -->"
const END = "<!-- srr:skeleton:end -->"
const PLACEHOLDER = "<!-- srr:skeleton -->"

// The offset of `needle`'s one occurrence in `text`.
function once(text, needle, file) {
   const at = text.indexOf(needle)
   if (at < 0 || text.indexOf(needle, at + 1) >= 0) throw new Error(`${file}: needs exactly one ${needle}`)
   return at
}

module.exports = new Transformer({
   async transform({ asset, options }) {
      const indexPath = join(dirname(asset.filePath), "index.html")
      asset.invalidateOnFileChange(indexPath)
      const index = await options.inputFS.readFile(indexPath, "utf8")
      const start = once(index, START, "index.html")
      const end = once(index, END, "index.html")
      if (end < start) throw new Error(`index.html: ${END} comes before ${START}`)
      const page = await asset.getCode()
      const at = once(page, PLACEHOLDER, asset.filePath)
      // Slices, not String.replace: a `$` in the skeleton is not a pattern.
      asset.setCode(page.slice(0, at) + index.slice(start, end + END.length) + page.slice(at + PLACEHOLDER.length))
      return [asset]
   },
})
