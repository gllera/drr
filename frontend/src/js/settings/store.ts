// settings/store.ts — the Store & data section (D206), a placeholder:
// the store rollup, Fetch all, the Duplicate window, OPML, the
// export, the store check and the versions move here in wave 2.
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
