package doctor

import (
	"cmp"
	"maps"
	"slices"

	"drr/mod"
)

// The likely causes of check 4's fallbacks (spec §4's table, D176):
// the cause a reason most likely has, written so it reads as a question in the
// checkup ("blocked from the server? (HTTP 403 on 4 of 12 this week)"), and
// the next step for it.
const (
	causeBlocked   = "blocked from the server"
	causeGone      = "the page is gone, or the feed's links are wrong"
	causeDown      = "the site is slow or down"
	causeMarkup    = "the site changed its markup, so the selector needs updating"
	causeNoStory   = "the page holds no story readability can find (a video, a gallery, a page that needs JavaScript)"
	causeNotPage   = "the link is a file or media, not a page"
	causeNoLink    = "the feed's items carry no link"
	causeTruncated = "the page is longer than the step's maxbody, so the article may lack its end"

	nextBlocked   = "Reading it needs a route from another address, which is the operator's to set up outside drr."
	nextGone      = "Open a sample's link to tell which."
	nextDown      = "If it lasts, check that the site still answers."
	nextMarkup    = "Ask Claude to update the selector."
	nextNoStory   = "Ask Claude to try a selector, or to leave #readability out."
	nextNotPage   = "Nothing to fix if the feed links files: acknowledge it with ok=<feed>:excerpt."
	nextNoLink    = "Ask Claude to leave #readability out: there is no page to fetch."
	nextTruncated = "Ask Claude to raise the step's maxbody, tried with a live preview: a recording holds only the first maxbody bytes of such a page."
)

// FallbackCause is the likely cause of a fallback note of kind with reason,
// and the next step for it (spec §4): a cause for an excerpt's reason as
// #readability writes it (mod's readabilityReason) and for every truncated
// note. Both are "" for a reason or kind the table does not name (another
// status, "unreadable page", an #ai failure, …): the caller then names the
// reason itself.
func FallbackCause(kind, reason string) (cause, next string) {
	switch kind {
	case mod.NoteTruncated:
		return causeTruncated, nextTruncated
	case mod.NoteExcerpt:
	default:
		return "", ""
	}
	switch reason {
	case "not a web page":
		return causeNotPage, nextNotPage
	case "HTTP 403", "HTTP 429", "challenge page":
		return causeBlocked, nextBlocked
	case "HTTP 404", "HTTP 410":
		return causeGone, nextGone
	case "timeout", "network error":
		return causeDown, nextDown
	case "selector matched nothing":
		return causeMarkup, nextMarkup
	case "no article found":
		return causeNoStory, nextNoStory
	case "no link":
		return causeNoLink, nextNoLink
	}
	return "", ""
}

// CauseReasons is a fallback finding's reasons that share its Cause, most
// items first (ties by text), and how many items carry one of them: a row of
// spec §4's table covers several reasons (HTTP 404 and 410 are both the page
// gone; a timeout and a network error both the site down), and its count is
// every item of the row, not the top reason's alone (D176). With no
// cause it is the top Reason alone, and with no reason nothing.
func (f Finding) CauseReasons() (reasons []string, n int) {
	if f.Cause == "" {
		if f.Reason == "" {
			return nil, 0
		}
		return []string{f.Reason}, f.Reasons[f.Reason]
	}
	for r, c := range f.Reasons {
		if cause, _ := FallbackCause(f.Check, r); cause == f.Cause {
			reasons = append(reasons, r)
			n += c
		}
	}
	slices.SortFunc(reasons, func(a, b string) int {
		return cmp.Or(cmp.Compare(f.Reasons[b], f.Reasons[a]), cmp.Compare(a, b))
	})
	return reasons, n
}

// TopReason is the reason most items carry, ties broken by the reason's
// text; an empty reason is passed over while another is known, and "" means
// none is.
func TopReason(reasons map[string]int) string {
	keys := slices.DeleteFunc(slices.Collect(maps.Keys(reasons)), func(k string) bool { return k == "" })
	if len(keys) == 0 {
		return ""
	}
	return slices.MinFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(reasons[b], reasons[a]), cmp.Compare(a, b))
	})
}
