// Package linediff compares two texts line by line and describes the
// difference as a few whole-line replacements. It exists for the formatter
// server: an editor given one edit that replaces the whole file moves the
// cursor to the end of it, while edits that touch only the lines that really
// changed leave the rest, and the cursor, alone. Whole lines mean no column
// arithmetic at all, so no encoding (UTF-8 against UTF-16) can go wrong.
package linediff

import "strings"

// Edit replaces the lines [Start, End) of the old text with New. Lines are
// counted from 0, and End == Start inserts. New is the new text for that
// place, line endings included; it is empty for a pure deletion.
type Edit struct {
	Start, End int
	New        string
}

// maxSteps bounds the search for a shorter script: the number of lines that
// differ, as the algorithm counts them. Real formatter output differs from
// its input by a handful of lines. A text that differs by more than this
// (a file nobody formatted in years, a different language) gets one edit for
// the whole stretch that differs, which is still correct, only bigger.
// A var so that tests can lower it.
var maxSteps = 1500

// Lines splits text into lines, each keeping its line ending, so that
// strings.Join(Lines(t), "") == t. Only "\n" ends a line (a "\r" before it
// stays with the line), and a last line without an ending is a line too. The
// empty text has no lines.
func Lines(text string) []string {
	if text == "" {
		return nil
	}
	lines := make([]string, 0, strings.Count(text, "\n")+1)
	for text != "" {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			lines = append(lines, text)
			break
		}
		lines = append(lines, text[:i+1])
		text = text[i+1:]
	}
	return lines
}

// Diff returns the edits that turn old into new, in order and without
// overlaps, each against the lines of old. Equal texts give no edits.
func Diff(old, new string) []Edit {
	if old == new {
		return nil
	}
	return DiffLines(Lines(old), Lines(new))
}

// DiffLines is Diff for texts already split by Lines.
func DiffLines(a, b []string) []Edit {
	// What both texts start and end with is not looked at again.
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	if len(ma) == 0 && len(mb) == 0 {
		return nil
	}
	if len(ma) == 0 || len(mb) == 0 {
		return []Edit{{Start: pre, End: pre + len(ma), New: strings.Join(mb, "")}}
	}
	diffLen := len(ma) - len(mb)
	if diffLen < 0 {
		diffLen = -diffLen
	}
	if diffLen > maxSteps {
		return []Edit{{Start: pre, End: pre + len(ma), New: strings.Join(mb, "")}}
	}

	keepA, keepB, ok := match(ma, mb)
	if !ok {
		return []Edit{{Start: pre, End: pre + len(ma), New: strings.Join(mb, "")}}
	}

	// Walk both sides; where a line is not matched, a hunk begins and runs to
	// the next matched pair. The matches are in order, so the n-th kept line
	// of one side is the n-th kept line of the other.
	var edits []Edit
	i, j := 0, 0
	for i < len(ma) || j < len(mb) {
		if i < len(ma) && j < len(mb) && keepA[i] && keepB[j] {
			i++
			j++
			continue
		}
		si, sj := i, j
		for i < len(ma) && !keepA[i] {
			i++
		}
		for j < len(mb) && !keepB[j] {
			j++
		}
		edits = append(edits, Edit{Start: pre + si, End: pre + i, New: strings.Join(mb[sj:j], "")})
	}
	return edits
}

// match finds a long common subsequence of a and b (Myers' algorithm, which
// is fast when the texts are close) and marks the lines on each side that
// belong to it. ok is false when the texts differ by more than maxSteps.
func match(a, b []string) (keepA, keepB []bool, ok bool) {
	// Compare numbers, not strings: a line is compared many times.
	// Pre-size for max(len(a), len(b)) since a and b share most lines.
	ids := make(map[string]int, max(len(a), len(b)))
	num := func(lines []string) []int {
		out := make([]int, len(lines))
		for i, l := range lines {
			id, seen := ids[l]
			if !seen {
				id = len(ids)
				ids[l] = id
			}
			out[i] = id
		}
		return out
	}
	x, y := num(a), num(b)
	n, m := len(x), len(y)

	limit := min(maxSteps, n+m)
	off := limit + 1
	v := make([]int, 2*limit+3) // v[off+k]: the furthest x reached on diagonal k
	// Compact flat arena for Myers trace: step d >= 1 only reads the d diagonals
	// with parity (d-1)%2 in [-(d-1), +(d-1)], stored contiguously starting at
	// index d*(d-1)/2. This uses ~4x less memory and ~10 allocations instead of
	// 1,501 per-step slices.
	trace := make([]int, 0, 64)

	found := -1
search:
	for d := 0; d <= limit; d++ {
		if d > 0 {
			for k := -(d - 1); k <= d-1; k += 2 {
				trace = append(trace, v[off+k])
			}
		}
		for k := -d; k <= d; k += 2 {
			var px int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				px = v[off+k+1] // a step down: a line of b is new
			} else {
				px = v[off+k-1] + 1 // a step right: a line of a is gone
			}
			py := px - k
			for px < n && py < m && x[px] == y[py] {
				px++
				py++
			}
			v[off+k] = px
			if px >= n && py >= m {
				found = d
				break search
			}
		}
	}
	if found < 0 {
		return nil, nil, false
	}

	keepA, keepB = make([]bool, n), make([]bool, m)
	px, py := n, m
	for d := found; d >= 0; d-- {
		k := px - py
		startX, startY := 0, 0
		if d > 0 {
			base := d * (d - 1) / 2
			at := func(diag int) int { return trace[base+(diag+(d-1))/2] }
			prevK := k - 1
			if k == -d || (k != d && at(k-1) < at(k+1)) {
				prevK = k + 1
			}
			startX = at(prevK)
			startY = startX - prevK
			// The step itself (one line added or removed) lands here; what
			// follows it is a run of equal lines.
			px0, py0 := startX+1, startY
			if prevK == k+1 {
				px0, py0 = startX, startY+1
			}
			for px > px0 && py > py0 {
				px--
				py--
				keepA[px], keepB[py] = true, true
			}
		} else {
			for px > 0 && py > 0 {
				px--
				py--
				keepA[px], keepB[py] = true, true
			}
		}
		px, py = startX, startY
	}
	return keepA, keepB, true
}
