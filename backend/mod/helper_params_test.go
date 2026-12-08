package mod

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestParseParams(t *testing.T) {
	p, err := parseParams("timeout=30s maxbody=8MiB")
	if err != nil {
		t.Fatalf("parseParams: %v", err)
	}
	if p["timeout"] != "30s" || p["maxbody"] != "8MiB" {
		t.Errorf("unexpected params: %v", p)
	}

	// Empty input yields a nil map, not an error.
	if got, err := parseParams(""); err != nil || got != nil {
		t.Errorf(`parseParams("") = %v, %v; want nil, nil`, got, err)
	}

	for _, bad := range []string{
		"=value",  // empty key
		"verbose", // bare token (no '='); key=value is required
		"k=v k=w", // duplicate key
	} {
		if _, err := parseParams(bad); err == nil {
			t.Errorf("parseParams(%q) expected error", bad)
		}
	}
}

func TestSplitParamFields(t *testing.T) {
	// Plain fields split on whitespace, as before quoting existed.
	got, err := splitParamFields("timeout=30s maxbody=8MiB")
	if err != nil {
		t.Fatalf("splitParamFields: %v", err)
	}
	if len(got) != 2 || got[0] != "timeout=30s" || got[1] != "maxbody=8MiB" {
		t.Errorf("plain fields: got %q", got)
	}

	// A double-quoted span keeps its spaces and drops the quotes, so a value
	// with spaces (a User-Agent) survives as one field.
	got, err = splitParamFields(`ua="Mozilla/5.0 (X11; Linux) Chrome" timeout=30s`)
	if err != nil {
		t.Fatalf("splitParamFields quoted: %v", err)
	}
	if len(got) != 2 || got[0] != "ua=Mozilla/5.0 (X11; Linux) Chrome" || got[1] != "timeout=30s" {
		t.Errorf("quoted value: got %q", got)
	}

	// Quote toggling mid-field: paired quotes anywhere glue the span together.
	got, err = splitParamFields(`k=a"b c"d`)
	if err != nil {
		t.Fatalf("splitParamFields mid-field: %v", err)
	}
	if len(got) != 1 || got[0] != "k=ab cd" {
		t.Errorf("mid-field quotes: got %q", got)
	}

	// Empty and whitespace-only input yield no fields.
	for _, in := range []string{"", "   ", "\t"} {
		if got, err := splitParamFields(in); err != nil || got != nil {
			t.Errorf("splitParamFields(%q) = %q, %v; want nil, nil", in, got, err)
		}
	}

	// An unterminated quote is a configuration error, not a silent guess.
	if _, err := splitParamFields(`ua="Mozilla/5.0`); err == nil {
		t.Errorf("unterminated quote should error")
	}
}

// splitWithin runs splitParamFields under a watchdog. The byte-wise scan it
// replaced looped forever on some non-ASCII input, appending an empty field
// each turn (about 1 GB a second), so a hang panics, which ends the test
// binary at once, instead of leaving a goroutine allocating while the other
// tests run.
func splitWithin(s string) ([]string, error) {
	type result struct {
		fields []string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		fields, err := splitParamFields(s)
		done <- result{fields, err}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.fields, r.err
	case <-timer.C:
		panic(fmt.Sprintf("splitParamFields(%q) did not return within 5s", s))
	}
}

// A character whose UTF-8 holds the byte 0x85 or 0xA0 hung the split, which
// read each byte as a rune: those bytes read as U+0085 and U+00A0, spaces.
// Every pipe token, watch rule and the configuration editor's live check went
// through it. Scanned by rune, each such character stays whole, and a Unicode
// space separates fields as an ASCII one does.
func TestSplitParamFieldsNonASCII(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"k=à", []string{"k=à"}},                                            // C3 A0
		{"k=Å", []string{"k=Å"}},                                            // C3 85
		{"k=ą x=y", []string{"k=ą", "x=y"}},                                 // C4 85
		{"k=Р", []string{"k=Р"}},                                            // Cyrillic, D0 A0
		{"k=х", []string{"k=х"}},                                            // Cyrillic, D1 85
		{"k=者", []string{"k=者"}},                                            // E8 80 85
		{"title=déjà\u00a0lang=fr", []string{"title=déjà", "lang=fr"}},      // a no-break space separates
		{"a\u0085b", []string{"a", "b"}},                                    // so does U+0085, C2 85
		{"\u00a0\u3000k=v\u2003", []string{"k=v"}},                          // leading and trailing Unicode spaces
		{"ua=\"déjà vu\u00a0à\" k=Å", []string{"ua=déjà vu\u00a0à", "k=Å"}}, // a quoted span keeps them
		{"k=\xa0 x=\x85", []string{"k=\xa0", "x=\x85"}},                     // a lone invalid byte is kept
		{"\xa0", []string{"\xa0"}},
	} {
		got, err := splitWithin(tc.in)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("splitParamFields(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}

	// The public entries reach it: a watch rule and a pipe step whose
	// parameter holds such a character compile.
	done := make(chan error, 1)
	go func() {
		m, err := ParseMatch("title=/déjà/i lang=fr")
		if err == nil && !m.title.MatchString("DÉJÀ vu") {
			err = fmt.Errorf("the rule does not match its own text")
		}
		if err == nil {
			_, err = Compile([]string{"#filter drop_title=/Wochenrückblick|à/"})
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		panic("ParseMatch or Compile did not return within 5s")
	}
}

// FuzzSplitParamFields checks that the split always returns, cuts no field
// inside a character, and agrees with strings.Fields when no quote is in play
// (both split on unicode.IsSpace over decoded runes, an invalid byte being
// U+FFFD, not a space). Its first seeds are the inputs that hung the byte-wise
// scan.
func FuzzSplitParamFields(f *testing.F) {
	for _, s := range []string{
		"k=à", "k=Å", "k=ą", "a\u00a0b", "k=Р", "k=х", "k=者", "a\u0085b", "\xa0", "k=\x85 x",
		"timeout=30s maxbody=8MiB", `ua="Mozilla/5.0 (X11; Linux) Chrome" timeout=30s`,
		`k=a"b c"d`, `ua="Mozilla/5.0`, "", "   ",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fields, err := splitWithin(s)
		// An odd count of quotes leaves the last span open; '"' is ASCII, so
		// it is never a byte of a longer character.
		if odd := strings.Count(s, `"`)%2 == 1; (err != nil) != odd {
			t.Fatalf("splitParamFields(%q): err %v with %d quotes", s, err, strings.Count(s, `"`))
		}
		if err != nil {
			return
		}
		if !strings.Contains(s, `"`) && !slices.Equal(fields, strings.Fields(s)) {
			t.Fatalf("splitParamFields(%q) = %q; strings.Fields gives %q", s, fields, strings.Fields(s))
		}
		total := 0
		for _, f := range fields {
			if utf8.ValidString(s) && !utf8.ValidString(f) {
				t.Fatalf("splitParamFields(%q): field %q is cut inside a character", s, f)
			}
			if strings.Contains(f, `"`) {
				t.Fatalf("splitParamFields(%q): field %q keeps a quote", s, f)
			}
			total += len(f)
		}
		if len(fields) > len(s) || total > len(s) {
			t.Fatalf("splitParamFields(%q): %d fields of %d bytes from %d bytes", s, len(fields), total, len(s))
		}
	})
}

func TestParamsString(t *testing.T) {
	const def = "default-agent"

	// Absent → default.
	if s, err := Params(nil).String("ua", def); err != nil || s != def {
		t.Errorf("absent: got %q, %v; want %q, nil", s, err, def)
	}
	// Present → verbatim value.
	if s, err := (Params{"ua": "Custom Agent/2.0"}).String("ua", def); err != nil || s != "Custom Agent/2.0" {
		t.Errorf("present: got %q, %v", s, err)
	}
	// Explicitly empty is a configuration error (an empty UA is never intended).
	if _, err := (Params{"ua": ""}).String("ua", def); err == nil {
		t.Errorf("empty value should error")
	}
}

func TestParamsOnly(t *testing.T) {
	if err := Params(nil).only("a", "b"); err != nil {
		t.Errorf("nil params should pass only(): %v", err)
	}
	if err := (Params{"timeout": "1s"}).only("timeout", "maxbody"); err != nil {
		t.Errorf("allowed key rejected: %v", err)
	}
	if err := (Params{"nope": "1"}).only("timeout"); err == nil {
		t.Errorf("unknown key should be rejected")
	}
}

func TestParamsDuration(t *testing.T) {
	def := 20 * time.Second

	// Absent → default.
	if d, err := Params(nil).Duration("timeout", def); err != nil || d != def {
		t.Errorf("absent: got %v, %v; want %v, nil", d, err, def)
	}
	// Present and valid.
	if d, err := (Params{"timeout": "45s"}).Duration("timeout", def); err != nil || d != 45*time.Second {
		t.Errorf("valid: got %v, %v", d, err)
	}
	// Invalid syntax and non-positive both error.
	for _, v := range []string{"abc", "0s", "-5s"} {
		if _, err := (Params{"timeout": v}).Duration("timeout", def); err == nil {
			t.Errorf("Duration(%q) expected error", v)
		}
	}
}

func TestParamsBytes(t *testing.T) {
	const def int64 = 8 << 20

	if n, err := Params(nil).Bytes("maxbody", def); err != nil || n != def {
		t.Errorf("absent: got %v, %v; want %v, nil", n, err, def)
	}
	if n, err := (Params{"maxbody": "16MiB"}).Bytes("maxbody", def); err != nil || n != 16<<20 {
		t.Errorf("valid: got %v, %v", n, err)
	}
	for _, v := range []string{"0", "-1", "12xb"} {
		if _, err := (Params{"maxbody": v}).Bytes("maxbody", def); err == nil {
			t.Errorf("Bytes(%q) expected error", v)
		}
	}
}

func TestParseBytes(t *testing.T) {
	ok := map[string]int64{
		"16":    16,
		"16B":   16,
		"512b":  512,
		"8MiB":  8 << 20,
		"1KiB":  1 << 10,
		"1GiB":  1 << 30,
		"8MB":   8_000_000,
		"500kb": 500_000,
		"2gb":   2_000_000_000,
	}
	for in, want := range ok {
		got, err := parseBytes(in)
		if err != nil {
			t.Errorf("parseBytes(%q): unexpected error %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("parseBytes(%q) = %d, want %d", in, got, want)
		}
	}

	bad := []string{"", "abc", "MiB", "16XB", "12 34", "9999999999GiB", "99999999999999999999"}
	for _, in := range bad {
		if _, err := parseBytes(in); err == nil {
			t.Errorf("parseBytes(%q) expected error", in)
		}
	}
}
