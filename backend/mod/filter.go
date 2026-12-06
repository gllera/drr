package mod

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// #filter — content-based item dropping.
//
// A pipeline step that deliberately DROPs items that match (or fail to match)
// user-configurable predicates. Dropped items are never written to the store,
// but their GUID keeps the window bit on its seen row (D92; the row is also
// stamped when the feed's pool is on) so they are not re-evaluated on
// subsequent fetches. A dropped item is NOT a pipeline error;
// processItem returns nil and sets i.Drop=true.
//
// Params (all optional; an item is dropped if it matches ANY active condition):
//
//	drop_title=/regex/[i]   — drop when title matches the regex (flag i = case-insensitive)
//	keep_title=/regex/[i]   — drop when title does NOT match the regex
//	drop_content=/regex/[i] — drop when content matches the regex
//	keep_content=/regex/[i] — drop when content does NOT match the regex
//	drop_link=/regex/[i]    — drop when the item's link matches the regex (D183)
//	keep_link=/regex/[i]    — drop when the item's link does NOT match the regex
//	min_words=N             — drop when the plain-text word count of content is below N
//	keep_lang=en,es         — drop when the item's language (i.Lang — stamped
//	                          by the always-on detection before the pipeline
//	                          runs, or declared by the ingest strategy or an
//	                          earlier mod) is set and NOT in the comma-separated
//	                          ISO 639-1 allowlist. No detection of its own.
//	                          Fail-open: an empty Lang (uncertain detection)
//	                          keeps the item.
//
// Regex syntax: /pattern/ or /pattern/i (the only supported flag is i).
// A malformed regex or unrecognised param is a hard configuration error.
//
// The link regexes see i.Link exactly as the ingest strategy produced it (a
// feed's own <link>, absolute or not; no resolution or normalisation). An item
// with an EMPTY link has nothing to match: drop_link keeps it, keep_link drops
// it (a link that is not there does not match, so a keep rule fails it).
//
// Quoting: the parameter split is quote-aware (compileStep, splitParamFields).
// Whitespace separates parameters except inside a double-quoted span, which
// keeps its spaces; the quotes themselves are removed. So a regex holding a
// LITERAL space is written with the value quoted, drop_title="/breaking news/",
// or with a whitespace metacharacter, drop_title=/breaking\s+news/ or
// drop_title=/breaking[ ]news/; unquoted, drop_title=/breaking news/ splits
// into two fields and is rejected as a malformed parameter.
//
// For the same reason a literal double quote cannot appear in a regex value: a
// balanced pair is removed, not refused (drop_title=/"best"/ is the regex
// /best/), and an unbalanced one is refused as "unterminated quote in
// parameters". Write the character as the regex escape \x22 instead, e.g.
// drop_title=/\x22best\x22/.
//
// #filter does not touch GUID, Published, Title, Content, or Link.

func init() {
	Register("filter", func(p Params) (Processor, error) {
		if err := p.only("drop_title", "keep_title", "drop_content", "keep_content", "drop_link", "keep_link", "min_words", "keep_lang"); err != nil {
			return nil, err
		}
		// Every present parameter is parsed here, once per Compile, before any
		// item exists (D125). It used to be parsed in the per-item step,
		// where a firing condition returned before a malformed LATER param was
		// looked at — `#filter keep_title=/x/ keep_lang=xx` validated clean
		// against an empty sentinel item, then the feed silently ingested
		// nothing, forever, each item dropped with a warning. A compiled step
		// cannot have that bug: it touches no string it has not compiled.
		var dropTitle, keepTitle, dropContent, keepContent, dropLink, keepLink *regexp.Regexp
		if err := assignRegexParams(p,
			regexSpec{"drop_title", &dropTitle},
			regexSpec{"keep_title", &keepTitle},
			regexSpec{"drop_content", &dropContent},
			regexSpec{"keep_content", &keepContent},
			regexSpec{"drop_link", &dropLink},
			regexSpec{"keep_link", &keepLink},
		); err != nil {
			return nil, err
		}
		minWords, err := p.NonNegInt("min_words", -1) // -1 = param absent
		if err != nil {
			return nil, err
		}
		var langs map[string]bool
		if v, ok := p["keep_lang"]; ok {
			if langs, err = parseKeepLangs("keep_lang", v); err != nil {
				return nil, err
			}
		}

		return func(_ context.Context, i *RawItem) error {
			// Any condition firing drops the item. keep_lang is fail-open on an
			// empty Lang; see langAllowed.
			switch {
			case dropTitle != nil && dropTitle.MatchString(i.Title):
			case keepTitle != nil && !keepTitle.MatchString(i.Title):
			case dropContent != nil && dropContent.MatchString(i.Content):
			case keepContent != nil && !keepContent.MatchString(i.Content):
			case dropLink != nil && dropLink.MatchString(i.Link):
			case keepLink != nil && !keepLink.MatchString(i.Link):
			case minWords >= 0 && !hasMinWords(i.Content, minWords):
			case langs != nil && !langAllowed(langs, i.Lang):
			default:
				return nil
			}
			i.Drop = true
			return nil
		}, nil
	})
}

// parseRegexParam parses a /pattern/ or /pattern/i value for the named param.
// It returns a compiled *regexp.Regexp. The only supported flag is i
// (case-insensitive); any other suffix character is rejected.
func parseRegexParam(key, val string) (*regexp.Regexp, error) {
	if !strings.HasPrefix(val, "/") {
		return nil, fmt.Errorf("parameter %s=%q: must have the form /pattern/ or /pattern/i", key, val)
	}
	// The pattern may itself contain slashes, so the closing one is the last.
	pattern, flags, ok := strings.CutLast(val[1:], "/")
	if !ok {
		return nil, fmt.Errorf("parameter %s=%q: missing closing '/'", key, val)
	}
	if pattern == "" {
		return nil, fmt.Errorf("parameter %s=%q: empty pattern matches everything; use a non-empty regex", key, val)
	}
	for _, f := range flags {
		if f != 'i' {
			return nil, fmt.Errorf("parameter %s=%q: unsupported regex flag %q (only 'i' is supported)", key, val, f)
		}
	}
	expr := pattern
	if strings.Contains(flags, "i") {
		expr = "(?i)" + pattern
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("parameter %s=%q: invalid regex: %w", key, val, err)
	}
	return re, nil
}

// hasMinWords reports whether s holds at least n whitespace-separated words.
// HTML tags and attributes count as plain text, which is acceptable for a
// rough word-count filter and avoids a dependency on an HTML parser here.
//
// It answers the predicate rather than the count because that is all either
// caller asks (#filter's min_words, and the watch predicate's) — and the count
// form allocated a []string header per word only to compare its length, on a
// path that runs per article per cycle, and per article PER WATCH RULE inside
// SyncWatch's locked phase.
func hasMinWords(s string, n int) bool {
	if n <= 0 {
		return true
	}
	for range strings.FieldsSeq(s) {
		n--
		if n == 0 {
			return true
		}
	}
	return false
}

// parseKeepLangs parses a comma-separated ISO 639-1 code list ("en,es") into
// a code set. Unknown codes, empty elements, and an empty list are hard
// configuration errors, matching the malformed-regex contract. Each code is
// folded through normalizeLang (so "EN", "en-US" and "en" are one entry) and
// validated against iso6391Codes (helper_lang.go) — the codes detection can
// produce. param is the parameter's name, so each caller's error names its own
// (D218 B4): keep_lang for #filter, lang for a watch rule.
func parseKeepLangs(param, val string) (map[string]bool, error) {
	set := map[string]bool{}
	for code := range strings.SplitSeq(val, ",") {
		code = normalizeLang(code)
		if code == "" {
			return nil, fmt.Errorf("parameter %s=%q: empty language code", param, val)
		}
		if !validLangCode(code) {
			return nil, fmt.Errorf("parameter %s=%q: unknown ISO 639-1 code %q", param, val, code)
		}
		// A macrolanguage admits every variety detection can report under it
		// (see langMacro); anything else stands for itself.
		if varieties := langMacro[code]; varieties != nil {
			for _, v := range varieties {
				set[v] = true
			}
			continue
		}
		set[code] = true
	}
	return set, nil
}

// langAllowed reports whether an item passes a keep_lang allowlist.
// Fail-open: an empty Lang (detection was uncertain) always passes — the
// failure mode is a stray foreign article surviving, never a wanted article
// silently lost. The item's Lang is normalized the same way the allowlist
// was, so a value DECLARED over the external-mod wire matches: an ingest
// strategy copying an RSS <language> verbatim emits "ES" or "es-ES", and
// comparing those raw against a lowercased bare-subtag set would drop every
// item in the feed — silently and permanently, since the GUID is already in
// the dedup boundary by then.
func langAllowed(set map[string]bool, lang string) bool {
	if lang == "" {
		return true
	}
	return set[normalizeLang(lang)]
}
