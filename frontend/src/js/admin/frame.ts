// Clickjacking guard for the admin page. It drives a mutating API with the
// operator's session, so it must never run inside another site's frame. drr
// serve forbids that in admin.html's headers (CSP frame-ancestors 'none',
// X-Frame-Options DENY), but a <meta> CSP cannot carry that directive and the
// Parcel dev server sends no such header — so the page refuses on its own too.
// Returns true (and replaces the page) when it is framed.
export function refuseIfFramed(win: Window, body: HTMLElement): boolean {
   let framed: boolean
   try {
      framed = win.top !== win
   } catch {
      framed = true // a cross-origin top that cannot even be compared
   }
   if (framed) body.textContent = "The drr admin page refuses to run inside a frame. Open it directly."
   return framed
}
