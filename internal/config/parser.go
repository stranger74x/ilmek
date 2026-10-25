// Package config implements a deliberately tiny, dependency-free parser for
// a readable TOML-like format:
//
//	# comment
//	key = "value"
//
//	[section.name]
//	key = "value"
//	items = ["a", "b", "c"]   # or spread across multiple lines
//
// This is intentionally not a full TOML implementation. lsp-adapter's config
// files only ever need flat string key=value pairs (plus flat string
// arrays) inside optional section headers, so a hand-rolled parser keeps
// the binary dependency-free (no module fetch needed at build time) and
// the file format easy to hand-edit.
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
// values (see array.go) are stored as their raw, unparsed "[...]" text -
// callers that expect an array call ParseArray on the value themselves.
type Doc map[string]map[string]string

// ParseFile reads and parses path into a Doc.
func ParseFile(path string) (Doc, error) {
	f, err := os.Open(path)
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
		line := stripComment(strings.TrimSpace(scanner.Text()))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: malformed section header %q", lineNo, line)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			if _, ok := doc[section]; !ok {
				doc[section] = map[string]string{}
			}
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			return nil, fmt.Errorf("line %d: expected key = value, got %q", lineNo, line)
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])

		if strings.HasPrefix(val, "[") && !strings.Contains(val, "]") {
			// Multi-line array: keep consuming lines until the closing
			// bracket shows up, joining them with a space. This is the
			// only continuation form the parser supports - everything
			// else stays strictly one key=value per line.
			var b strings.Builder
			b.WriteString(val)
			for !strings.Contains(b.String(), "]") {
				if !scanner.Scan() {
					return nil, fmt.Errorf("line %d: unterminated array for key %q", lineNo, key)
				}
				lineNo++
				b.WriteString(" ")
				b.WriteString(stripComment(strings.TrimSpace(scanner.Text())))
			}
			val = b.String()
		} else {
			val = unquote(val)
		}
		doc[section][key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return doc, nil
}

// stripComment removes a "# comment" from the end of line (or the whole
// line, if it is only a comment). A '#' inside a double-quoted string is
// part of the string, not a comment.
func stripComment(line string) string {
	inString := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inString && c == '\\' {
			i++ // skip the escaped byte
		} else if c == '"' {
			inString = !inString
		} else if c == '#' && !inString {
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
		return v[1 : len(v)-1]
	}
	return v
}

// ParseArray parses a raw "[\"a\", \"b\"]"-shaped value (as stored verbatim
// in a Doc by Parse) into its string elements. Trailing commas and blank
// entries are ignored, matching common hand-edited TOML-array habits.
// ParseArray parses a raw "[\"a\", \"b\"]"-shaped value (as stored verbatim
// in a Doc by Parse) into its string elements. Trailing commas and blank
// entries are ignored, matching common hand-edited TOML-array habits.
//
// Unlike Get/GetDefault's underlying unquote (which tolerates odd input
// on a single scalar value and just does its best), each element here
// must be a well-formed quoted string on its own - a missing comma
// between two entries silently merges them into one "a\" \"b"-shaped
// chunk under the lenient parser, which is exactly the kind of mistake
// worth erroring on loudly (it produces a garbage binary/route name
// otherwise, not an empty or missing one, so nothing else downstream
// would catch it either).
func ParseArray(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, fmt.Errorf(`expected an array like ["a", "b"], got %q`, raw)
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil, nil
	}
	parts := strings.Split(inner, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue // trailing comma
		}
		s, err := strconv.Unquote(p)
		if err != nil {
			return nil, fmt.Errorf(
				"malformed array element %s (missing a comma between two entries?): %w", p, err)
		}
		out = append(out, s)
	}
	return out, nil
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
