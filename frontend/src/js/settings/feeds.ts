// settings/feeds.ts — the Feeds section (D206), a placeholder:
// the feed list, a feed's editor, Add feed and a tag's rollup move here in
// wave 2.
// Until then it shows one line.

import type { SectionView } from "./types"

export function mount(host: HTMLElement): SectionView {
   return {
      show: () => {
         const p = document.createElement("p")
         p.className = "srr-settings-building"
         p.textContent = "This section is being built."
         host.replaceChildren(p)
      },
      dispose: () => {},
   }
}
