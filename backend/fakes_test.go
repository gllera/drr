package main

import (
	"context"
	"fmt"

	"drr/store"
)

// faultBackend injects a failure into Stat and promotes everything else from
// the embedded store. Fakes with genuinely distinct behaviour (counting,
// gating, failing mid-write) stay in the files that use them.
type faultBackend struct {
	store.Backend
	stat func(key string) error
}

func (f *faultBackend) Stat(ctx context.Context, key string) (int64, error) {
	if f.stat != nil {
		if err := f.stat(key); err != nil {
			return 0, err
		}
	}
	return f.Backend.Stat(ctx, key)
}

// failAll fails every key: a hook for faultBackend's stat.
func failAll() func(string) error {
	return func(k string) error { return fmt.Errorf("injected failure for %q", k) }
}
