package engine

import (
	"errors"
	"io/fs"
	"slices"
	"testing"
)

// D140: transforms are stored by name, read sorted, and an unchanged
// spec is not a change.
func TestTransformsRoundTrip(t *testing.T) {
	s := openAt(t, t.TempDir(), Options{})
	mustWrite(t, s, func(tx *Tx) error {
		for _, tr := range []Transform{{"b", "spec b"}, {"a", "spec a"}} {
			if changed, err := tx.PutTransform(ctx, tr.Name, tr.Spec); err != nil || !changed {
				t.Errorf("PutTransform(%s) = %v, %v; want true, nil", tr.Name, changed, err)
			}
		}
		if changed, err := tx.PutTransform(ctx, "a", "spec a"); err != nil || changed {
			t.Errorf("PutTransform with the same spec = %v, %v; want false, nil", changed, err)
		}
		if changed, err := tx.PutTransform(ctx, "a", "spec a2"); err != nil || !changed {
			t.Errorf("PutTransform with a new spec = %v, %v; want true, nil", changed, err)
		}
		return nil
	})
	gen := settingsOf(t, s).Gen
	mustRead(t, s, func(tx *Tx) error {
		got, err := tx.Transforms(ctx)
		if err != nil {
			return err
		}
		if want := []Transform{{"a", "spec a2"}, {"b", "spec b"}}; !slices.Equal(got, want) {
			t.Errorf("Transforms = %v, want %v", got, want)
		}
		return nil
	})
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.DeleteTransform(ctx, "a"); err != nil {
			t.Errorf("DeleteTransform: %v", err)
		}
		if err := tx.DeleteTransform(ctx, "a"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("second DeleteTransform = %v, want fs.ErrNotExist", err)
		}
		return nil
	})
	if got := settingsOf(t, s).Gen; got != gen {
		t.Errorf("gen moved %d -> %d; a transform changes nothing a reader shows", gen, got)
	}
}
