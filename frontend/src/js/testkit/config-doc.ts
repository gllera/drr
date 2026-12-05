// testkit/config-doc.ts — test support for the configuration folding editor
// (D209): the live-shaped fixture, a generator of big documents and
// the naive oracles the fold model is checked against. The oracles are written
// from the spec's rule, quadratic and without looking at the model.

export const DOC = [
   "# drr configuration. Edit and save; drr shows the changes before applying them.",
   "# Remove an entry to delete it. Ids are the store's; a new entry has none.",
   "# Comments are not kept.",
   "version: 1", // 3
   "recipes:", // 4
   "  default:", // 5
   "    ingest: rss",
   "    pipe:", // 7
   "      - '#default'",
   "transforms:", // 9
   "  deals:", // 10
   "    prompt: |", // 11
   "      # Output",
   "      - one",
   "", // 14
   "      key: value", // 15
   "    template: |", // 16
   "      <p>{{title}}</p>",
   "relevance_profile: I read about AI.", // 18
   "categories:", // 19
   "  - id: 3", // 20
   "    path: AI/Agents",
   "  - path: Science", // 22
   "    closed: true",
   "category_sources:", // 24
   "  tags:", // 25
   "    - ai",
   "  feeds:", // 27
   "    - 0",
   "feeds:", // 29
   "  - id: 0", // 30
   "    title: Alpha",
   "    url: https://a.example.com/feed", // 32
   "    pipe:", // 33: an indentless sequence, no region
   "    - '#strip'", // 34
   "  # conflict: the store removed this entry", // 35
   "  - id: 12", // 36
   '    title: "Beta \\"B\\""',
   "    url: https://b.example.com/rss", // 38
   "  - title: Gamma", // 39
   "    url: https://g.example.com/rss",
   "", // 41: the empty line after the final "\n"
].join("\n")

// Regions (start -> end), the expected value of every regions test.
export const REGIONS = new Map([
   [4, 8],
   [5, 8],
   [7, 8],
   [9, 17],
   [10, 17],
   [11, 15],
   [16, 17],
   [19, 23],
   [20, 21],
   [22, 23],
   [24, 28],
   [25, 26],
   [27, 28],
   [29, 40],
   [30, 34],
   [36, 38],
   [39, 40],
])
export const ENTRY_FOLDS = [5, 10, 20, 22, 25, 27, 30, 36, 39] // foldEntries()
export const ENTRY_ROWS = [0, 1, 2, 3, 4, 5, 9, 10, 18, 19, 20, 22, 24, 25, 27, 29, 30, 35, 36, 39, 41]

export function bigDoc(feeds: number): string {
   const out = [
      "# drr configuration.",
      "# Remove an entry to delete it.",
      "# Comments are not kept.",
      "version: 1",
      "feeds:",
   ]
   for (let i = 0; i < feeds; i++) {
      out.push(
         `  - id: ${i}`,
         `    title: Feed ${i}`,
         `    url: https://f${i}.example.com/rss`,
         "    tags: [english]",
         "    pipe:",
         "    - '#default'",
         "    check_minutes: 60",
      )
   }
   return out.join("\n") + "\n"
}

const split = (text: string): string[] => text.match(/[^\n]*\n|[^\n]+/g) ?? [""]
const indentOf = (l: string): number => l.length - l.replace(/^[ \t]+/, "").length
const blank = (l: string): boolean => l.trim() === ""
const comment = (l: string): boolean => l.trim().startsWith("#")

export function naiveRegions(text: string): Map<number, number> {
   const lines = split(text)
   const out = new Map<number, number>()
   for (let i = 0; i < lines.length; i++) {
      if (blank(lines[i]) || comment(lines[i])) continue
      const ind = indentOf(lines[i])
      let end = -1
      for (let j = i + 1; j < lines.length; j++) {
         if (blank(lines[j])) continue
         if (indentOf(lines[j]) <= ind) break
         end = j
      }
      if (end > i) out.set(i, end)
   }
   return out
}

export function naiveProjection(text: string, folded: number[]): string {
   const lines = split(text)
   const regions = naiveRegions(text)
   const hidden = new Set<number>()
   for (const f of folded) {
      const end = regions.get(f)
      if (end === undefined) continue
      for (let l = f + 1; l <= end; l++) hidden.add(l)
   }
   return lines.filter((_, l) => !hidden.has(l)).join("")
}
