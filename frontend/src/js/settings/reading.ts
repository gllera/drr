// settings/reading.ts — the Reading section (D206), a placeholder:
// the Show read switch, List lanes by, the relevance threshold, the article
// text, the image proxy and the player speed move here in wave 2.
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
