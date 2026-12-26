package fmtlsp

import (
	"strings"

	"github.com/stranger74x/ilmek/internal/linediff"
)

// The LSP's text edit, as it goes over the wire.
type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type textEdit struct {
	Range struct {
		Start position `json:"start"`
		End   position `json:"end"`
	} `json:"range"`
	NewText string `json:"newText"`
}

// textEditsFromLines turns whole-line edits against lines into LSP edits.
// Every range starts and ends at the beginning of a line, so there is no
// column to get wrong: the one exception is the end of a file whose last line
// has no line ending, where the end of the range is the end of that line.
func textEditsFromLines(lines []string, edits []linediff.Edit) []textEdit {
	if len(edits) == 0 {
		return []textEdit{}
	}
	at := func(line int) position {
		if line < len(lines) {
			return position{Line: line}
		}
		// The end of the text. After a final line ending that is the start
		// of one more, empty, line; without one it is the end of the last.
		if len(lines) == 0 {
			return position{Line: 0}
		}
		last := lines[len(lines)-1]
		if last[len(last)-1] == '\n' {
			return position{Line: len(lines)}
		}
		return position{Line: len(lines) - 1, Character: utf16Len(last)}
	}
	out := make([]textEdit, 0, len(edits))
	for _, e := range edits {
		var te textEdit
		te.Range.Start, te.Range.End, te.NewText = at(e.Start), at(e.End), e.New
		out = append(out, te)
	}
	return out
}

// preserveCRLF restores CRLF line endings on formatted when original used CRLF
// consistently (at least one \r\n and no bare \n) and the Linux formatter
// emitted bare \n (either all-LF or mixed CRLF/LF). That keeps line diffs
// minimal and prevents Windows buffers from silently flipping to LF on format.
func preserveCRLF(original, formatted string) string {
	if !isPureCRLF(original) {
		return formatted
	}
	bareLF := 0
	for i := 0; i < len(formatted); i++ {
		if formatted[i] == '\n' && (i == 0 || formatted[i-1] != '\r') {
			bareLF++
		}
	}
	if bareLF == 0 {
		return formatted
	}
	var b strings.Builder
	b.Grow(len(formatted) + bareLF)
	start := 0
	for i := 0; i < len(formatted); i++ {
		if formatted[i] == '\n' && (i == 0 || formatted[i-1] != '\r') {
			b.WriteString(formatted[start:i])
			b.WriteString("\r\n")
			start = i + 1
		}
	}
	b.WriteString(formatted[start:])
	return b.String()
}

func isPureCRLF(s string) bool {
	hasCRLF := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i == 0 || s[i-1] != '\r' {
				return false
			}
			hasCRLF = true
		}
	}
	return hasCRLF
}

// utf16Len is the length of s in UTF-16 code units, which is how the LSP
// counts a column unless the editor and the server agree on something else
// (they have not, here).
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x10000 {
			n++ // a surrogate pair
		}
	}
	return n
}
