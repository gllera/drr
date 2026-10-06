package engine

import (
	"strconv"
	"testing"
)

func TestParseLaneAcceptsTheGrammar(t *testing.T) {
	for tok, want := range map[string]Lane{
		"all":                {Kind: LaneAll},
		"saved":              {Kind: LaneSaved},
		"search":             {Kind: LaneSearch},
		"f:0":                {Kind: LaneFeed, Feed: 0},
		"f:7":                {Kind: LaneFeed, Feed: 7},
		"f:65536":            {Kind: LaneFeed, Feed: 65536},
		"f:9007199254740991": {Kind: LaneFeed, Feed: MaxCursorID},
		"t:news":             {Kind: LaneTag, Name: "news"},
		"t:a:b c/ñ":          {Kind: LaneTag, Name: "a:b c/ñ"},
		"t:007":              {Kind: LaneTag, Name: "007"},
		"w:rust":             {Kind: LaneWatch, Name: "rust"},
		"w: spaced":          {Kind: LaneWatch, Name: " spaced"},
		"t:f:1":              {Kind: LaneTag, Name: "f:1"},
	} {
		got, err := ParseLane(tok)
		if err != nil || got != want {
			t.Errorf("ParseLane(%q) = %+v, %v; want %+v", tok, got, err, want)
			continue
		}
		if s := got.String(); s != tok {
			t.Errorf("ParseLane(%q).String() = %q (one lane, one token)", tok, s)
		}
	}
}

func TestParseLaneRefusesMalformedTokens(t *testing.T) {
	for _, tok := range []string{
		"", "f:", "f:-1", "f:x", "f:007", "f:00", "f:+7", "f:-0", "f: 7", "f:7 ", "f:1e3", "f:０",
		"f:9007199254740992", "f:9223372036854775807", "f:9223372036854775808", "t:", "w:", "x:1", "ALL", "All", "f", "t", "w", ":", "saved:", "all:", "SEARCH",
	} {
		if l, err := ParseLane(tok); err == nil {
			t.Errorf("ParseLane(%q) = %+v, want an error", tok, l)
		}
	}
}

func TestLaneOrdered(t *testing.T) {
	for k, want := range map[LaneKind]bool{
		LaneAll: true, LaneFeed: true, LaneTag: true, LaneWatch: true, LaneSaved: false, LaneSearch: false, 0: false,
	} {
		if got := (Lane{Kind: k}).Ordered(); got != want {
			t.Errorf("Lane{Kind: %d}.Ordered() = %v, want %v", k, got, want)
		}
	}
}

func TestParseID(t *testing.T) {
	for s, want := range map[string]int64{
		"0": 0, "1": 1, "42": 42, "9007199254740991": MaxCursorID,
	} {
		if got, err := ParseID(s); err != nil || got != want {
			t.Errorf("ParseID(%q) = %d, %v; want %d", s, got, err, want)
		}
	}
	for _, s := range []string{
		"", "-1", "-0", "+1", "007", "00", " 1", "1 ", "1.0", "0x10", "1e3", "x",
		"9007199254740992", "18446744073709551616", strconv.Itoa(1 << 62),
	} {
		if got, err := ParseID(s); err == nil {
			t.Errorf("ParseID(%q) = %d, want an error", s, got)
		}
	}
}
