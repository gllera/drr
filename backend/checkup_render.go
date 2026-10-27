package main

import (
	"bytes"
	"cmp"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"drr/doctor"
	"drr/mod"
)

// The checkup edition's HTML (D175): plain markup through the feed's
// own pipe, written by a template. Article titles and feed names are escaped
// by html/template; a sample links `./#<id>`, which the reader opens in place.

type checkupItem struct {
	Feed    string
	Text    string
	Samples []checkupSample
	More    string // "and 2 more blocks", empty for none
	Step    string
}

type checkupView struct {
	Content   []checkupItem
	Failing   []string
	Quiet     []string
	StillOpen []string
	Acked     string
	Traces    string
	Next      string
	Fine      bool
}

var checkupTmpl = template.Must(template.New("checkup").Parse(`<p>What needs you this week, written by drr from the store.</p>
{{if .Fine}}<p>All feeds look fine.</p>
{{end}}{{if .Content}}<h2>Content</h2>
<ul>
{{range .Content}}<li><strong>{{.Feed}}</strong>: {{.Text}}{{if .Samples}} Sample: {{range $i, $s := .Samples}}{{if $i}}, {{end}}<a href="./#{{$s.ID}}">{{if $s.Title}}{{$s.Title}}{{else}}article {{$s.ID}}{{end}}</a>{{end}}.{{end}}{{if .More}} {{.More}}.{{end}} {{.Step}}</li>
{{end}}</ul>
{{end}}{{if .Failing}}<h2>Failing or stale</h2>
<ul>
{{range .Failing}}<li>{{.}}</li>
{{end}}</ul>
{{end}}{{if .Quiet}}<h2>Quiet</h2>
<ul>
{{range .Quiet}}<li>{{.}}</li>
{{end}}</ul>
{{end}}{{if .StillOpen}}<h2>Still open</h2>
<ul>
{{range .StillOpen}}<li>{{.}}</li>
{{end}}</ul>
{{end}}<p>{{if .Acked}}Not shown, acknowledged: {{.Acked}}. {{end}}{{if .Traces}}{{.Traces}} {{end}}Next checkup: {{.Next}}.</p>
`))

// renderCheckup is the edition's HTML.
func renderCheckup(r checkupReport) (string, error) {
	v := checkupView{
		Next: r.Next.UTC().Format("Monday 2 January"),
		Fine: len(r.Content)+len(r.Failing)+len(r.Quiet)+len(r.StillOpen)+len(r.Waiting) == 0 && r.TracesNote == "",
	}
	for _, c := range r.Content {
		text, step := checkupFinding(c.F, c.Feed.Title)
		it := checkupItem{Feed: c.Feed.Title, Text: text, Samples: c.Samples, Step: step}
		switch c.More {
		case 0:
		case 1:
			it.More = "and 1 more block"
		default:
			it.More = fmt.Sprintf("and %d more blocks", c.More)
		}
		v.Content = append(v.Content, it)
	}
	for _, g := range r.Failing {
		v.Failing = append(v.Failing, checkupGroupLine(g))
	}
	for _, q := range r.Quiet {
		v.Quiet = append(v.Quiet, fmt.Sprintf("%s: nothing new for %d days.", q.Feed, q.Days))
	}
	v.StillOpen = slices.Clone(r.StillOpen)
	for _, w := range r.Waiting {
		v.StillOpen = append(v.StillOpen, fmt.Sprintf("%s: changed %s, waiting for new articles.", w.Feed, checkupDay(time.Unix(w.Since, 0))))
	}
	v.Acked = strings.Join(r.Acked, "; ")
	switch {
	case r.TracesNote != "":
		v.Traces = r.TracesNote
	case r.TracesSince != 0 && r.Date.Unix()-r.TracesSince < recordingDays*86400:
		v.Traces = "Fallbacks checked since " + checkupDay(time.Unix(r.TracesSince, 0)) + "."
	case r.TracesSince != 0:
		// Recordings are kept 30 days but the checks read the last 7: an old
		// oldest recording is the steady state, and still a checked one.
		v.Traces = fmt.Sprintf("Fallbacks checked over the last %d days.", recordingDays)
	}
	var b bytes.Buffer
	if err := checkupTmpl.Execute(&b, v); err != nil {
		return "", fmt.Errorf("checkup: render: %w", err)
	}
	return b.String(), nil
}

// checkupFinding is one finding as a sentence and its next step.
func checkupFinding(f doctor.Finding, feed string) (text, step string) {
	ask := "Ask Claude to fix " + feed + "."
	switch f.Check {
	case "thin":
		return fmt.Sprintf("articles are short: the last %d have %d words (median).", f.Of, f.MedianWords), ask
	case "repeated":
		where := ""
		if f.Where != "" {
			where = ", at the " + f.Where
		}
		return fmt.Sprintf("the same block shows in %d of the last %d%s: “%s”.", f.Count, f.Of, where, f.Block), ask
	case "duplicates":
		return fmt.Sprintf("%d articles in the last %d days share a title.", f.Count, doctor.DuplicateDays), "Turn on dedup by title."
	}
	if f.Check == "stripped" {
		// Its Text ends in a period; the removed text follows it.
		return f.Text + " «" + f.Block + "»", "Ask Claude to review " + feed + "'s #strip rule."
	}
	if f.Check == "coverage" {
		text = f.Text + "."
		if f.Block != "" {
			text += " The worst one lacks: “" + f.Block + "”."
		}
		return text, ask
	}
	return f.Text + ".", fallbackStep(f, ask)
}

// fallbackStep is a fallback finding's next step (spec §6): its top reason's
// likely cause asked, with this week's numbers, then what to do: "Blocked from
// the server? (HTTP 403 on 4 of 12 this week) Reading it needs a route …". The
// numbers are the cause's whole row ("HTTP 404 or HTTP 410 on 4 of 12",
// CauseReasons). A reason with no known cause is named as it is, and with no
// reason at all (notes that carried none) the step is ask (D176).
func fallbackStep(f doctor.Finding, ask string) string {
	reasons, n := f.CauseReasons()
	on := fmt.Sprintf("%s on %d of %d this week", strings.Join(reasons, " or "), n, f.Of)
	if f.Check == mod.NoteTruncated { // its one reason restates the cause
		on = fmt.Sprintf("%d of %d this week", f.Count, f.Of)
	}
	switch {
	case f.Cause != "":
		return upperFirst(f.Cause) + "? (" + on + ") " + cmp.Or(f.Next, ask)
	case f.Reason != "":
		return "Most often " + on + ". " + ask
	}
	return ask
}

// upperFirst is s with its first letter upper-cased.
func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
