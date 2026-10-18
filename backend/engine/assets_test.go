package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSweepAssets(t *testing.T) {
	s := openT(t, Options{})
	dead, vanished, live, stuck := assetKey(1), assetKey(2), assetKey(3), assetKey(4)
	for _, k := range []string{dead, live} {
		writeAsset(t, s, k, []byte(k))
	}
	// The stuck key's path is a non-empty directory, so its unlink fails
	// (ENOTEMPTY) the way a real one can, without any seam.
	stuckPath, _ := assetPath(s.Dir(), stuck)
	if err := os.MkdirAll(stuckPath, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stuckPath, "pin"), nil, 0o640); err != nil {
		t.Fatal(err)
	}
	// Two rows no key grammar admits, at n = 0: the sweep must never unlink
	// what they name (drr.db itself, a file outside the data dir).
	outside := filepath.Join(filepath.Dir(s.Dir()), "x")
	if err := os.WriteFile(outside, []byte("keep"), 0o640); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES
			(?, 0, 0, 1), (?, 0, 0, 1), (?, 1, 0, 1), (?, 0, 0, 1), ('drr.db', 0, 0, 1), ('../x', 0, 0, 1)`,
			dead, vanished, live, stuck)
		return err
	})
	removed, err := s.SweepAssets(ctx)
	if removed != 2 {
		t.Errorf("removed = %d, want 2 (dead, and vanished whose file was already gone)", removed)
	}
	if err == nil {
		t.Error("an unlink failure was not reported")
	}
	refs := assetRefs(t, s)
	for _, k := range []string{dead, vanished} {
		if _, ok := refs[k]; ok {
			t.Errorf("%s: row kept after a successful sweep", k)
		}
	}
	for _, k := range []string{live, stuck, "drr.db", "../x"} {
		if _, ok := refs[k]; !ok {
			t.Errorf("%s: row deleted, want it kept", k)
		}
	}
	for _, k := range []string{live, stuck} {
		p, _ := assetPath(s.Dir(), k)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: file gone: %v", k, err)
		}
	}
	deadPath, _ := assetPath(s.Dir(), dead)
	if _, err := os.Stat(deadPath); !os.IsNotExist(err) {
		t.Errorf("the dead asset's file survived: %v", err)
	}
	for _, p := range []string{filepath.Join(s.Dir(), "drr.db"), outside} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was touched by the sweep: %v", p, err)
		}
	}
	// The stuck row is retried by the next sweep once its unlink works.
	if err := os.Remove(filepath.Join(stuckPath, "pin")); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.SweepAssets(ctx); removed != 1 || err != nil {
		t.Errorf("retry sweep = %d, %v; want 1, nil", removed, err)
	}
}

// asset heal's accounting (§4.2, D43): the owner's ab moves by the size
// delta while the key is referenced, and gen moves either way.
func TestSetAssetSize(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	k, idle := assetKey(1), assetKey(2)
	insertWithKeys(t, s, map[string]int64{k: 100, idle: 5}, ArticleData{FeedID: a, Content: img(k, idle)})
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE asset_refs SET n = 0 WHERE key = ?`, idle)
		if err == nil {
			_, err = tx.tx.ExecContext(ctx, `UPDATE feeds SET ab = ab - 5 WHERE id = ?`, a)
		}
		return err
	})
	gen := settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error {
		found, err := tx.SetAssetSize(ctx, k, 160)
		if !found {
			t.Error("a referenced key was not found")
		}
		return err
	})
	if f := feedRow(t, s, a); f.AssetBytes != 160 {
		t.Errorf("ab = %d, want 100 + 60", f.AssetBytes)
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("gen %d → %d, want +1 (D43)", gen, got)
	}
	gen = settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.SetAssetSize(ctx, idle, 50); return err })
	if f, r := feedRow(t, s, a), assetRefs(t, s)[idle]; f.AssetBytes != 160 || r.Size != 50 {
		t.Errorf("unreferenced key: ab %d (want 160, unchanged), size %d (want 50)", f.AssetBytes, r.Size)
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("n = 0 row: gen %d → %d, want +1 (D43: the heal is still a state change)", gen, got)
	}
	gen = settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error {
		found, err := tx.SetAssetSize(ctx, assetKey(3), 9)
		if found {
			t.Error("a key with no row was found")
		}
		return err
	})
	if got := settingsOf(t, s).Gen; got != gen {
		t.Errorf("a key with no row: gen %d → %d, want unchanged (nothing was written)", gen, got)
	}
	if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.SetAssetSize(ctx, "drr.db", 9); return err }); err == nil {
		t.Error("SetAssetSize accepted a non-key")
	}
}
