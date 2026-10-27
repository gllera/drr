package main

import (
	"fmt"
	"strings"
	"testing"
)

// D176: the line diff a replay and the feed doctor's step view show.

func TestLineDiff(t *testing.T) {
	if d := lineDiff("a", "b", "x\ny\n", "x\ny\n"); d != "" {
		t.Errorf("equal texts: %q", d)
	}
	// A trailing line break is no line: no hunk, so no header alone.
	if d := lineDiff("a", "b", "x\ny\n", "x\ny"); d != "" {
		t.Errorf("texts that differ by a trailing line break: %q", d)
	}
	if d, want := lineDiff("a", "b", "x\ny\nz\n", "x\nY\nz\n"), "--- a\n+++ b\n@@ -1,3 +1,3 @@\n x\n-y\n+Y\n z\n"; d != want {
		t.Errorf("one change:\n%s\nwant:\n%s", d, want)
	}
	var a, b []string
	for n := 1; n <= 20; n++ {
		a = append(a, fmt.Sprint(n))
		b = append(b, fmt.Sprint(n))
	}
	b[1], b[17] = "two", "eighteen"
	want := "--- a\n+++ b\n@@ -1,5 +1,5 @@\n 1\n-2\n+two\n 3\n 4\n 5\n@@ -15,6 +15,6 @@\n 15\n 16\n 17\n-18\n+eighteen\n 19\n 20\n"
	if d := lineDiff("a", "b", strings.Join(a, "\n"), strings.Join(b, "\n")); d != want {
		t.Errorf("two hunks:\n%s\nwant:\n%s", d, want)
	}
	// Changes three lines apart share one hunk.
	b[1], b[17], b[5] = "two", "18", "six"
	want = "--- a\n+++ b\n@@ -1,9 +1,9 @@\n 1\n-2\n+two\n 3\n 4\n 5\n-6\n+six\n 7\n 8\n 9\n"
	if d := lineDiff("a", "b", strings.Join(a, "\n"), strings.Join(b, "\n")); d != want {
		t.Errorf("one merged hunk:\n%s\nwant:\n%s", d, want)
	}
	if d, want := lineDiff("a", "b", "", "new\n"), "--- a\n+++ b\n@@ -0,0 +1 @@\n+new\n"; d != want {
		t.Errorf("from nothing:\n%s\nwant:\n%s", d, want)
	}
}

// A text cut at a budget is compared only up to the shorter cut text's last
// whole line, and the diff says so: a cut tail is no change.
func TestTextDiffCut(t *testing.T) {
	for _, tc := range []struct {
		name       string
		a, b       string
		aCut, bCut bool
		want       string
	}{
		{"uncut", "x\ny\n", "x\nY\n", false, false, "--- a\n+++ b\n@@ -1,2 +1,2 @@\n x\n-y\n+Y\n"},
		// a was cut mid-line at 6 bytes: b's longer tail and a's partial
		// line are not compared.
		{"one side cut", "x\ny\nzz", "x\nY\nzzzz\nmore\n", true, false,
			"--- a\n+++ b\n@@ -1,2 +1,2 @@\n x\n-y\n+Y\n… (text cut at 6 bytes)\n"},
		{"the other side cut", "x\nY\nzzzz\nmore\n", "x\ny\nzz", false, true,
			"--- a\n+++ b\n@@ -1,2 +1,2 @@\n x\n-Y\n+y\n… (text cut at 6 bytes)\n"},
		// Both cut at different points of the same text: no change.
		{"both cut, same head", "x\ny\nzzz", "x\ny\nz", true, true, ""},
		{"cut, the rest the same", "x\ny\nab", "x\ny\nabcdef\n", true, false, ""},
	} {
		if d := textDiff("a", "b", tc.a, tc.b, tc.aCut, tc.bCut); d != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, d, tc.want)
		}
	}
}
