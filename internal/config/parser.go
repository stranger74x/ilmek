// Package config implements a deliberately tiny, dependency-free parser for
// a readable TOML-like format:
//
//	# comment
//	key = "value"
//
//	[section.name]
//	key = "value"
//	items = ["a", "b", "c"]   # or spread across multiple lines
//	steps = [["a", "x"], ["b"]]   # a list of arrays, for a formatter chain
//
// This is intentionally not a full TOML implementation. ilmek's config
// files only ever need flat string key=value pairs (plus flat string
// arrays, and one list of them) inside optional section headers, so a hand-rolled parser keeps
// the binary dependency-free (no module fetch needed at build time) and
// the file format easy to hand-edit.
//
// What it does read, it reads the way TOML does: strings are double-quoted
// (a comma, a '#' or a ']' inside quotes is part of the string), a '#'
// outside quotes starts a comment, and a key set twice or a section opened
// twice is an error. What it does not: single-quoted strings, numbers,
// nested tables, arrays of tables, arrays nested deeper than a list of
// arrays - a file that uses them fails loudly instead of being
// half-understood.
package config

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Doc is a parsed config file: section name -> key -> raw value.
// The top-level (pre-section) keys live under the "" section. Array
// values (see ParseArray) are stored as their raw, unparsed "[...]" text -
// callers that expect an array call ParseArray on the value themselves.
type Doc map[string]map[string]string

// ParseFile reads and parses path into a Doc.
func ParseFile(path string) (Doc, error) {
	f, err := os.Open(path) //nolint:gosec // G304: reading the config file the caller named is what this does
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads a Doc from r.
func Parse(r io.Reader) (Doc, error) {
	doc := Doc{"": {}}
	section := ""
	scanner := bufio.NewScanner(r)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		raw := scanner.Text()
		if lineNo == 1 {
			raw = strings.TrimPrefix(raw, "\xef\xbb\xbf") // UTF-8 BOM (e.g. Notepad)
		}
		if strings.ContainsRune(raw, '\r') {
			return nil, fmt.Errorf("line %d: unexpected carriage return", lineNo)
		}
		line := stripComment(strings.TrimSpace(raw))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: malformed section header %q", lineNo, line)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			if section == "" || strings.HasPrefix(section, "[") {
				return nil, fmt.Errorf("line %d: unsupported section header %q", lineNo, line)
			}
			if _, ok := doc[section]; ok {
				return nil, fmt.Errorf("line %d: section [%s] appears twice", lineNo, section)
			}
			doc[section] = map[string]string{}
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			return nil, fmt.Errorf("line %d: expected key = value, got %q", lineNo, line)
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])

		if _, dup := doc[section][key]; dup {
			return nil, fmt.Errorf("line %d: key %q is set twice", lineNo, key)
		}

		if strings.HasPrefix(val, "[") {
			// An array may continue on the following lines until its
			// closing bracket - the only continuation the parser supports;
			// everything else is strictly one key = value per line.
			for !arrayClosed(val) {
				if !scanner.Scan() {
					return nil, fmt.Errorf("line %d: unterminated array for key %q", lineNo, key)
				}
				lineNo++
				val += " " + stripComment(strings.TrimSpace(scanner.Text()))
			}
		} else {
			var err error
			if val, err = unquoteString(val); err != nil {
				return nil, fmt.Errorf("line %d: key %q: %w", lineNo, key, err)
			}
		}
		doc[section][key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return doc, nil
}

// indexOutsideStrings returns the index of the first target byte in s that
// is not inside a double-quoted string, or -1. Inside a string a backslash
// escapes the next byte.
func indexOutsideStrings(s string, target byte) int {
	inString := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inString && c == '\\':
			i++ // skip the escaped byte
		case c == '"':
			inString = !inString
		case c == target && !inString:
			return i
		}
	}
	return -1
}

// stripComment removes a "# comment" from the end of line (or the whole
// line, if it is only a comment). A '#' inside a double-quoted string is
// part of the string, not a comment.
func stripComment(line string) string {
	if i := indexOutsideStrings(line, '#'); i >= 0 {
		return strings.TrimSpace(line[:i])
	}
	return line
}

// arrayClosed reports whether the array that started in s has been closed:
// its brackets, counted outside strings, are balanced (a '[' or ']' inside a
// string does not count). A list of arrays closes at the last bracket, not the
// first.
func arrayClosed(s string) bool {
	depth := 0
	inString, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString:
		case c == '[':
			depth++
		case c == ']':
			depth--
			if depth <= 0 {
				return true
			}
		}
	}
	return false
}

// unquoteString reads s as exactly one double-quoted string. Anything else
// is an error: an unterminated quote, text after the closing quote, a
// single-quoted or bare value. Taking those "as they are" would hand a
// quote character or a stray word on as part of the value.
func unquoteString(s string) (string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", fmt.Errorf("expected a double-quoted string, got %s", s)
	}
	v, err := strconv.Unquote(s)
	if err != nil {
		return "", fmt.Errorf("malformed string %s", s)
	}
	return v, nil
}

// ParseArray parses a raw "[\"a\", \"b\"]"-shaped value (as stored verbatim
// in a Doc by Parse) into its string elements. Trailing commas and blank
// entries are ignored, matching common hand-edited TOML-array habits.
//
// Each element must be a well-formed quoted string on its own: a missing
// comma between two entries would otherwise merge them into one garbage
// name that nothing downstream could tell from a real one.
func ParseArray(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, fmt.Errorf(`expected an array like ["a", "b"], got %q`, raw)
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil, nil
	}
	parts := splitOutsideStrings(inner, ',')
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue // trailing comma
		}
		s, err := unquoteString(p)
		if err != nil {
			return nil, fmt.Errorf("bad array element %s (missing a comma between two entries?)", p)
		}
		out = append(out, s)
	}
	return out, nil
}

// IsArrayOfArrays reports whether raw, an array, holds arrays ([["a"], ["b"]])
// and not strings (["a", "b"]). The first element decides; ParseArrays and
// ParseArray then reject a mixture.
func IsArrayOfArrays(raw string) bool {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(raw[1:]), "[")
}

// ParseArrays parses a raw list of arrays, [["a", "b"], ["c"]], into its
// arrays. As in ParseArray, a trailing comma is fine and a missing comma is an
// error. Nothing but arrays may be in it, and they may hold only strings.
func ParseArrays(raw string) ([][]string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, fmt.Errorf(`expected a list of arrays like [["a"], ["b", "c"]], got %q`, raw)
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil, nil
	}
	var out [][]string
	for _, p := range splitOutsideStrings(inner, ',') {
		p = strings.TrimSpace(p)
		if p == "" {
			continue // trailing comma
		}
		if !strings.HasPrefix(p, "[") {
			return nil, fmt.Errorf("expected an array like [\"a\", \"b\"] inside the list, got %s "+
				"(a list holds arrays only, and each one needs a comma after it)", p)
		}
		arr, err := ParseArray(p)
		if err != nil {
			return nil, err
		}
		out = append(out, arr)
	}
	return out, nil
}

// splitOutsideStrings splits s at the commas that are in no string and in no
// inner array: an element may contain a comma, and so may an inner array.
func splitOutsideStrings(s string, sep byte) []string {
	var parts []string
	depth, start := 0, 0
	inString, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString:
		case c == '[':
			depth++
		case c == ']':
			depth--
		case c == sep && depth == 0:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// Get returns the value of key in section (or "" for top-level), and
// whether it was present.
func (d Doc) Get(section, key string) (string, bool) {
	m, ok := d[section]
	if !ok {
		return "", false
	}
	v, ok := m[key]
	return v, ok
}

// GetDefault returns the value or def if absent.
func (d Doc) GetDefault(section, key, def string) string {
	if v, ok := d.Get(section, key); ok {
		return v
	}
	return def
}

// Sections returns all section names except "", sorted (map order is
// random, and results must not depend on it).
func (d Doc) Sections() []string {
	out := make([]string, 0, len(d))
	for k := range d {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
