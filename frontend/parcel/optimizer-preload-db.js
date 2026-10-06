const { Optimizer } = require("@parcel/plugin")

// The reader's boot request, warmed by the browser while the bundle loads
// (spec §5.1, "Boot"): GET /api/state, the one request boot sends with no `i`
// and no extra header. `crossorigin` is UNCONDITIONAL: api.ts's fetch is a
// mode-"cors" request with credentials "same-origin", and a preload is reused
// only when its mode and credentials match — `as="fetch"` with no
// `crossorigin` is a no-cors preload that fetch() would request a second time.
// (The file keeps its old name; it preloaded the static store's db.gz.)
const tag = '<link rel="preload" href="/api/state" as="fetch" crossorigin>'

module.exports = new Optimizer({
   async optimize({ contents, bundle }) {
      if (bundle.type !== "html") return { contents }
      // The admin console (src/admin.html) boots from its own requests — skip
      // the preload there. Keyed on the SOURCE entry, not the output name, so it
      // is unaffected by how parcel names admin.html's build output.
      const entry = bundle.getMainEntry && bundle.getMainEntry()
      if (entry && entry.filePath && entry.filePath.endsWith("admin.html")) return { contents }
      let html = contents.toString().replace("</head>", tag + "</head>")
      html = html.replace(/\n\s*/g, "")
      return { contents: html }
   },
})
