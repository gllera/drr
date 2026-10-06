package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"drr/store"
)

type ConfigCmd struct {
	Cycle cycleFlags `embed:"" group:"Fetch-cycle flags:"`
	GC    gcFlags    `embed:"" group:"Fetch-cycle flags:"`
	Net   netFlags   `embed:"" group:"Network flags:"`

	Key string `arg:"" optional:"" help:"Config key to print (omit for all)."`
}

// expectedEnv is the conventional env-var name for a global shown as `name`:
// DRR_<SCREAMING_SNAKE(name)>. It still mirrors store.EnvName's grammar (less
// the scheme), but with the DRR_ prefix, so cmd_config can tell whether an env
// name is mechanically derivable from the displayed field name.
func expectedEnv(name string) string {
	return "DRR_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// globalEnvName returns the env var that sets a global flag (its kong env: tag),
// or "" when that name is the conventional derivation of the field name — there
// is no need to print what the reader can derive. A hand-rolled tag that breaks
// the convention is still returned so it stays visible.
func globalEnvName(f reflect.StructField) string {
	if env := f.Tag.Get("env"); env != expectedEnv(fieldName(f)) {
		return env
	}
	return ""
}

// printSecretScope prints one scope's secrets, sorted by name, with values
// masked by the shared maskSecret placeholder so `srr config` never reveals them.
func printSecretScope(indent string, vars map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		fmt.Printf("%s%s: %v\n", indent, name, maskSecret(vars[name]))
	}
}

// printSecretEntries prints every secret scope with its masked entries nested
// under it, scopes sorted by name.
func printSecretEntries(indent string) {
	for _, scope := range slices.Sorted(maps.Keys(secrets)) {
		fmt.Printf("%s%s:\n", indent, scope)
		printSecretScope(indent+"  ", secrets[scope])
	}
}

func (o *ConfigCmd) Run() error {
	gv := reflect.ValueOf(*globals)

	// Every registered backend section is printed regardless of the active store
	// scheme, so unset (inactive-backend) configs are discoverable too. Sorted
	// for deterministic output (store.Configs returns a map).
	cfgs := store.Configs()
	schemes := slices.Sorted(maps.Keys(cfgs))

	if o.Key == "" {
		printFields(gv, "", globalEnvName)
		// Backend sections carry no env annotation: store.EnvName is the
		// conventional SRR_<SCHEME>_<FIELD> derivation by construction, so there
		// is never a deviating name to show.
		for _, scheme := range schemes {
			fmt.Printf("%s:\n", scheme)
			printFields(reflect.ValueOf(cfgs[scheme]).Elem(), "  ", nil)
		}
		if len(secrets) > 0 {
			fmt.Println("secrets:")
			printSecretEntries("  ")
		}
		return nil
	}

	// The srr.yaml secrets section, always masked: the whole section ("secrets"),
	// one scope ("secrets.telegram"), or one entry ("secrets.telegram.TOKEN").
	// Resolved before the backend-section lookup since "secrets" is not a store
	// scheme. Scope names may not contain '.' (parseSecrets rejects them), so the
	// first Cut is unambiguous.
	if o.Key == "secrets" {
		printSecretEntries("")
		return nil
	}
	if rest, ok := strings.CutPrefix(o.Key, "secrets."); ok {
		scope, name, hasName := strings.Cut(rest, ".")
		if vars, exists := secrets[scope]; exists {
			if !hasName {
				printSecretScope("", vars)
				return nil
			}
			if val, exists := vars[name]; exists {
				fmt.Println(maskSecret(val))
				return nil
			}
		}
	}

	if printFieldNamed(gv, o.Key) {
		return nil
	}

	// A whole backend section by scheme ("s3"), then a single field ("s3.region"),
	// both resolved against the registry rather than the active store's scheme.
	if cfg, ok := cfgs[o.Key]; ok {
		printFields(reflect.ValueOf(cfg).Elem(), "", nil)
		return nil
	}

	if scheme, field, ok := strings.Cut(o.Key, "."); ok {
		if cfg, ok := cfgs[scheme]; ok {
			if printFieldNamed(reflect.ValueOf(cfg).Elem(), field) {
				return nil
			}
		}
	}

	return fmt.Errorf("unknown config key: %s", o.Key)
}
