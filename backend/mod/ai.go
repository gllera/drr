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

// Rewriter turns an item into a transform's card (D140) and, when title
// is not empty, the item's new title (D151). ok is false when the
// item stays as it is, whatever the reason: a Rewriter reports no error, and
// #ai keeps the content and the title on every failure.
type Rewriter interface {
	Rewrite(ctx context.Context, transform string, i *RawItem) (content, title string, ok bool)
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
			content, title, ok := r.Rewrite(ctx, name, i)
			// A cancelled cycle cuts the fetch and records nothing (D102); no
			// other outcome of a rewrite is an error, a step error would drop
			// the item for good.
			if err := ctx.Err(); err != nil {
				return err
			}
			if ok {
				i.Content = content
				if title != "" {
					i.Title = title
				}
			}
			return nil
		}, nil
	})
}
