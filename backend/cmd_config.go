package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

type ConfigCmd struct {
	Cycle cycleFlags `embed:"" group:"Fetch-cycle flags:"`
	Net   netFlags   `embed:"" group:"Network flags:"`

	Categorize categorizeFlags `embed:"" group:"Category sorting flags:"`
	AI         aiFlags         `embed:"" group:"AI transform flags:"`
	Summary    summaryFlags    `embed:"" group:"Article summary flags:"`
	Digest     digestFlags     `embed:"" group:"Daily digest flags:"`

	Key string `arg:"" optional:"" help:"Config key to print (omit for all)."`
}

// expectedEnv is the conventional env-var name for a global shown as `name`:
// DRR_<SCREAMING_SNAKE(name)>, so cmd_config can tell whether an env name is
// mechanically derivable from the displayed field name.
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
// masked by the shared maskSecret placeholder so `drr config` never reveals them.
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
	// The category sorter's flags are not in the globals (categorize.go): the
	// command's own copy holds the resolved values. The key FILE'S PATH prints,
	// never the key.
	cv := reflect.ValueOf(o.Categorize)
	// So are the AI flags (ai.go, D140): the key file's path, never
	// the key.
	av := reflect.ValueOf(o.AI)
	// And the summary and digest engines' settings (D156, D159), which hold no
	// key of their own: theirs is ai-key-file's.
	scoped := []reflect.Value{cv, av, reflect.ValueOf(o.Summary), reflect.ValueOf(o.Digest)}

	if o.Key == "" {
		printFields(gv, "", globalEnvName)
		for _, v := range scoped {
			printFields(v, "", globalEnvName)
		}
		if len(secrets) > 0 {
			fmt.Println("secrets:")
			printSecretEntries("  ")
		}
		return nil
	}

	// The drr.yaml secrets section, always masked: the whole section ("secrets"),
	// one scope ("secrets.telegram"), or one entry ("secrets.telegram.TOKEN").
	// Scope names may not contain '.' (parseSecrets rejects them), so the first
	// Cut is unambiguous.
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

	if printFieldNamed(gv, o.Key) || slices.ContainsFunc(scoped, func(v reflect.Value) bool { return printFieldNamed(v, o.Key) }) {
		return nil
	}

	return fmt.Errorf("unknown config key: %s", o.Key)
}
