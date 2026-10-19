// Clickjacking guard for the reader. It hosts the management dialogs, which
// drive a mutating API with the operator's session, so it must never run inside
// another site's frame. drr serve forbids that in index.html's headers
// (readerCSPHeader's frame-ancestors 'none', X-Frame-Options DENY), but a
// <meta> CSP cannot carry that directive and the Parcel dev server sends no such
// header — so the page refuses on its own too.
// Returns true (and replaces the page) when it is framed.
export function refuseIfFramed(win: Window, body: HTMLElement): boolean {
   let framed: boolean
   try {
      framed = win.top !== win
   } catch {
      framed = true // a cross-origin top that cannot even be compared
   }
   if (framed) body.textContent = "drr refuses to run inside a frame. Open it directly."
   return framed
}
