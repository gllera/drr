package mod

import (
	"context"
	"sync"

	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/minify/v2/html"
)

// minifier is #minify's one minifier for the process: minify/v2's M.String is
// safe for concurrent use (its media-type table sits behind an RWMutex), and
// html.Minify keeps no state between calls, so every compiled step shares it.
var minifier = sync.OnceValue(func() *minify.M {
	mi := minify.New()
	mi.AddFunc("text/html", html.Minify)
	return mi
})

func init() {
	Register("minify", func(p Params) (Processor, error) {
		if err := p.only(); err != nil {
			return nil, err
		}
		mi := minifier()
		return func(_ context.Context, i *RawItem) (err error) {
			i.Content, err = mi.String("text/html", i.Content)
			return err
		}, nil
	})
}
