package main

import (
	"fmt"
	"strconv"
	"strings"
)

// The line diff (D176): a replay's against its stored article
// (replayStored), and a trace step's (before and after the step). A longest common
// subsequence over the lines between the texts' common head and tail; a
// middle past diffMaxCells line pairs is given as one change rather than
// spend its table.
const (
	diffContext  = 3
	diffMaxCells = 1 << 20
)

type diffOp struct {
	kind byte // ' ', '-' or '+'
	line string
}

// lineDiff is a unified diff of a and b by line, with three lines of
// context, under the names given; "" when no line differs (a trailing line
// break is no line).
func lineDiff(aName, bName, a, b string) string {
	if a == b {
		return ""
	}
	ops := diffLines(splitLines(a), splitLines(b))
	// aAt[k] and bAt[k] count the lines of a and b before ops[k].
	aAt, bAt := make([]int, len(ops)+1), make([]int, len(ops)+1)
	for k, op := range ops {
		aAt[k+1], bAt[k+1] = aAt[k], bAt[k]
		if op.kind != '+' {
			aAt[k+1]++
		}
		if op.kind != '-' {
			bAt[k+1]++
		}
	}
	var out strings.Builder
	for k := 0; k < len(ops); {
		if ops[k].kind == ' ' {
			k++
			continue
		}
		start, end := max(0, k-diffContext), k
		for {
			for end < len(ops) && ops[end].kind != ' ' {
				end++
			}
			next := end
			for next < len(ops) && ops[next].kind == ' ' {
				next++
			}
			if next == len(ops) || next-end > 2*diffContext {
				break
			}
			end = next
		}
		stop := min(len(ops), end+diffContext)
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(aAt[start], aAt[stop]-aAt[start]), hunkRange(bAt[start], bAt[stop]-bAt[start]))
		for _, op := range ops[start:stop] {
			out.WriteByte(op.kind)
			out.WriteString(op.line)
			out.WriteByte('\n')
		}
		k = stop
	}
	if out.Len() == 0 {
		return "" // no hunk: never a header alone
	}
	return "--- " + aName + "\n+++ " + bName + "\n" + out.String()
}

// textDiff is lineDiff over two texts either of which may have been cut at a
// budget (htmlText's stopped). Neither side is compared past the shorter cut
// text's last whole line, since a cut tail would read as a change, and a diff
// that found a change ends saying where the comparison stopped; "" when the
// texts are the same as far as they are compared.
func textDiff(aName, bName, a, b string, aCut, bCut bool) string {
	if !aCut && !bCut {
		return lineDiff(aName, bName, a, b)
	}
	limit := len(a) + len(b)
	if aCut {
		limit = len(a)
	}
	if bCut {
		limit = min(limit, len(b))
	}
	head := func(s string, cut bool) string {
		if !cut && len(s) <= limit {
			return s
		}
		return s[:strings.LastIndexByte(s[:min(len(s), limit)], '\n')+1]
	}
	d := lineDiff(aName, bName, head(a, aCut), head(b, bCut))
	if d == "" {
		return ""
	}
	return d + "… (text cut at " + strconv.Itoa(limit) + " bytes)\n"
}

// hunkRange is a hunk header's "start,count" for count lines after before.
func hunkRange(before, count int) string {
	switch count {
	case 0:
		return strconv.Itoa(before) + ",0"
	case 1:
		return strconv.Itoa(before + 1)
	}
	return strconv.Itoa(before+1) + "," + strconv.Itoa(count)
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func diffLines(a, b []string) []diffOp {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	ops := make([]diffOp, 0, len(a)+len(b)-head-tail)
	for _, l := range a[:head] {
		ops = append(ops, diffOp{' ', l})
	}
	ops = append(ops, diffMiddle(a[head:len(a)-tail], b[head:len(b)-tail])...)
	for _, l := range a[len(a)-tail:] {
		ops = append(ops, diffOp{' ', l})
	}
	return ops
}

func diffMiddle(a, b []string) []diffOp {
	n, m := len(a), len(b)
	ops := make([]diffOp, 0, n+m)
	if n == 0 || m == 0 || (n+1)*(m+1) > diffMaxCells {
		for _, l := range a {
			ops = append(ops, diffOp{'-', l})
		}
		for _, l := range b {
			ops = append(ops, diffOp{'+', l})
		}
		return ops
	}
	// lcs[i*w+j] is the longest common subsequence of a[i:] and b[j:].
	w := m + 1
	lcs := make([]int32, (n+1)*w)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
			} else {
				lcs[i*w+j] = max(lcs[(i+1)*w+j], lcs[i*w+j+1])
			}
		}
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[(i+1)*w+j] >= lcs[i*w+j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}
