// settings/shortcuts.ts — the Shortcuts section (D206): this
// device's keys and touch gestures, read-only. The listing is the one the
// shortcuts card showed (dropdown.ts's shortcutsContent, a hand-kept mirror
// of app.ts's keymap), here without the card's Close: the page has its own
// way out. The `?` key opens Settings here. No sub-views, nothing to save, no
// leave check; its rules are styles.css's .srr-keys-*, which match anywhere.

import { shortcutsContent } from "../dropdown"
import type { SectionView } from "./types"

export function mount(host: HTMLElement): SectionView {
   return {
      // Static: drawn on the first show, kept on every later one.
      show: () => {
         if (host.childElementCount === 0) host.append(shortcutsContent())
      },
      dispose: () => {},
   }
}
