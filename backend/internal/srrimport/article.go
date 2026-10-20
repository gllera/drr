package srrimport

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"

	"drr/internal/jsonx"
)

// ArticleData is one line of a data pack or delta segment. tag:db_pack.go:30-43
type ArticleData struct {
	FeedID    int    `json:"f"`
	FetchedAt int64  `json:"a"`
	Published int64  `json:"p,omitzero"`
	Title     string `json:"t,omitempty"`
	Link      string `json:"l,omitempty"`
	Content   string `json:"c"`
	// Lang is the article's ISO 639-1 code; empty means unknown.
	Lang string `json:"g,omitempty"`
}

// Line is one decoded line: the article exactly as srr decoded it, plus the
// tombstone probe (edit 6). A Line is built, never itself decoded from JSON,
// so embedding ArticleData here is safe; the trap Lines warns about is an
// embedding in the struct a line is unmarshalled into.
type Line struct {
	ArticleData
	// Tombstone reports that the line has no "c" key: srr's physical
	// compaction (`srr store compact`) keeps a tombstone's f/a/p and drops
	// t/l/c/g. "c":null and "c":"" are NOT tombstones: srr reads both as "".
	Tombstone bool
}

// Lines decodes a gunzipped data pack or delta segment in srr's
// splitDataPack shape: the raw lines, each with its trailing newline as srr
// kept it, and the decoded ones, index for index. The raw lines alias data.
// tag:db_pack.go:124-134 (splitDataPack), with edit 6: a second decode of
// each line into a jsontext.Value `c`, whose nil value means the key is
// absent, and a decode error that names the line's 1-based number. Never
// embed ArticleData beside an outer `c` field in the struct a line is
// decoded into: the shallower field takes the key, and every line would
// decode with Content "".
func Lines(data []byte) ([][]byte, []Line, error) {
	var lines [][]byte
	var entries []Line
	for line := range bytes.Lines(data) {
		var a ArticleData
		if err := jsonx.Unmarshal(bytes.TrimRight(line, "\n"), &a); err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", len(entries)+1, err)
		}
		var probe struct {
			C jsontext.Value `json:"c"`
		}
		if err := jsonx.Unmarshal(bytes.TrimRight(line, "\n"), &probe); err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", len(entries)+1, err)
		}
		lines = append(lines, line)
		entries = append(entries, Line{ArticleData: a, Tombstone: probe.C == nil})
	}
	return lines, entries, nil
}
