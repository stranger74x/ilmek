// Package rewrite rewrites host/container paths inside raw LSP JSON-RPC
// message bodies.
//
// A full JSON-parse-mutate-reserialize approach was deliberately rejected:
// LSP has dozens of message shapes and URIs show up at many different JSON
// paths (textDocument.uri, rootUri, workspaceFolders[].uri, Location.uri,
// definition results, codeAction edits, etc). Structurally walking all of
// them is a moving target as the protocol grows, and reserializing risks
// subtly changing byte-for-byte content editors sometimes compare against.
//
// The practical alternative: LSP URIs are always JSON string literals of
// the form "file:///abs/path...", so we find every JSON string that starts
// with file:// and rewrite only its path portion in place, leaving the rest
// of the document byte-identical.
//
// Finding "every JSON string" correctly means locating its *true* closing
// quote, not just the next '"' byte: JSON string escaping lets a string
// contain an escaped quote (\") or an escaped backslash (\\), either of
// which would fool a naive "search for the next quote" scan into cutting
// the URI short (or running past the real end) and corrupting the message.
// So boundaries are found with an escape-aware scan, and the string content
// itself is decoded/re-encoded with encoding/json - which already
// implements JSON string escaping correctly - rather than a hand-rolled
// unescaper.
package rewrite

import (
	"bytes"
	"encoding/json"
	"strings"

	"lsp-adapter/internal/pathmap"
)

// marker is what we scan for: an opening quote directly followed by the
// file:// scheme. Every legitimate occurrence of file:// in LSP JSON is the
// start of a quoted URI string, so anchoring on the preceding quote is safe
// and lets us hand the whole quoted literal to encoding/json for decoding.
var marker = []byte(`"file://`)

// Direction selects which way translation goes.
type Direction int

const (
	// ToContainer rewrites editor->LSP traffic (outgoing into the container).
	ToContainer Direction = iota
	// ToHost rewrites LSP->editor traffic (incoming out of the container).
	ToHost
)

// Body rewrites every file:// URI found in a raw JSON-RPC message body.
func Body(body []byte, m pathmap.Mapper, dir Direction) []byte {
	var out bytes.Buffer
	i := 0
	for {
		idx := bytes.Index(body[i:], marker)
		if idx < 0 {
			out.Write(body[i:])
			break
		}
		start := i + idx // index of the opening quote

		end, ok := findStringEnd(body, start+1) // index of the closing quote
		if !ok {
			// Malformed/truncated JSON - bail out and leave the remainder
			// untouched rather than risk mangling it further.
			out.Write(body[i:])
			break
		}

		out.Write(body[i:start])

		literal := body[start : end+1] // includes both quotes
		var uri string
		if err := json.Unmarshal(literal, &uri); err != nil {
			// Not actually a valid JSON string for some reason - pass
			// through unchanged rather than guessing.
			out.Write(literal)
		} else {
			out.Write(rewriteURI(uri, m, dir))
		}

		i = end + 1
	}
	return out.Bytes()
}

// findStringEnd returns the index of the unescaped closing '"' for a JSON
// string whose content starts at from (i.e. body[from-1] == '"'), honoring
// backslash escaping (a backslash always escapes exactly the next byte).
func findStringEnd(body []byte, from int) (int, bool) {
	for i := from; i < len(body); i++ {
		switch body[i] {
		case '\\':
			i++ // skip the escaped byte, whatever it is
		case '"':
			return i, true
		}
	}
	return 0, false
}

// rewriteURI decodes a full "file://..." URI, translates its path per the
// H/C/R mapper, and returns a freshly JSON-encoded (quoted, escaped)
// literal ready to splice back into the message.
func rewriteURI(uri string, m pathmap.Mapper, dir Direction) []byte {
	const scheme = "file://"
	rawPath := strings.TrimPrefix(uri, scheme)

	path, wasEncoded := decodePercent(rawPath)

	var newPath string
	if dir == ToContainer {
		newPath = m.ToContainer(path)
	} else {
		newPath = m.ToHost(path)
	}

	newURI := scheme + encodePercent(newPath, wasEncoded)

	encoded, err := json.Marshal(newURI)
	if err != nil {
		// newURI is a plain Go string; Marshal on a string cannot fail.
		panic(err)
	}
	return encoded
}

// decodePercent un-percent-encodes a URI path just enough to run prefix
// matching against plain filesystem paths. It reports whether any
// percent-encoding was actually present so encodePercent can decide whether
// to re-encode (most paths have none, and skipping the round trip keeps
// untouched bytes untouched).
func decodePercent(raw string) (path string, wasEncoded bool) {
	if !strings.Contains(raw, "%") {
		return raw, false
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '%' && i+2 < len(raw) {
			if hi, ok := hexVal(raw[i+1]); ok {
				if lo, ok := hexVal(raw[i+2]); ok {
					b.WriteByte(hi<<4 | lo)
					i += 2
					continue
				}
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String(), true
}

func encodePercent(path string, wasEncoded bool) string {
	if !wasEncoded {
		return path
	}
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		c := path[i]
		// keep the common unreserved/path-safe set literal; percent-encode
		// the rest, matching what editors/LSP servers already emit.
		if isPathSafe(c) {
			b.WriteByte(c)
		} else {
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xF])
		}
	}
	return b.String()
}

func isPathSafe(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '/', '-', '_', '.', '~', ':', '@', '+', ',':
		return true
	}
	return false
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
