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

// Value is one parsed entry in a Doc, preserving whether it was written as a
// double-quoted string or as a bracketed array literal ([...]).
type Value struct {
	Raw     string
	IsArray bool
}

// Doc is a parsed config file: section name -> key -> Value.
// The top-level (pre-section) keys live under the "" section. Array
// values (see ParseArray) are stored as their raw, unparsed "[...]" text -
// callers that expect an array call ParseArray on the value themselves.
type Doc struct {
	sections map[string]map[string]Value
}

// ParseFile reads and parses path into a Doc.
func ParseFile(path string) (Doc, error) {
	f, err := os.Open(path) //nolint:gosec // G304: reading the config file the caller named is what this does
	if err != nil {
		return Doc{}, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads a Doc from r.
func Parse(r io.Reader) (Doc, error) {
	doc := Doc{sections: map[string]map[string]Value{"": {}}}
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
			return Doc{}, fmt.Errorf("line %d: unexpected carriage return", lineNo)
		}
		line := stripComment(strings.TrimSpace(raw))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return Doc{}, fmt.Errorf("line %d: malformed section header %q", lineNo, line)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			if section == "" || strings.ContainsAny(section, "[]") {
				return Doc{}, fmt.Errorf("line %d: unsupported section header %q", lineNo, line)
			}
			if _, ok := doc.sections[section]; ok {
				return Doc{}, fmt.Errorf("line %d: section [%s] appears twice", lineNo, section)
			}
			doc.sections[section] = map[string]Value{}
			continue
		}
		eq := indexOutsideStrings(line, '=')
		if eq < 0 {
			return Doc{}, fmt.Errorf("line %d: expected key = value, got %q", lineNo, line)
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if key == "" {
			return Doc{}, fmt.Errorf("line %d: empty key before '='", lineNo)
		}

		if _, dup := doc.sections[section][key]; dup {
			return Doc{}, fmt.Errorf("line %d: key %q is set twice", lineNo, key)
		}

		if strings.HasPrefix(val, "[") {
			// An array may continue on the following lines until its
			// closing bracket - the only continuation the parser supports;
			// everything else is strictly one key = value per line.
			openLine := lineNo
			var b strings.Builder
			b.WriteString(val)
			depth, inString, closed := scanArraySegment(0, val)
			if inString {
				return Doc{}, fmt.Errorf("line %d: unterminated string in array for key %q", lineNo, key)
			}
			for !closed {
				if !scanner.Scan() {
					if err := scanner.Err(); err != nil {
						return Doc{}, err
					}
					return Doc{}, fmt.Errorf("line %d: unterminated array for key %q", openLine, key)
				}
				lineNo++
				contRaw := scanner.Text()
				if strings.ContainsRune(contRaw, '\r') {
					return Doc{}, fmt.Errorf("line %d: unexpected carriage return", lineNo)
				}
				seg := stripComment(strings.TrimSpace(contRaw))
				if seg == "" {
					continue
				}
				b.WriteByte(' ')
				b.WriteString(seg)
				depth, inString, closed = scanArraySegment(depth, seg)
				if inString {
					return Doc{}, fmt.Errorf("line %d: unterminated string in array for key %q", lineNo, key)
				}
			}
			doc.sections[section][key] = Value{Raw: b.String(), IsArray: true}
		} else {
			var err error
			if val, err = unquoteString(val); err != nil {
				return Doc{}, fmt.Errorf("line %d: key %q: %w", lineNo, key, err)
			}
			doc.sections[section][key] = Value{Raw: val, IsArray: false}
		}
	}
	if err := scanner.Err(); err != nil {
		return Doc{}, err
	}
	return doc, nil
}

// scanArraySegment advances bracket depth across one single-line segment of a
// bracketed array literal (outside double-quoted strings). It reports the
// updated depth, whether a quote was left open at end of line, and whether the
// outermost array closed.
func scanArraySegment(depth int, s string) (nextDepth int, inString, closed bool) {
	escaped := false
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
				return depth, false, true
			}
		}
	}
	return depth, inString, false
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

// unquoteString reads s as exactly one double-quoted string. Anything else
// is an error: an unterminated quote, text after the closing quote, a
// single-quoted or bare value. Taking those "as they are" would hand a
// quote character or a stray word on as part of the value.
func unquoteString(s string) (string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", fmt.Errorf("expected a double-quoted string, got %q", s)
	}
	v, err := strconv.Unquote(s)
	if err != nil {
		return "", fmt.Errorf("malformed string %s", s)
	}
	return v, nil
}

// ParseArray parses a raw "[\"a\", \"b\"]"-shaped value (as stored verbatim
// in a Doc by Parse) into its string elements. A single trailing comma is
// allowed, matching common hand-edited TOML-array habits; empty interior
// entries (e.g. ["a", , "b"] or [,]) are rejected.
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
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			if i == len(parts)-1 && len(out) > 0 {
				continue // trailing comma after at least one element
			}
			return nil, fmt.Errorf("empty array element in %q", raw)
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
// arrays. As in ParseArray, a single trailing comma is fine and empty interior
// entries or missing commas are errors. Nothing but arrays may be in it, and
// they may hold only strings.
func ParseArrays(raw string) ([][]string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, fmt.Errorf(`expected a list of arrays like [["a"], ["b", "c"]], got %q`, raw)
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil, nil
	}
	parts := splitOutsideStrings(inner, ',')
	var out [][]string
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			if i == len(parts)-1 && len(out) > 0 {
				continue // trailing comma
			}
			return nil, fmt.Errorf("empty list element in %q", raw)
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

// GetValue returns the typed Value for key in section (or "" for top-level).
func (d Doc) GetValue(section, key string) (Value, bool) {
	m, ok := d.sections[section]
	if !ok {
		return Value{}, false
	}
	v, ok := m[key]
	return v, ok
}

// Get returns the raw value of key in section (or "" for top-level), and
// whether it was present.
func (d Doc) Get(section, key string) (string, bool) {
	v, ok := d.GetValue(section, key)
	return v.Raw, ok
}

// GetString returns key's value when it was written as a double-quoted string,
// rejecting array literals.
func (d Doc) GetString(section, key string) (string, bool, error) {
	v, ok := d.GetValue(section, key)
	if !ok {
		return "", false, nil
	}
	if v.IsArray {
		return "", true, fmt.Errorf("key %q must be a double-quoted string, not an array", key)
	}
	return v.Raw, true, nil
}

// GetArrayRaw returns key's raw "[...]" text when it was written as an array
// literal, rejecting scalar strings.
func (d Doc) GetArrayRaw(section, key string) (string, bool, error) {
	v, ok := d.GetValue(section, key)
	if !ok {
		return "", false, nil
	}
	if !v.IsArray {
		return "", true, fmt.Errorf("key %q must be an array, not a string", key)
	}
	return v.Raw, true, nil
}

// GetDefault returns the value or def if absent.
func (d Doc) GetDefault(section, key, def string) string {
	if v, ok := d.Get(section, key); ok {
		return v
	}
	return def
}

// Keys returns the sorted key names present in section.
func (d Doc) Keys(section string) []string {
	m := d.sections[section]
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Sections returns all section names except "", sorted (map order is
// random, and results must not depend on it).
func (d Doc) Sections() []string {
	out := make([]string, 0, len(d.sections))
	for k := range d.sections {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
