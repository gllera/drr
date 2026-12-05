// settings/recipes.ts — the Recipes section (D206), a placeholder:
// the recipes table, the preview panel and a recipe's editor move here in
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
