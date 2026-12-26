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
	"unicode/utf8"
	"unsafe"

	"github.com/stranger74x/ilmek/internal/pathmap"
	"github.com/stranger74x/ilmek/internal/trace"
)

// marker is what we scan for: an opening quote directly followed by the
// file:// scheme. Every legitimate occurrence of file:// in LSP JSON is the
// start of a quoted URI string, so anchoring on the preceding quote lets us
// hand the whole quoted literal to encoding/json for decoding.
//
// The quote byte alone is not proof of an opening quote, though: the tail
// of an escaped quote (\") inside some other string has the same byte. A
// language server's log line like `directory=\"file:///x\"` or a source
// file's own `url := \"file:///x\"` contains exactly `\"file://`. Taking
// that for the start of a URI string would swallow the rest of the
// enclosing string as a "path" (see isEscapedQuote).
var marker = []byte(`"file://`)

// Direction selects which way translation goes.
type Direction int

const (
	// ToContainer rewrites editor->LSP traffic (outgoing into the container).
	ToContainer Direction = iota
	// ToHost rewrites LSP->editor traffic (incoming out of the container).
	ToHost
)

// firstToContainerMessage tracks whether Body has already processed this
// process's first ToContainer message, i.e. the initialize request. A
// package-level variable is safe here specifically because of this
// project's process model: each running shim is exec'd directly by the
// editor as its own OS process and handles exactly one LSP session start
// to finish - unlike a long-lived multi-session server, there is no other
// session in this process to accidentally share the flag with.
var firstToContainerMessage = true

// maxRetainedBuf caps how large a Rewriter's reusable scratch buffer stays
// between messages so a single multi-megabyte message does not pin memory for
// the rest of the session.
const maxRetainedBuf = 1 << 20

// Rewriter translates file:// URIs (and initialize's processId/rootPath on the
// first ToContainer message) for one direction of one LSP session, reusing its
// scratch buffer across messages. Not safe for concurrent use: each pump
// direction should own its own Rewriter.
type Rewriter struct {
	m                pathmap.Mapper
	firstToContainer bool
	out              bytes.Buffer
}

// NewRewriter creates a per-session Rewriter bound to m.
func NewRewriter(m pathmap.Mapper) *Rewriter {
	return &Rewriter{m: m, firstToContainer: true}
}

// Body rewrites body in direction dir, reusing the Rewriter's scratch buffer.
// The returned slice is valid until the next call to Body on this Rewriter.
func (rw *Rewriter) Body(body []byte, dir Direction) []byte {
	body = rw.rewriteURIs(body, dir)
	if dir == ToContainer && rw.firstToContainer {
		rw.firstToContainer = false
		body = rewriteRootPath(StripProcessID(body, dir), &rw.m)
	}
	return body
}

func (rw *Rewriter) rewriteURIs(body []byte, dir Direction) []byte {
	if idx := bytes.Index(body, marker); idx >= 0 {
		return rewriteURIs(body, &rw.m, dir, idx, &rw.out)
	}
	return body
}

// Body rewrites every file:// URI found in a raw JSON-RPC message body.
// A body with nothing to rewrite is returned as it is, not copied: most of
// the bytes that pass through (completion lists, semantic tokens) hold no
// URI at all, and they can be large.
//
// On the first ToContainer message only, it also fixes two fields of the
// initialize request: processId is nulled (see StripProcessID) and rootPath
// is translated (see rewriteRootPath) - folded in here, rather than left as
// separate calls the caller has to remember to wire up, so every existing
// call site gets the fix automatically.
func Body(body []byte, m pathmap.Mapper, dir Direction) []byte {
	if idx := bytes.Index(body, marker); idx >= 0 {
		var out bytes.Buffer
		body = rewriteURIs(body, &m, dir, idx, &out)
	}
	if dir == ToContainer && firstToContainerMessage {
		firstToContainerMessage = false
		body = rewriteRootPath(StripProcessID(body, dir), &m)
	}
	return body
}

// rewriteURIs is the scan behind Body: it finds every quoted file:// URI
// and translates it, copying everything else as it is. If no URI in body
// actually changes (e.g. every match is escaped or outside the mapping),
// body is returned untouched without allocating.
func rewriteURIs(body []byte, m *pathmap.Mapper, dir Direction, firstIdx int, out *bytes.Buffer) []byte {
	changedAny := false
	i := 0    // start of the part of body not yet written to out
	from := 0 // where to resume searching for the next marker
	idx := firstIdx
	for {
		if idx < 0 {
			if !changedAny {
				return body
			}
			out.Write(body[i:])
			break
		}
		start := from + idx // index of the candidate opening quote

		if isEscapedQuote(body, start) {
			// Tail of a \" escape inside another string, not the start
			// of a URI string. Leave it alone and keep looking.
			from = start + 1
			idx = bytes.Index(body[from:], marker)
			continue
		}

		end, ok := findStringEnd(body, start+1) // index of the closing quote
		if !ok {
			// Malformed/truncated JSON - bail out and leave the remainder
			// untouched rather than risk mangling it further.
			if !changedAny {
				return body
			}
			out.Write(body[i:])
			break
		}

		literal := body[start : end+1] // includes both quotes
		uri, plain, valid := decodeJSONString(literal)
		if !valid || (!plain && pathmap.HasControlChars(uri)) {
			// Not a valid JSON string, or text that is clearly not a URI
			// (a real one never carries a raw newline/tab/NUL) - pass
			// through unchanged rather than guessing.
			from = end + 1
			idx = bytes.Index(body[from:], marker)
			continue
		}
		if prefix, head, tail, changed := rewriteURI(uri, m, dir); changed {
			if !changedAny {
				if out.Cap() > maxRetainedBuf {
					*out = bytes.Buffer{}
				} else {
					out.Reset()
				}
				if out.Cap() < len(body)+64 {
					out.Grow(len(body) + 64)
				}
				changedAny = true
			}
			out.Write(body[i:start])
			before := out.Len()
			writeJSONStringParts(out, prefix, head, tail)
			if trace.On {
				trace.Logf("%s %s -> %s", dirName(dir), literal, out.Bytes()[before:])
			}
			i = end + 1
		}
		from = end + 1
		idx = bytes.Index(body[from:], marker)
	}
	return out.Bytes()
}

// decodeJSONString decodes a JSON string literal (including quotes), using a
// zero-allocation, zero-reflection fast path for plain UTF-8 literals without
// escapes or control characters. The returned string may alias literal when
// plain is true, so callers must not mutate literal or retain the string past
// literal's lifetime.
func decodeJSONString(literal []byte) (string, bool, bool) {
	if len(literal) < 2 || literal[0] != '"' || literal[len(literal)-1] != '"' {
		return "", false, false
	}
	inner := literal[1 : len(literal)-1]
	hasHigh := false
	for _, b := range inner {
		if b < 0x20 || b == 0x7f || b == '\\' || b == '"' {
			s, ok := decodeEscapedJSONString(literal)
			return s, false, ok
		}
		if b >= 0x80 {
			hasHigh = true
		}
	}
	if hasHigh && !utf8.Valid(inner) {
		s, ok := decodeEscapedJSONString(literal)
		return s, false, ok
	}
	return unsafe.String(unsafe.SliceData(inner), len(inner)), true, true //nolint:gosec // G103: read-only transient view of body during rewriteURIs
}

func decodeEscapedJSONString(literal []byte) (string, bool) {
	var s string
	if err := json.Unmarshal(literal, &s); err != nil {
		return "", false
	}
	return s, true
}

func isPlainJSONStringPart(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b == 0x7f || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			return false
		}
		if b == 0xe2 && i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xa8 || s[i+2] == 0xa9) {
			// U+2028 / U+2029 are escaped by json.Marshal.
			return false
		}
	}
	return utf8.ValidString(s)
}

// writeJSONStringParts writes prefix+head+tail as a JSON string literal directly
// into out, avoiding intermediate string/slice allocations on the common ASCII path.
func writeJSONStringParts(out *bytes.Buffer, prefix, head, tail string) {
	if isPlainJSONStringPart(prefix) && isPlainJSONStringPart(head) && isPlainJSONStringPart(tail) {
		out.WriteByte('"')
		out.WriteString(prefix)
		out.WriteString(head)
		out.WriteString(tail)
		out.WriteByte('"')
		return
	}
	encoded, err := json.Marshal(prefix + head + tail)
	if err != nil {
		// a plain Go string; Marshal on a string cannot fail.
		panic(err)
	}
	out.Write(encoded)
}

// isEscapedQuote reports whether the quote at body[at] is escaped, i.e.
// preceded by an odd number of backslashes. (An even number means the
// backslashes escape each other and the quote itself is real.) Valid JSON
// never has a backslash outside a string, and a genuine opening quote
// follows ':', ',', '[', '{' or whitespace, so a backslash run directly
// before a quote can only belong to a string's own escapes.
func isEscapedQuote(body []byte, at int) bool {
	n := 0
	for j := at - 1; j >= 0 && body[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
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
// literal ready to splice back into the message. It reports false when
// there is nothing to translate; the caller then keeps the original bytes.
//
// Only the part of the path the mapper replaced is written fresh. The
// rest keeps the spelling the sender gave it: LSP clients and servers
// disagree about which characters to percent-encode (a Go server writes
// "(" as %28, an editor leaves it alone), and changing it would hand either
// side a URI that is not what it sent.
func rewriteURI(uri string, m *pathmap.Mapper, dir Direction) (prefix, head, tail string, changed bool) {
	const scheme = "file://"
	prefix = scheme
	rawPath := strings.TrimPrefix(uri, scheme)
	if len(rawPath) > 9 && rawPath[9] == '/' && strings.EqualFold(rawPath[:9], "localhost") {
		prefix = uri[:len(scheme)+9]
		rawPath = rawPath[9:]
	}

	path, offs := decodePercent(rawPath)

	// A raw newline, tab or NUL (possible here through %0A and friends) is
	// not part of any real path: the URI is text, not a reference to a file.
	// Leave it exactly as it came, and never hand it on as a path.
	if offs != nil && pathmap.HasControlChars(path) {
		return "", "", "", false
	}

	var (
		pHead  string
		strip  int
		full   string
		isFull bool
	)
	if dir == ToContainer {
		pHead, strip, full, isFull, changed = m.ToContainerPrefix(path)
	} else {
		pHead, strip, full, isFull, changed = m.ToHostPrefix(path)
	}
	if !changed {
		return "", "", "", false
	}

	if !isFull {
		head = pHead
		if offs == nil {
			tail = rawPath[strip:]
		} else {
			tail = rawPath[offs[strip]:]
		}
	} else {
		// What the two paths still share at the end was not touched by the
		// mapper (it replaces a leading part): keep its original spelling.
		keep := commonSuffixLen(path, full)
		if offs == nil {
			tail = rawPath[len(path)-keep:]
		} else {
			tail = rawPath[offs[len(path)-keep]:]
		}
		head = full[:len(full)-keep]
	}
	if needsPercentEncode(head) {
		head = encodePercent(head)
	}

	return prefix, head, tail, true
}

func needsPercentEncode(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isPathSafe(s[i]) {
			return true
		}
	}
	return false
}

// commonSuffixLen is the length of the longest common ending of a and b.
func commonSuffixLen(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}

// decodePercent un-percent-encodes a URI path just enough to run prefix
// matching against plain filesystem paths. When anything was percent-
// encoded it also returns offs, where offs[i] is the index in raw at which
// decoded byte i starts (and offs[len(path)] is len(raw)); without any
// percent sign offs is nil, since both strings are then the same.
func decodePercent(raw string) (path string, offs []int) {
	if !strings.Contains(raw, "%") {
		return raw, nil
	}
	var b strings.Builder
	b.Grow(len(raw))
	offs = make([]int, 0, len(raw)+1)
	for i := 0; i < len(raw); i++ {
		offs = append(offs, i)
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
	offs = append(offs, len(raw))
	return b.String(), offs
}

// encodePercent percent-encodes path, keeping the common unreserved and
// path-safe characters literal.
func encodePercent(path string) string {
	var b strings.Builder
	b.Grow(len(path) + 8)
	for i := 0; i < len(path); i++ {
		c := path[i]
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

// processIDMarker anchors the scan on the "processId" key. Per the LSP
// spec this field only ever appears once, inside InitializeParams, so no
// method/message-type check is needed before rewriting it - if the marker
// is present at all, it's the field we want.
var processIDMarker = []byte(`"processId"`)

// StripProcessID rewrites the initialize request's processId field to
// null before the request reaches the LSP server running in the
// container.
//
// The editor's PID is meaningless inside the container's PID namespace -
// the container can't see it. Servers that don't care about this are
// unaffected (gopls, marksman, tombi, golangci-lint-langserver all ignore
// processId once past initialize). But most Node-based servers, built on
// vscode-languageserver (yaml-language-server, bash-language-server, and
// others), poll process.kill(processId, 0) periodically as a liveness
// check on the client. Since that PID doesn't exist in the container's
// namespace, the check fails, the library concludes its client has died,
// and it calls process.exit(1) on itself within a few seconds - silently,
// no signal, no stderr, nothing an external observer can see. Setting
// processId to null is the spec-sanctioned way to say "don't run this
// check": the adapter itself already owns the LSP process's lifecycle
// inside the container, so the check is both meaningless and actively
// harmful here.
//
// Only applied ToContainer: processId is a property of the editor's
// outgoing initialize request, never of anything the server sends back.
func StripProcessID(body []byte, dir Direction) []byte {
	if dir != ToContainer {
		return body
	}

	for from := 0; from < len(body); {
		idx := bytes.Index(body[from:], processIDMarker)
		if idx < 0 {
			return body
		}
		start := from + idx
		if isEscapedQuote(body, start) {
			from = start + 1
			continue
		}
		i := skipJSONSpace(body, start+len(processIDMarker))
		if i >= len(body) || body[i] != ':' {
			from = start + len(processIDMarker)
			continue
		}
		i = skipJSONSpace(body, i+1)

		valueStart := i
		valueEnd, ok := findScalarEnd(body, i)
		if !ok {
			return body
		}
		if bytes.Equal(body[valueStart:valueEnd], []byte("null")) {
			return body
		}
		if trace.On {
			trace.Logf("initialize: processId %s set to null", body[valueStart:valueEnd])
		}
		out := make([]byte, 0, len(body)-(valueEnd-valueStart)+4)
		out = append(out, body[:valueStart]...)
		out = append(out, "null"...)
		return append(out, body[valueEnd:]...)
	}
	return body
}

// dirName is a Direction as the trace shows it.
func dirName(dir Direction) string {
	if dir == ToContainer {
		return "to-container"
	}
	return "to-host"
}

// rootPathMarker anchors the scan on the "rootPath" key.
var rootPathMarker = []byte(`"rootPath"`)

// rewriteRootPath translates the initialize request's rootPath, the plain
// path (not a URI) that older clients send next to rootUri and that some
// servers still read - Helix sends it for pyright, by its own comment. It is
// the one host path in a message that the file:// scan cannot see. Only a
// string that the mapper actually changes is touched; null, a missing key or
// a path outside the project stay as they are.
func rewriteRootPath(body []byte, m *pathmap.Mapper) []byte {
	for from := 0; from < len(body); {
		idx := bytes.Index(body[from:], rootPathMarker)
		if idx < 0 {
			return body
		}
		start := from + idx
		if isEscapedQuote(body, start) {
			from = start + 1
			continue
		}
		i := skipJSONSpace(body, start+len(rootPathMarker))
		if i >= len(body) || body[i] != ':' {
			from = start + len(rootPathMarker)
			continue
		}
		i = skipJSONSpace(body, i+1)
		if i >= len(body) || body[i] != '"' {
			return body // null (or not a string): nothing to translate
		}
		end, ok := findStringEnd(body, i+1)
		if !ok {
			return body
		}
		var path string
		if json.Unmarshal(body[i:end+1], &path) != nil || pathmap.HasControlChars(path) {
			return body
		}
		mapped := m.ToContainer(path)
		if mapped == path {
			return body
		}
		quoted, err := json.Marshal(mapped)
		if err != nil {
			return body
		}
		trace.Logf("initialize: rootPath %q -> %q", path, mapped)
		out := make([]byte, 0, len(body)+len(quoted))
		out = append(out, body[:i]...)
		out = append(out, quoted...)
		return append(out, body[end+1:]...)
	}
	return body
}

// skipJSONSpace advances past JSON's insignificant whitespace (space, tab,
// newline, carriage return).
func skipJSONSpace(body []byte, i int) int {
	for i < len(body) {
		switch body[i] {
		case ' ', '\t', '\n', '\r':
			i++
			continue
		}
		break
	}
	return i
}

// findScalarEnd returns the end index (exclusive) of a bare JSON scalar
// starting at from - i.e. the index of the first byte that terminates it:
// ',', '}', or whitespace. processId's value is always integer|null per
// spec, so this never needs to handle strings, objects, or arrays; a plain
// byte-class scan is enough.
func findScalarEnd(body []byte, from int) (int, bool) {
	i := from
	for i < len(body) {
		switch body[i] {
		case ',', '}', ' ', '\t', '\n', '\r':
			if i == from {
				return 0, false // empty value; malformed
			}
			return i, true
		}
		i++
	}
	return 0, false
}
