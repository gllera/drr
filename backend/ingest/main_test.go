package ingest

import (
	"slices"
	"testing"
)

func TestSelectPrecedence(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		want  string
	}{
		{"feed-wins", []string{"feed", "glob"}, "feed"},
		{"global-when-feed-empty", []string{"", "glob"}, "glob"},
		{"default-when-all-empty", []string{"", ""}, "#feed"},
		{"feed-overrides-default", []string{"#custom", ""}, "#custom"},
		{"no-names", nil, "#feed"},
		// The three-level chain of Feed.Fetch: feed override > recipe > default recipe.
		{"feed-override-wins", []string{"ovr", "recipe", "def"}, "ovr"},
		{"recipe-when-override-empty", []string{"", "recipe", "def"}, "recipe"},
		{"default-recipe-last", []string{"", "", "def"}, "def"},
		{"builtin-when-chain-empty", []string{"", "", ""}, "#feed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Select(tt.names...); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuiltinsRegistered(t *testing.T) {
	for _, name := range []string{"#feed"} {
		if _, ok := registry[name]; !ok {
			t.Errorf("built-in %q is not registered", name)
		}
	}
}

// D214: Builtins lists the registry's strategies, sorted, each one
// IsBuiltin accepts: the configuration editor's step docs are held to it.
func TestBuiltinsListsTheRegistry(t *testing.T) {
	got := Builtins()
	if want := []string{Digest, Builtin}; !slices.Equal(got, want) {
		t.Fatalf("Builtins() = %q, want %q", got, want)
	}
	for _, name := range got {
		if !IsBuiltin(name) {
			t.Errorf("IsBuiltin(%q) = false", name)
		}
	}
}

// IsBuiltin is the config-time gate rejecting a typo'd #-ingest before it falls
// through to shell exec: only a registered "#"-prefixed name is a built-in.
func TestIsBuiltin(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"#feed", true},
		{"#nope", false},
		{"feed", false}, // must carry the leading '#'
	}
	for _, c := range cases {
		if got := IsBuiltin(c.name); got != c.want {
			t.Errorf("IsBuiltin(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}
