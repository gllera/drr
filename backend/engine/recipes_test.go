package engine

import (
	"reflect"
	"testing"
)

func TestRecipesRoundTrip(t *testing.T) {
	s := openT(t, Options{})
	mustRead(t, s, func(tx *Tx) error {
		rs, err := tx.Recipes(ctx)
		if len(rs) != 0 {
			t.Errorf("a fresh store stores recipes %v (default is seeded in memory by the caller)", rs)
		}
		return err
	})
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.PutRecipe(ctx, "default", Recipe{Pipe: []string{"#sanitize", "#minify"}}); err != nil {
			return err
		}
		if err := tx.PutRecipe(ctx, "tg", Recipe{Ingest: "tg-ingest", Secrets: []string{"telegram"}}); err != nil {
			return err
		}
		return tx.PutRecipe(ctx, "tg", Recipe{Ingest: "tg-ingest2", Pipe: []string{"#default", "#x"}})
	})
	mustRead(t, s, func(tx *Tx) error {
		rs, err := tx.Recipes(ctx)
		want := map[string]Recipe{
			"default": {Pipe: []string{"#sanitize", "#minify"}},
			"tg":      {Ingest: "tg-ingest2", Pipe: []string{"#default", "#x"}},
		}
		if !reflect.DeepEqual(rs, want) {
			t.Errorf("Recipes = %+v, want %+v (the upsert replaces all three columns)", rs, want)
		}
		return err
	})
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.DeleteRecipe(ctx, "tg"); err != nil {
			return err
		}
		return tx.DeleteRecipe(ctx, "never-existed")
	})
	mustRead(t, s, func(tx *Tx) error {
		rs, err := tx.Recipes(ctx)
		if _, ok := rs["tg"]; ok || len(rs) != 1 {
			t.Errorf("after delete: %v", rs)
		}
		return err
	})
	if err := s.Write(ctx, func(tx *Tx) error { return tx.PutRecipe(ctx, "", Recipe{}) }); err == nil {
		t.Error("PutRecipe with no name succeeded")
	}
	if st := settingsOf(t, s); st.Gen != 0 {
		t.Errorf("recipe writes bumped gen to %d", st.Gen)
	}
}

func TestSetDedupDays(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error { return tx.SetDedupDays(ctx, 7) })
	if got := settingsOf(t, s).DedupDays; got != 7 {
		t.Errorf("DedupDays = %d, want 7", got)
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.SetDedupDays(ctx, 0) })
	mustRead(t, s, func(tx *Tx) error {
		var n int
		if err := tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key = 'dd'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Error("SetDedupDays(0) kept the dd row; absent means the built-in default")
		}
		return nil
	})
	if err := s.Write(ctx, func(tx *Tx) error { return tx.SetDedupDays(ctx, -1) }); err == nil {
		t.Error("a negative store dedup default was accepted")
	}
	if st := settingsOf(t, s); st.Gen != 0 {
		t.Errorf("dd writes bumped gen to %d", st.Gen)
	}
}
