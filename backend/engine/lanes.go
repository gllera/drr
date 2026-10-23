package engine

import (
	"fmt"
	"strconv"
	"strings"
)

// The read API's bounds (spec §4.1–§4.3, decision D57).
const (
	// MaxPageLimit is an ordered-lane page's largest limit (spec §4.1).
	MaxPageLimit = 100
	// NewerUnreadCap caps newer_unread (spec §4.2).
	NewerUnreadCap = 1000
	// SavedCap is how many saves the saved lane returns (spec §4.2).
	SavedCap = 1000
	// SearchMinRunes is the 3-letter rule, in code points of a folded word
	// (spec §4.3).
	SearchMinRunes = 3
	// MaxCursorID is the largest id a JavaScript client holds exactly
	// (2^53 − 1); ids and cursors lie in [0, MaxCursorID] (D57).
	MaxCursorID = 1<<53 - 1
)

// LaneKind is a lane token's kind (spec §4.2).
type LaneKind uint8

// The lane kinds. The zero value is no lane. LaneCategory comes last, so the
// kinds before it keep their values (D136).
const (
	LaneAll      LaneKind = iota + 1 // "all"
	LaneFeed                         // "f:<id>"
	LaneTag                          // "t:<tag>"
	LaneWatch                        // "w:<rule>"
	LaneSaved                        // "saved"
	LaneSearch                       // "search"
	LaneCategory                     // "c:<id>", "c:none"
)

// Lane is a parsed lane token.
type Lane struct {
	Kind     LaneKind
	Feed     int    // LaneFeed: the feed id
	Name     string // LaneTag: the tag; LaneWatch: the rule
	Category int64  // LaneCategory: the branch id, NoCategory for c:none
}

// ParseLane parses spec §4.2's token grammar. A token naming a feed, tag,
// rule or branch that does not exist is VALID (an empty lane, spec §4.2);
// only a malformed token is an error (the caller's 400): "", "f:", "f:-1",
// "f:x", "f:007", "f:+7", "t:", "w:", "c:", "c:-1", "c:NONE", "x:1", "ALL",
// an id above MaxCursorID. A feed or branch id is an id like any other (D57):
// canonical decimal, ^(0|[1-9][0-9]*)$, in [0, MaxCursorID], so one lane has
// exactly one token, one URL and one service-worker cache key; the sentinel
// "No category" is spelled c:none, never c:-1 (D136). A tag or
// rule is any non-empty text, matched exactly.
func ParseLane(tok string) (Lane, error) {
	switch tok {
	case "all":
		return Lane{Kind: LaneAll}, nil
	case "saved":
		return Lane{Kind: LaneSaved}, nil
	case "search":
		return Lane{Kind: LaneSearch}, nil
	}
	if kind, rest, ok := strings.Cut(tok, ":"); ok && rest != "" {
		switch kind {
		case "f":
			if id, err := parseCanonical(rest, MaxCursorID); err == nil {
				return Lane{Kind: LaneFeed, Feed: int(id)}, nil
			}
		case "t":
			return Lane{Kind: LaneTag, Name: rest}, nil
		case "w":
			return Lane{Kind: LaneWatch, Name: rest}, nil
		case "c":
			if rest == "none" {
				return Lane{Kind: LaneCategory, Category: NoCategory}, nil
			}
			if id, err := parseCanonical(rest, MaxCursorID); err == nil {
				return Lane{Kind: LaneCategory, Category: id}, nil
			}
		}
	}
	return Lane{}, fmt.Errorf("invalid lane token %q", tok)
}

// Ordered reports whether l is an ordered-lane token (all, f:, t:, w:, c:),
// which ListPage pages by id and a search may take as its scope, rather than
// the set lane saved or search, which pages its matches through SearchPage
// (D88).
func (l Lane) Ordered() bool {
	switch l.Kind {
	case LaneAll, LaneFeed, LaneTag, LaneWatch, LaneCategory:
		return true
	}
	return false
}

// String is l's token: ParseLane(l.String()) == l for every lane ParseLane
// returns.
func (l Lane) String() string {
	switch l.Kind {
	case LaneAll:
		return "all"
	case LaneFeed:
		return "f:" + strconv.Itoa(l.Feed)
	case LaneTag:
		return "t:" + l.Name
	case LaneWatch:
		return "w:" + l.Name
	case LaneCategory:
		if l.Category == NoCategory {
			return "c:none"
		}
		return "c:" + strconv.FormatInt(l.Category, 10)
	case LaneSaved:
		return "saved"
	case LaneSearch:
		return "search"
	}
	return fmt.Sprintf("lane(%d)", l.Kind)
}

// ParseID is D57's id grammar, shared by cursors and the article route:
// canonical decimal, ^(0|[1-9][0-9]*)$, in [0, MaxCursorID].
func ParseID(s string) (int64, error) {
	id, err := parseCanonical(s, MaxCursorID)
	if err != nil {
		return 0, fmt.Errorf("invalid id %q", s)
	}
	return id, nil
}

// parseCanonical parses a canonical decimal (no sign, no leading zero, ASCII
// digits only) no greater than limit.
func parseCanonical(s string, limit int64) (int64, error) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, fmt.Errorf("not canonical decimal: %q", s)
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("not canonical decimal: %q", s)
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if n > limit {
		return 0, fmt.Errorf("%d is above %d", n, limit)
	}
	return n, nil
}
