// testkit/dialog.ts — jsdom 29 implements <dialog> but neither showModal nor
// close, and every dialog in the reader opens through them (dialog.ts, the
// one modal mechanism). shimDialog installs the two on the prototype, once: a
// real implementation, should jsdom grow one, is kept (`??=`), and a second
// call is a no-op. close() dispatches the `close` event showModal's real
// close() fires (synchronously here, queued in a browser), so dialog.ts's
// on-close teardown runs under test as it does live.
export function shimDialog(): void {
   const proto = HTMLDialogElement.prototype as unknown as Record<string, unknown>
   proto.showModal ??= function (this: HTMLDialogElement) {
      this.open = true
   }
   proto.close ??= function (this: HTMLDialogElement) {
      if (!this.open) return
      this.open = false
      this.dispatchEvent(new Event("close"))
   }
}
