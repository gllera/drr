package mod

import (
	"bytes"
	"math"
)

// ProbeTree is scanTree with both limits lifted, for the probe
// (amplify_probe_test.go): over the whole content, the most formatting
// elements counted active at once and the clone units spent; reason is set
// only by a rule that refuses outright, the scan stopping there.
func ProbeTree(content []byte) (reason string, active, clones int64) {
	v := scanTreeWithin(bytes.NewReader(content), math.MaxInt64, math.MaxInt64)
	return v.reason, v.active, v.clones
}

// DecodePage is the text ParsePage scans and parses, for the probe.
func DecodePage(page []byte, contentType string) ([]byte, error) {
	return decodePage(page, contentType)
}

// The limits Amplifies applies, for the probe.
const (
	MaxActiveFormatting = maxActiveFormatting
	CloneBudgetPerByte  = cloneBudgetPerByte
	CloneBudgetBase     = cloneBudgetBase
)
