package mod

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"slices"
)

// AIStep is the pipe token that runs an AI transform: "#ai name=<transform>"
// (D140).
const AIStep = "#ai"

// AISteps yields every #ai token of pipe, in order, with its name parameter
// ("" when it has none). A token that does not parse is skipped: it is
// refused where the pipe is validated.
func AISteps(pipe []string) iter.Seq2[string, string] {
	return func(yield func(token, name string) bool) {
		for _, tok := range pipe {
			step, p, err := ParseStep(tok)
			if err != nil || step != AIStep {
				continue
			}
			if !yield(tok, p["name"]) {
				return
			}
		}
	}
}

// AITransforms returns the transforms pipe's #ai steps name (AISteps), in
// order, duplicates and empty names removed.
func AITransforms(pipe []string) []string {
	var out []string
	for _, name := range AISteps(pipe) {
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// Card is what a Rewriter made of an item: the transform's card (D140),
// the item's new title, "" to keep its own (D151), and the card's dedup
// key (D184), nil when the transform declares no dedup: or the
// answer makes none.
type Card struct {
	Content, Title string
	DedupKey       *int64
}

// Rewriter turns an item into a transform's Card. ok is false when the item
// stays as it is, whatever the reason: a Rewriter reports no error, and #ai
// keeps the content, the title and the dedup key on every failure.
type Rewriter interface {
	Rewrite(ctx context.Context, transform string, i *RawItem) (card Card, ok bool)
}

type rewriterKey struct{}

// WithRewriter returns ctx with the Rewriter #ai steps run through. Like
// WithSecretScopes it is stamped per run; a ctx without one runs #ai as a
// no-op, which is how a fetch with no AI key, and a preview, keep their content.
func WithRewriter(ctx context.Context, r Rewriter) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, rewriterKey{}, r)
}

func rewriterFromContext(ctx context.Context) Rewriter {
	r, _ := ctx.Value(rewriterKey{}).(Rewriter)
	return r
}

func init() {
	RegisterRemoteMarkup("ai", func(p Params) (Processor, error) {
		if err := p.only("name"); err != nil {
			return nil, err
		}
		name, err := p.String("name", "")
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, fmt.Errorf("missing parameter %q", "name")
		}
		return func(ctx context.Context, i *RawItem) error {
			r := rewriterFromContext(ctx)
			if r == nil {
				slog.Debug("ai step skipped: no rewriter", "transform", name, "link", i.Link)
				return nil
			}
			card, ok := r.Rewrite(ctx, name, i)
			// A cancelled cycle cuts the fetch and records nothing (D102); no
			// other outcome of a rewrite is an error, a step error would drop
			// the item for good.
			if err := ctx.Err(); err != nil {
				return err
			}
			if ok {
				i.Content = card.Content
				if card.Title != "" {
					i.Title = card.Title
				}
				// The key names the card the item now holds, so a later
				// #ai's card replaces an earlier one's key, none included
				// (D184).
				i.DedupKey = card.DedupKey
			}
			return nil
		}, nil
	})
}
