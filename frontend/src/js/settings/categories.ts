// settings/categories.ts — the Categories section (D206): the
// sorter's status line, the relevance profile box and the topic tree, with a
// branch's editor (sub-views `<id>`, `new:<parentId>`, `new:tree`) and the
// Sources picker (`sources:<id>`, `sources:tree`) drawn in place of them. The
// view is manage/categories.ts's, which reads the overview and hears it while
// mounted; this module gives it the host, under the old dialog's class so
// manage.css's `.categories` rules match inside the page. A branch's delete
// still asks in a dialog over the page. No leave check: leaving an editor
// drops its form, as Escape on the old dialog did.

import { categoriesView } from "../manage/categories"
import type { SectionCtx, SectionView } from "./types"

export function mount(host: HTMLElement, ctx: SectionCtx): SectionView {
   host.classList.add("categories")
   return categoriesView(host, ctx)
}
