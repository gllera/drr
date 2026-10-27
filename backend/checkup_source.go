package main

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"drr/ingest"
)

// The #checkup feed's source side (D175): its URL parameters, its due
// time and its validation, shaped like the #digest feed's (digest_source.go).
// The registry matches an ingest name exactly, so "#checkup" takes no
// arguments: they ride in the feed's URL,
//
//	checkup:[?day=mon…sun][&at=HH:MM][&ok=<feed id or tag>:<check>[,…]]
//
// with the defaults day=mon and at=07:00, both UTC. An ok item acknowledges a
// finding of the feed-doctor checks: its subject is a feed id (all digits,
// D162's rule) or a tag, and the checkup lists the finding as acknowledged
// instead of raising it again.

const (
	checkupScheme    = "checkup"
	checkupDefaultAt = "07:00"
	// checkupMaxOK caps the ok list.
	checkupMaxOK = 256
)

// checkupChecks are the checks an ok item may name.
var checkupChecks = []string{
	"thin", "repeated", "duplicates", "coverage", "failing", "quiet",
	"excerpt", "truncated", "ai-failed", "strip-held", "selfhost-kept", "stripped",
}

// checkupDays maps the URL's day names to weekdays.
var checkupDays = map[string]time.Weekday{
	"mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday,
	"fri": time.Friday, "sat": time.Saturday, "sun": time.Sunday,
}

// checkupAck is one acknowledged finding of a #checkup feed's ok list: a feed
// id (IsFeed) or a tag, and the check it silences (D173).
type checkupAck struct {
	FeedID int
	IsFeed bool
	Tag    string
	Check  string
}

// covers reports whether the acknowledgement silences check on feed f: the
// same check, and the feed's id or the tag it carries.
func (a checkupAck) covers(f *Feed, check string) bool {
	if a.Check != check {
		return false
	}
	if a.IsFeed {
		return a.FeedID == f.id
	}
	return a.Tag != "" && a.Tag == f.Tag
}

// checkupParams is a checkup feed's parsed URL.
type checkupParams struct {
	Day       time.Weekday // in UTC
	Hour, Min int          // at, in UTC
	OK        []checkupAck
}

// isCheckupURL reports whether raw is shaped like a checkup feed's URL.
func isCheckupURL(raw string) bool { return strings.HasPrefix(raw, checkupScheme+":") }

// parseCheckupURL reads and validates a checkup feed's URL.
func parseCheckupURL(raw string) (checkupParams, error) {
	p := checkupParams{Day: time.Monday}
	if !isCheckupURL(raw) {
		return p, fmt.Errorf("checkup url %q: must start with %q", raw, checkupScheme+":")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host != "" || u.Opaque != "" {
		return p, fmt.Errorf("checkup url %q: want checkup:[?day=mon&at=07:00&ok=<feed id or tag>:<check>,…]", raw)
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return p, fmt.Errorf("checkup url %q: query: %w", raw, err)
	}
	at := checkupDefaultAt
	for _, key := range slices.Sorted(maps.Keys(q)) { // sorted: a URL with several faults gives one error
		vals := q[key]
		if len(vals) != 1 {
			return p, fmt.Errorf("checkup url: %s is given %d times", key, len(vals))
		}
		v := vals[0]
		switch key {
		case "day":
			d, ok := checkupDays[v]
			if !ok {
				return p, fmt.Errorf("checkup url: day %q: want one of mon, tue, wed, thu, fri, sat, sun", v)
			}
			p.Day = d
		case "at":
			at = v
		case "ok":
			if p.OK, err = parseCheckupOK(v); err != nil {
				return p, err
			}
		default:
			return p, fmt.Errorf("checkup url: unknown key %q (only day, at and ok; day and at are UTC)", key)
		}
	}
	if len(at) != 5 || at[2] != ':' || strings.Trim(at[:2]+at[3:], "0123456789") != "" {
		return p, fmt.Errorf("checkup url: at %q: want HH:MM", at)
	}
	p.Hour, _ = strconv.Atoi(at[:2])
	p.Min, _ = strconv.Atoi(at[3:])
	if p.Hour > 23 || p.Min > 59 {
		return p, fmt.Errorf("checkup url: at %q: want HH:MM between 00:00 and 23:59", at)
	}
	return p, nil
}

// parseCheckupOK reads an ok list: <feed id or tag>:<check>, comma separated.
// An all-digit subject is a feed id written as itself (no leading zero), any
// other a tag (D162's rule).
func parseCheckupOK(list string) ([]checkupAck, error) {
	var out []checkupAck
	for item := range strings.SplitSeq(list, ",") {
		subject, check, ok := strings.Cut(item, ":")
		switch {
		case item == "":
			return nil, fmt.Errorf("checkup url: ok %q has an empty item", list)
		case !ok || subject == "":
			return nil, fmt.Errorf("checkup url: ok item %q: want <feed id or tag>:<check>", item)
		case !slices.Contains(checkupChecks, check):
			return nil, fmt.Errorf("checkup url: ok item %q: unknown check %q (one of %s)", item, check, strings.Join(checkupChecks, ", "))
		}
		a := checkupAck{Check: check}
		if strings.Trim(subject, "0123456789") == "" {
			id, err := strconv.Atoi(subject)
			if err != nil || strconv.Itoa(id) != subject {
				return nil, fmt.Errorf("checkup url: %q is not a feed id (no leading zero)", subject)
			}
			a.FeedID, a.IsFeed = id, true
		} else {
			if err := validateTag(subject); err != nil {
				return nil, fmt.Errorf("checkup url: %w", err)
			}
			a.Tag = subject
		}
		if len(out) == checkupMaxOK {
			return nil, fmt.Errorf("checkup url: more than %d ok items", checkupMaxOK)
		}
		out = append(out, a)
	}
	return out, nil
}

// checkupDue is the latest Day at Hour:Min UTC at or before now.
func checkupDue(p checkupParams, now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	due := time.Date(y, m, d, p.Hour, p.Min, 0, 0, time.UTC)
	due = due.AddDate(0, 0, -((int(due.Weekday())-int(p.Day))+7)%7)
	if due.After(now) {
		due = due.AddDate(0, 0, -7)
	}
	return due
}

// checkupNextDue is the instant after due: a week on.
func checkupNextDue(_ checkupParams, due time.Time) time.Time { return due.AddDate(0, 0, 7) }

// checkupCheckpointName is the checkpoint a checkup feed moves, as
// digestCheckpointName is a digest feed's.
func checkupCheckpointName(feedID int) string { return fmt.Sprintf("checkup-%d", feedID) }

// validateCheckupFeed is the checkup half of normalizeFeed: a #checkup feed
// needs a valid checkup: URL and no Summarize, and no other feed may hold a
// checkup: URL.
func validateCheckupFeed(ch *Feed, refs pipeRefs) error {
	if ch.effective(refs.recipes).Ingest != ingest.Checkup {
		if isCheckupURL(ch.URL) {
			return fmt.Errorf("url %q is a checkup feed's: its ingest must be %q", ch.URL, ingest.Checkup)
		}
		return nil
	}
	if ch.Summarize {
		return fmt.Errorf("checkup feed: summarize is not allowed: its articles are the checkup's own editions")
	}
	_, err := parseCheckupURL(ch.URL)
	return err
}

// checkupAcks reads the acknowledgements of every checkup feed: the joined ok
// lists of the feeds whose effective ingest is #checkup, in feed id order. It
// reads inside the caller's open session. A feed whose URL does not parse adds
// nothing (the write path refuses one).
func checkupAcks(ctx context.Context, db *DB) ([]checkupAck, error) {
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return nil, err
	}
	var acks []checkupAck
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		f := feeds[id]
		if f.effective(recipes).Ingest != ingest.Checkup {
			continue
		}
		if p, err := parseCheckupURL(f.URL); err == nil {
			acks = append(acks, p.OK...)
		}
	}
	return acks, nil
}
