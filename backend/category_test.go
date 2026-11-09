package main

import (
	"errors"
	"strings"
	"testing"

	"drr/engine"
)

// D189: the profile is at most 2,000 code points after trimming;
// a blank one is a clear, not an error.
func TestProfileValidation(t *testing.T) {
	long := strings.Repeat("é", 2000)
	if got, err := validateProfile("  " + long + "  "); err != nil || got != long {
		t.Fatalf("2000 code points: %d chars, %v", len([]rune(got)), err)
	}
	_, err := validateProfile(long + "x")
	if err == nil || !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "profile is over 2000 characters") {
		t.Fatalf("2001 code points: %v, want a refusal", err)
	}
	if got, err := validateProfile("   \n "); err != nil || got != "" {
		t.Fatalf("blank = %q, %v; want a clear", got, err)
	}
}

func TestParseTierArg(t *testing.T) {
	for in, want := range map[string]int{"skip": 0, "maybe": 1, "read": 2, "must": 3, "none": engine.NoTier} {
		if got, err := parseTierArg(in); err != nil || got != want {
			t.Errorf("parseTierArg(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"urgent", "", "3", "MUST"} {
		if _, err := parseTierArg(in); err == nil || !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "tier must be skip, maybe, read, must or none") {
			t.Errorf("parseTierArg(%q) = %v, want a refusal", in, err)
		}
	}
}
