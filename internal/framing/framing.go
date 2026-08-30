// Package framing reads and writes LSP's Content-Length delimited message
// framing over stdio, and provides a Pump that copies frames from a reader
// to a writer through a caller-supplied byte-rewriting hook - recomputing
// Content-Length whenever the rewrite changes the body length, exactly as
// called out in the design (headers must never go stale after a rewrite).
package framing

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ReadMessage reads one Content-Length delimited message from r and returns
// its raw body bytes (headers stripped). Returns io.EOF when the stream is
// cleanly closed before any header bytes are read.
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if err == io.EOF && line == "" {
				return nil, io.EOF
			}
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break // blank line ends the header block
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			v := strings.TrimSpace(line[len("content-length:"):])
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("bad Content-Length header %q: %w", v, err)
			}
			contentLength = n
		}
		// other headers (e.g. Content-Type) are ignored/dropped; no LSP
		// implementation in practice relies on anything but Content-Length.
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("message with no Content-Length header")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return body, nil
}

// WriteMessage writes body to w with a freshly computed Content-Length
// header, matching the wire format LSP expects.
func WriteMessage(w io.Writer, body []byte) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Content-Length: %d\r\n\r\n", len(body))
	buf.Write(body)
	_, err := w.Write(buf.Bytes())
	return err
}

// RewriteFunc transforms one message body, e.g. translating file:// URIs.
type RewriteFunc func(body []byte) []byte

// Pump copies framed messages from src to dst, passing every body through
// rewrite before re-framing it with a recomputed Content-Length. It runs
// until src is exhausted or an error occurs, then closes done.
//
// onErr is called for any non-EOF error (typically just logged - a single
// malformed frame shouldn't necessarily be fatal to the whole session, but
// in practice a framing error means the stream is desynced and the caller
// should treat the pump as finished).
func Pump(src io.Reader, dst io.Writer, rewrite RewriteFunc, onErr func(error)) {
	r := bufio.NewReader(src)
	for {
		body, err := ReadMessage(r)
		if err != nil {
			if err != io.EOF {
				onErr(err)
			}
			return
		}
		newBody := rewrite(body)
		if err := WriteMessage(dst, newBody); err != nil {
			onErr(err)
			return
		}
	}
}
