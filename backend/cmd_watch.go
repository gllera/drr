package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"drr/engine"
	"drr/mod"
)

// `drr watch` — the keyword-watchlist verbs (spec §3.4 "Watch rules").
//
// Shaped like `drr recipe`: ls / show / set (upsert, full replace) / rm, every
// mutation a single write scope. Rules apply forward only: a rule's
// lane starts where it was declared (its `since`), and nothing backfills.
type WatchGroup struct {
	Ls   WatchLsCmd   `cmd:"" help:"List the keyword watch rules and when each lane starts."`
	Show WatchShowCmd `cmd:"" help:"Print one watch rule."`
	Set  WatchSetCmd  `cmd:"" help:"Add or replace a watch rule (its lane starts now; nothing is backfilled)."`
	Rm   WatchRmCmd   `cmd:"" help:"Remove a watch rule."`
}

// watchView is the flat record ls/show print (D26): the operator's spec plus
// the server-owned start of the rule's lane (read-only — `since` is stamped by
// set and never applied back).
type watchView struct {
	Name  string `json:"name" yaml:"name"`
	Match string `json:"match" yaml:"match"`
	Since int64  `json:"since" yaml:"since"`
}

func viewOfWatch(r engine.WatchRule) watchView {
	return watchView{Name: r.Name, Match: r.Spec, Since: r.Since}
}

// WatchLsCmd prints every rule, sorted by name. Same -f contract as `feed ls`
// / `recipe ls`.
type WatchLsCmd struct {
	formatFlag
}

func (o *WatchLsCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		rules, err := db.WatchRules(ctx)
		if err != nil {
			return err
		}
		out := make([]watchView, 0, len(rules))
		for _, r := range rules {
			out = append(out, viewOfWatch(r))
		}
		return printFormatted(o.Format, out)
	})
}

// WatchShowCmd prints one rule; errors if it does not exist.
type WatchShowCmd struct {
	Name string `arg:"" help:"Watch rule name."`
	formatFlag
}

func (o *WatchShowCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		rules, err := db.WatchRules(ctx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if r.Name == o.Name {
				return printFormatted(o.Format, viewOfWatch(r))
			}
		}
		return fmt.Errorf("watch rule %q not found", o.Name)
	})
}

// WatchSetCmd upserts a rule. The match specification is the remaining
// positional arguments joined with spaces, so both of these work and mean the
// same thing:
//
//	drr watch set cve 'title=/CVE-\d{4}/i' lang=en
//	drr watch set cve "title=/CVE-\d{4}/i lang=en"
type WatchSetCmd struct {
	Name  string   `arg:"" help:"Watch rule name (also the reader's lane label)."`
	Match []string `arg:"" optional:"" help:"Match conditions, #filter syntax: title=/re/[i] content=/re/[i] any=/re/[i] lang=en,es min_words=N. All must hold."`
}

func (o *WatchSetCmd) Run() error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		return setWatchRule(ctx, db, o.Name, strings.Join(o.Match, " "))
	})
}

// validateWatchRule is what a rule must satisfy before it may be stored: a
// legible name and a spec mod.ParseMatch can compile. Both entry points check
// it — `drr watch set` and `drr store import` — so an uncompilable spec fails
// the command instead of warning on every fetch cycle from then on.
func validateWatchRule(name, spec string) error {
	if err := validateWatchName(name); err != nil {
		return err
	}
	if _, err := mod.ParseMatch(spec); err != nil {
		return fmt.Errorf("watch rule %q: %w", name, err)
	}
	return nil
}

// setWatchRule validates and upserts. An unchanged spec is a NO-OP,
// deliberately: re-running the same command must not restart the lane, so
// the session rolls back (errRollback). A CHANGED spec restarts it (its
// `since` moves to now), because hits counted under a predicate that no
// longer exists mean nothing under the new one.
func setWatchRule(ctx context.Context, db *DB, name, spec string) error {
	if err := validateWatchRule(name, spec); err != nil {
		return err
	}
	changed, err := db.SetWatchRule(ctx, name, spec)
	if err != nil {
		return err
	}
	if !changed {
		return errRollback
	}
	return nil
}

// WatchRmCmd removes a rule and its lane.
type WatchRmCmd struct {
	Name string `arg:"" help:"Watch rule name to remove."`
}

func (o *WatchRmCmd) Run() error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		return removeWatchRule(ctx, db, o.Name)
	})
}

// removeWatchRule deletes one rule; an unknown name is a plain error
// (exit 1), as it always was.
func removeWatchRule(ctx context.Context, db *DB, name string) error {
	if err := db.DeleteWatchRule(ctx, name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("watch rule %q not found", name)
		}
		return err
	}
	return nil
}

// watchNameMax is the longest watch rule name, in bytes.
const watchNameMax = 64

// validateWatchName bounds a rule name. It is reader-displayed (the lane
// label) and operator-typed, so keep it legible and quoting-free. Spelled out
// rather than as a character class because the error should say which rule was
// rejected and why.
func validateWatchName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("watch rule name is required")
	case len(name) > watchNameMax:
		return fmt.Errorf("watch rule name %q is longer than %d bytes", name, watchNameMax)
	}
	for _, r := range name {
		if r <= ' ' || r == '"' || r == 0x7f {
			return fmt.Errorf("watch rule name %q must not contain whitespace, quotes or control characters", name)
		}
	}
	return nil
}
