// settings/config.ts — the Configuration section (D206), a placeholder:
// the configuration's outline and whole text, its review, apply and
// leave check move here in wave 2.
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
