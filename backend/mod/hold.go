package mod

import "context"

// Holder decides whether a step holds back an item it could not finish for
// a reason that may pass by the next fetch (D186): #readability's
// page fetch failing on a network error, a timeout, HTTP 429 or 5xx, or an
// empty page. A held item is marked (RawItem.Held), noted (NoteHeld), and
// its pipe stops at that step, so no later step (#ai, a shell command)
// spends on it; the fetch then leaves it out whole, unstored and
// unremembered, and the next fetch takes it in again as new.
//
// Only drr serve's scheduled cycles install one, for an item the next fetch
// is sure to take in again, and a replay installs one that holds what its
// recording held. Without one nothing is held: the step falls back as it
// always did.
type Holder interface {
	// Hold reports whether to hold i, and counts the hold when it does.
	Hold(i *RawItem) bool
}

type holderKey struct{}

// WithHolder returns ctx carrying h for the steps that may hold an item.
func WithHolder(ctx context.Context, h Holder) context.Context {
	return context.WithValue(ctx, holderKey{}, h)
}

// hold reports whether ctx's Holder holds i: false without one.
func hold(ctx context.Context, i *RawItem) bool {
	h, _ := ctx.Value(holderKey{}).(Holder)
	return h != nil && h.Hold(i)
}
