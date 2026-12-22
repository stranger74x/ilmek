// Package framing reads and writes LSP's Content-Length delimited message
// framing over stdio, and provides a Pump that copies frames from a reader
// to a writer through a caller-supplied byte-rewriting hook - recomputing
// Content-Length whenever the rewrite changes the body length, exactly as
// called out in the design (headers must never go stale after a rewrite).
package framing

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Limits on what ReadMessage accepts. One side of the pipe is a language
// server running in a container, which is not trusted: without limits a
// header line that never ends, or a huge Content-Length, would make this
// process eat memory. Real headers are a few dozen bytes, and real
// messages (a full semantic-tokens answer, a big didOpen) are far below
// the body limit. Vars so tests can lower them.
var (
	maxHeaderLine = 8 << 10
	maxHeaders    = 32
	maxBodyBytes  = 256 << 20
)

// readHeaderLine reads one '\n'-terminated header line with a limit on its
// length. On the common path (the line fits in r's buffer), it returns the
// slice directly without allocating.
func readHeaderLine(r *bufio.Reader) ([]byte, error) {
	chunk, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		if len(chunk) > maxHeaderLine {
			return nil, fmt.Errorf("header line over %d bytes", maxHeaderLine)
		}
		return chunk, err
	}
	line := make([]byte, len(chunk), min(len(chunk)*2, maxHeaderLine+1))
	copy(line, chunk)
	for {
		if len(line) > maxHeaderLine {
			return nil, fmt.Errorf("header line over %d bytes", maxHeaderLine)
		}
		chunk, err = r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxHeaderLine {
			return nil, fmt.Errorf("header line over %d bytes", maxHeaderLine)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue // a longer line than the buffer: keep reading, within the limit
		}
		return line, err
	}
}

const contentLengthHeader = "content-length:"

func hasContentLengthPrefix(line []byte) bool {
	if len(line) < len(contentLengthHeader) {
		return false
	}
	for i := 0; i < len(contentLengthHeader); i++ {
		c := line[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != contentLengthHeader[i] {
			return false
		}
	}
	return true
}

// ReadMessage reads one Content-Length delimited message from r and returns
// its raw body bytes (headers stripped). Returns io.EOF when the stream is
// cleanly closed before any header bytes are read. A stream that ends in
// the middle of a message, header or body, is io.ErrUnexpectedEOF: the
// sender was cut off, which is not the same as having nothing more to say.
func ReadMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	sawHeader := false // any byte of this message has been read
	headers := 0
	for {
		line, err := readHeaderLine(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(line) == 0 && !sawHeader {
					return nil, io.EOF
				}
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		sawHeader = true
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			break // blank line ends the header block
		}
		headers++
		if headers > maxHeaders {
			return nil, fmt.Errorf("too many header lines (limit %d)", maxHeaders)
		}
		if hasContentLengthPrefix(line) {
			v := bytes.TrimSpace(line[len(contentLengthHeader):])
			n, err := strconv.Atoi(string(v))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("bad Content-Length header %q", v)
			}
			contentLength = n
		}
		// other headers (e.g. Content-Type) are ignored/dropped; no LSP
		// implementation in practice relies on anything but Content-Length.
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("message with no Content-Length header")
	}
	if contentLength > maxBodyBytes {
		return nil, fmt.Errorf("message of %d bytes is over the %d byte limit", contentLength, maxBodyBytes)
	}
	if contentLength == 0 {
		return nil, nil
	}
	// For messages up to 1 MiB, read directly into a single exact-sized slice
	// (avoiding bytes.Buffer.ReadFrom's 2x growth on the final EOF check).
	// Above 1 MiB, read progressively so an untrusted header claim never
	// allocates a huge buffer up front.
	const directReadLimit = 1 << 20
	if contentLength <= directReadLimit {
		body := make([]byte, contentLength)
		if _, err := io.ReadFull(r, body); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF // the header promised more than came
			}
			return nil, err
		}
		return body, nil
	}
	var body bytes.Buffer
	body.Grow(directReadLimit)
	if _, err := io.CopyN(&body, r, int64(contentLength)); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF // the header promised more than came
		}
		return nil, err
	}
	return body.Bytes(), nil
}

// WriteMessage writes body to w with a freshly computed Content-Length
// header, matching the wire format LSP expects.
func WriteMessage(w io.Writer, body []byte) error {
	var hdr [64]byte
	return writeMessageWithBuf(w, body, &hdr)
}

func writeMessageWithBuf(w io.Writer, body []byte, hdr *[64]byte) error {
	h := append(hdr[:0], "Content-Length: "...)
	h = strconv.AppendInt(h, int64(len(body)), 10)
	h = append(h, "\r\n\r\n"...)
	if _, err := w.Write(h); err != nil {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	_, err := w.Write(body)
	return err
}

// RewriteFunc transforms one message body, e.g. translating file:// URIs.
type RewriteFunc func(body []byte) []byte

// Pump copies framed messages from src to dst, passing every body through
// rewrite before re-framing it with a recomputed Content-Length. It runs
// until src is exhausted or an error occurs.
//
// onErr is called for any non-EOF error (typically just logged - a single
// malformed frame shouldn't necessarily be fatal to the whole session, but
// in practice a framing error means the stream is desynced and the caller
// should treat the pump as finished).
func Pump(src io.Reader, dst io.Writer, rewrite RewriteFunc, onErr func(error)) {
	r := bufio.NewReader(src)
	w := bufio.NewWriter(dst)
	var hdr [64]byte
	for {
		body, err := ReadMessage(r)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				onErr(err)
			}
			return
		}
		newBody := rewrite(body)
		if err := writeMessageWithBuf(w, newBody, &hdr); err != nil {
			onErr(err)
			return
		}
		if err := w.Flush(); err != nil {
			onErr(err)
			return
		}
	}
}
