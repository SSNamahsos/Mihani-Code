package tools

import (
	"fmt"
	"strings"
)

type diffOpKind int

const (
	opEqual diffOpKind = iota
	opDelete
	opInsert
)

type diffOp struct {
	kind diffOpKind
	text string
}

// DiffCounts returns the exact count of added and removed lines between before
// and after using a line-level LCS diff.
func DiffCounts(before, after string) (added, removed int) {
	a := splitDiffLines(before)
	b := splitDiffLines(after)
	for _, op := range computeLineDiff(a, b) {
		switch op.kind {
		case opInsert:
			added++
		case opDelete:
			removed++
		}
	}
	return added, removed
}

// UnifiedDiff computes a genuine unified diff with hunk headers and context
// lines. maxLines caps the total hunk body lines (0 = unlimited).
func UnifiedDiff(path, before, after string, contextLines, maxLines int) string {
	if contextLines < 0 {
		contextLines = 3
	}
	a := splitDiffLines(before)
	b := splitDiffLines(after)
	ops := computeLineDiff(a, b)

	// Check if there are any actual edits.
	hasChange := false
	for _, op := range ops {
		if op.kind != opEqual {
			hasChange = true
			break
		}
	}
	if !hasChange {
		return "no changes detected for " + path
	}

	type indexedOp struct {
		op   diffOp
		oldL int // 1-based line in old (0 for insert)
		newL int // 1-based line in new (0 for delete)
	}
	iops := make([]indexedOp, len(ops))
	ol, nl := 1, 1
	for i, op := range ops {
		switch op.kind {
		case opEqual:
			iops[i] = indexedOp{op: op, oldL: ol, newL: nl}
			ol++
			nl++
		case opDelete:
			iops[i] = indexedOp{op: op, oldL: ol, newL: 0}
			ol++
		case opInsert:
			iops[i] = indexedOp{op: op, oldL: 0, newL: nl}
			nl++
		}
	}

	// Group changed indices into hunks separated by > 2*contextLines equal lines.
	type hunkRange struct{ start, end int }
	var hunks []hunkRange
	for i, item := range iops {
		if item.op.kind == opEqual {
			continue
		}
		s := max(0, i-contextLines)
		e := min(len(iops), i+contextLines+1)
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = e
		} else {
			hunks = append(hunks, hunkRange{start: s, end: e})
		}
	}

	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s", path, path)
	written := 0
	omitted := 0
	for _, h := range hunks {
		oldStart, newStart := 0, 0
		oldCount, newCount := 0, 0
		for _, item := range iops[h.start:h.end] {
			switch item.op.kind {
			case opEqual:
				if oldStart == 0 {
					oldStart = item.oldL
				}
				if newStart == 0 {
					newStart = item.newL
				}
				oldCount++
				newCount++
			case opDelete:
				if oldStart == 0 {
					oldStart = item.oldL
				}
				oldCount++
			case opInsert:
				if newStart == 0 {
					newStart = item.newL
				}
				newCount++
			}
		}
		if oldStart == 0 {
			oldStart = 1
		}
		if newStart == 0 {
			newStart = 1
		}
		if maxLines > 0 && written >= maxLines {
			omitted += h.end - h.start
			continue
		}
		fmt.Fprintf(&out, "\n@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
		written++
		for _, item := range iops[h.start:h.end] {
			if maxLines > 0 && written >= maxLines {
				omitted++
				continue
			}
			switch item.op.kind {
			case opEqual:
				fmt.Fprintf(&out, "\n  %s", item.op.text)
			case opDelete:
				fmt.Fprintf(&out, "\n- %s", item.op.text)
			case opInsert:
				fmt.Fprintf(&out, "\n+ %s", item.op.text)
			}
			written++
		}
	}
	if omitted > 0 {
		fmt.Fprintf(&out, "\n… %d more diff line(s)", omitted)
	}
	return out.String()
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := normalizeNewlines(s)
	norm = strings.TrimSuffix(norm, "\n")
	return strings.Split(norm, "\n")
}

// computeLineDiff trims common prefix/suffix first and then runs LCS on the
// differing core. If the core exceeds the DP cell budget (very large files),
// it falls back to emitting the differing core as delete+insert blocks so
// memory stays bounded.
func computeLineDiff(a, b []string) []diffOp {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	aEnd := len(a)
	bEnd := len(b)
	for aEnd > prefix && bEnd > prefix && a[aEnd-1] == b[bEnd-1] {
		aEnd--
		bEnd--
	}

	ops := make([]diffOp, 0, len(a)+len(b))
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: opEqual, text: a[i]})
	}

	midA := a[prefix:aEnd]
	midB := b[prefix:bEnd]
	m, n := len(midA), len(midB)

	const maxCells = 2_000_000
	switch {
	case m == 0:
		for _, line := range midB {
			ops = append(ops, diffOp{kind: opInsert, text: line})
		}
	case n == 0:
		for _, line := range midA {
			ops = append(ops, diffOp{kind: opDelete, text: line})
		}
	case m*n > maxCells:
		for _, line := range midA {
			ops = append(ops, diffOp{kind: opDelete, text: line})
		}
		for _, line := range midB {
			ops = append(ops, diffOp{kind: opInsert, text: line})
		}
	default:
		// Standard bottom-up LCS DP table (flat slice for cache locality).
		cols := n + 1
		dp := make([]int, (m+1)*cols)
		for i := m - 1; i >= 0; i-- {
			row := i * cols
			nextRow := (i + 1) * cols
			for j := n - 1; j >= 0; j-- {
				if midA[i] == midB[j] {
					dp[row+j] = dp[nextRow+j+1] + 1
				} else if dp[nextRow+j] >= dp[row+j+1] {
					dp[row+j] = dp[nextRow+j]
				} else {
					dp[row+j] = dp[row+j+1]
				}
			}
		}
		i, j := 0, 0
		for i < m && j < n {
			if midA[i] == midB[j] {
				ops = append(ops, diffOp{kind: opEqual, text: midA[i]})
				i++
				j++
			} else if dp[(i+1)*cols+j] >= dp[i*cols+j+1] {
				ops = append(ops, diffOp{kind: opDelete, text: midA[i]})
				i++
			} else {
				ops = append(ops, diffOp{kind: opInsert, text: midB[j]})
				j++
			}
		}
		for ; i < m; i++ {
			ops = append(ops, diffOp{kind: opDelete, text: midA[i]})
		}
		for ; j < n; j++ {
			ops = append(ops, diffOp{kind: opInsert, text: midB[j]})
		}
	}

	for i := aEnd; i < len(a); i++ {
		ops = append(ops, diffOp{kind: opEqual, text: a[i]})
	}
	return ops
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
