package mod

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Params are the key=value parameters parsed from a pipeline module token.
// In a pipe entry like "#readability timeout=30s maxbody=8MiB", the name is
// "#readability" and the Params are {"timeout": "30s", "maxbody": "8MiB"}.
// They let a single built-in be tuned per pipeline position without new tokens.
type Params map[string]string

// splitParamFields splits the post-name portion of a built-in token into
// key=value fields. Whitespace separates fields, but a double-quoted span
// keeps its whitespace literally and the quotes are dropped, so values that
// contain spaces (e.g. a browser User-Agent in `ua="Mozilla/5.0 (X11)"`) stay
// one field. An unterminated quote is a configuration error; there is no
// escape syntax for a literal '"' inside a quoted span.
//
// Whitespace is a Unicode space (unicode.IsSpace), so a no-break space
// separates fields too, and the scan goes by rune, decoded as TrimLeftFunc
// decodes it; an invalid byte is kept as it is. It once went by byte and read
// each byte as a rune: the continuation bytes 0x85 and 0xA0 (in à, Å, ą,
// Cyrillic Р, many CJK characters) read as U+0085 and U+00A0, both spaces, so
// a field was cut inside its character, and the next round, which starts on
// the orphan byte that TrimLeftFunc decodes as U+FFFD and keeps, split at 0
// forever. Decoded, a round's first rune is never a space, so each round
// consumes at least one rune.
func splitParamFields(s string) ([]string, error) {
	var fields []string
	rest := s
	for {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if rest == "" {
			return fields, nil
		}
		var b strings.Builder
		inQuote := false
		i := 0
		for i < len(rest) {
			r, w := utf8.DecodeRuneInString(rest[i:])
			if !inQuote && unicode.IsSpace(r) {
				break // field boundary
			}
			if r == '"' {
				inQuote = !inQuote
			} else {
				b.WriteString(rest[i : i+w])
			}
			i += w
		}
		if inQuote {
			return nil, fmt.Errorf("unterminated quote in parameters %q", s)
		}
		fields = append(fields, b.String())
		rest = rest[i:]
	}
}

// String returns the raw value for key, or def when key is absent. The value
// must be non-empty — quote it when it contains spaces (see splitParamFields).
func (p Params) String(key, def string) (string, error) {
	v, ok := p[key]
	if !ok {
		return def, nil
	}
	if v == "" {
		return "", fmt.Errorf("parameter %s must not be empty", key)
	}
	return v, nil
}

// parseParams turns the post-name portion of a built-in token into a Params
// map: a quote-aware split (splitParamFields), then each field as key=value. A
// bare token (no '='), an empty key, or a repeated key is a configuration error
// reported to the caller (no silent drops); an empty remainder is a nil map.
func parseParams(s string) (Params, error) {
	fields, err := splitParamFields(s)
	if err != nil || len(fields) == 0 {
		return nil, err
	}
	p := make(Params, len(fields))
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if k == "" || !ok {
			return nil, fmt.Errorf("malformed parameter %q, want key=value", f)
		}
		if _, dup := p[k]; dup {
			return nil, fmt.Errorf("duplicate parameter %q", k)
		}
		p[k] = v
	}
	return p, nil
}

// only reports an error if Params holds any key outside allowed. Built-ins call
// it so a typo (e.g. "timout=30s") fails loudly instead of being silently
// ignored, which would otherwise look like the parameter had no effect.
func (p Params) only(allowed ...string) error {
	for k := range p {
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("unknown parameter %q", k)
		}
	}
	return nil
}

// NonNegInt returns the parsed integer for key, or def when key is absent. The
// value must be a non-negative integer. The typed sibling of Duration/Bytes,
// added because #filter's min_words and the watch predicate's were parsing and
// rejecting it two ways — the one condition where the two shared vocabularies
// literally disagreed on their own error text.
func (p Params) NonNegInt(key string, def int) (int, error) {
	v, ok := p[key]
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("parameter %s=%q: must be a non-negative integer", key, v)
	}
	return n, nil
}

// regexSpec binds one regex-valued parameter name to where its compiled form
// goes.
type regexSpec struct {
	key string
	dst **regexp.Regexp
}

// assignRegexParams compiles each PRESENT regex parameter into its target,
// leaving absent ones nil. #filter and ParseMatch share the dispatch table
// shape, so a new regex axis is one entry, not one entry in each of two loops.
func assignRegexParams(p Params, specs ...regexSpec) error {
	for _, s := range specs {
		v, ok := p[s.key]
		if !ok {
			continue
		}
		re, err := parseRegexParam(s.key, v)
		if err != nil {
			return err
		}
		*s.dst = re
	}
	return nil
}

// Duration returns the parsed duration for key, or def when key is absent.
// The value uses Go duration syntax (e.g. "30s", "1m30s") and must be positive.
func (p Params) Duration(key string, def time.Duration) (time.Duration, error) {
	v, ok := p[key]
	if !ok {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("parameter %s=%q: %w", key, v, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("parameter %s=%q must be positive", key, v)
	}
	return d, nil
}

// Bytes returns the parsed byte size for key, or def when key is absent.
// The value is an integer with an optional unit suffix: decimal KB/MB/GB
// (1000-based) or binary KiB/MiB/GiB (1024-based); a bare number or B is bytes.
func (p Params) Bytes(key string, def int64) (int64, error) {
	v, ok := p[key]
	if !ok {
		return def, nil
	}
	n, err := parseBytes(v)
	if err != nil {
		return 0, fmt.Errorf("parameter %s=%q: %w", key, v, err)
	}
	if n <= 0 {
		return 0, fmt.Errorf("parameter %s=%q must be positive", key, v)
	}
	return n, nil
}

// byteUnits maps a (lower-cased) size suffix to its multiplier.
var byteUnits = map[string]int64{
	"": 1, "b": 1,
	"kb": 1e3, "mb": 1e6, "gb": 1e9,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30,
}

// parseBytes parses "16", "16B", "8MiB", "500kb" into a byte count. It guards
// against multiplier overflow so an absurd size is rejected, not silently wrapped.
func parseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	num, unit := s[:i], strings.TrimSpace(s[i:])
	if num == "" {
		return 0, fmt.Errorf("missing number in %q", s)
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number in %q: %w", s, err)
	}
	mult, ok := byteUnits[strings.ToLower(unit)]
	if !ok {
		return 0, fmt.Errorf("unknown size unit %q", unit)
	}
	if n != 0 && n > math.MaxInt64/mult {
		return 0, fmt.Errorf("size %q overflows", s)
	}
	return n * mult, nil
}

// StepName is a pipe token's first whitespace-separated word, the step's
// name: a built-in's ("#sanitize") or an external command's program; "" for a
// blank token.
func StepName(token string) string {
	name := strings.TrimLeftFunc(token, unicode.IsSpace)
	if end := strings.IndexFunc(name, unicode.IsSpace); end >= 0 {
		name = name[:end]
	}
	return name
}

// ParseStep reads a pipe token as compileStep does: the first whitespace word
// is the name, the rest its key=value parameters (D140).
func ParseStep(token string) (name string, p Params, err error) {
	trimmed := strings.TrimSpace(token)
	name = StepName(trimmed)
	p, err = parseParams(trimmed[len(name):])
	return name, p, err
}
