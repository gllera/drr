package main

import (
	"bytes"
	"cmp"
	"fmt"
	"html/template"
	"maps"
	"slices"
	"strings"
	"time"

	"drr/doctor"
)

// The checkup edition's HTML (D175): plain markup through the feed's
// own pipe, written by a template. Article titles and feed names are escaped
// by html/template; a sample links `./#<id>`, which the reader opens in place.

type checkupItem struct {
	Feed    string
	Text    string
	Samples []checkupSample
	Step    string
}

type checkupView struct {
	Content   []checkupItem
	Failing   []string
	Quiet     []string
	StillOpen []string
	Acked     string
	Next      string
	Fine      bool
}

var checkupTmpl = template.Must(template.New("checkup").Parse(`<p>What needs you this week, written by drr from the store.</p>
{{if .Fine}}<p>All feeds look fine.</p>
{{end}}{{if .Content}}<h2>Content</h2>
<ul>
{{range .Content}}<li><strong>{{.Feed}}</strong>: {{.Text}}{{if .Samples}} Sample: {{range $i, $s := .Samples}}{{if $i}}, {{end}}<a href="./#{{$s.ID}}">{{$s.Title}}</a>{{end}}.{{end}} {{.Step}}</li>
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
{{end}}<p>{{if .Acked}}Not shown, acknowledged: {{.Acked}}. {{end}}Next checkup: {{.Next}}.</p>
`))

// renderCheckup is the edition's HTML.
func renderCheckup(r checkupReport) (string, error) {
	v := checkupView{
		Next: r.Next.UTC().Format("Monday 2 January"),
		Fine: len(r.Content)+len(r.Failing)+len(r.Quiet)+len(r.StillOpen)+len(r.Waiting) == 0,
	}
	for _, c := range r.Content {
		text, step := checkupFinding(c.F, c.Feed.Title)
		v.Content = append(v.Content, checkupItem{Feed: c.Feed.Title, Text: text, Samples: c.Samples, Step: step})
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
	if len(f.Reasons) > 0 {
		keys := slices.Collect(maps.Keys(f.Reasons))
		slices.SortFunc(keys, func(a, b string) int { return cmp.Or(cmp.Compare(f.Reasons[b], f.Reasons[a]), cmp.Compare(a, b)) })
		if keys[0] != "" {
			return f.Text + ".", fmt.Sprintf("Likely cause: %s (%d of %d).", keys[0], f.Reasons[keys[0]], f.Of)
		}
	}
	return f.Text + ".", ask
}
