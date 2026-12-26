package framing

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
)

func TestWriteReadRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if err := WriteMessage(&buf, body); err != nil {
		t.Fatal(err)
	}
	got, err := ReadMessage(bufio.NewReader(&buf))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Errorf("got %s, want %s", got, body)
	}
}

func TestPumpRecomputesContentLength(t *testing.T) {
	var src bytes.Buffer
	short := []byte(`{"uri":"file:///a"}`)
	if err := WriteMessage(&src, short); err != nil {
		t.Fatal(err)
	}

	var dst bytes.Buffer
	grow := func(body []byte) []byte {
		return bytes.Replace(body, []byte("/a"), []byte("/a/much/longer/path"), 1)
	}
	Pump(&src, &dst, grow, func(err error) { t.Fatal(err) })

	got, err := ReadMessage(bufio.NewReader(&dst))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"uri":"file:///a/much/longer/path"}`
	if string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestReadMessageLargeBody(t *testing.T) {
	// Bigger than the up-front allocation, to cover the growing path.
	body := bytes.Repeat([]byte("x"), 3<<20)
	var buf bytes.Buffer
	if err := WriteMessage(&buf, body); err != nil {
		t.Fatal(err)
	}
	got, err := ReadMessage(bufio.NewReader(&buf))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("a %d byte body came back as %d bytes", len(body), len(got))
	}
}

func TestReadMessageRejectsHugeContentLengthWithoutAllocating(t *testing.T) {
	// Regression test: the announced length used to be allocated up
	// front, so one header line from the container could claim gigabytes.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 2000000000\r\n\r\nx")))
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected a limit error, got %v", err)
	}
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 10<<20 {
		t.Errorf("rejecting the header allocated %d MB", grown>>20)
	}
}

func TestReadMessageBodyLimitIsConfigurable(t *testing.T) {
	old := maxBodyBytes
	maxBodyBytes = 10
	defer func() { maxBodyBytes = old }()

	if _, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 11\r\n\r\n01234567890"))); err == nil {
		t.Error("11 bytes should be over a 10 byte limit")
	}
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 10\r\n\r\n0123456789"))); err != nil {
		t.Errorf("10 bytes should be fine: %v", err)
	}
}

func TestReadMessageRejectsEndlessHeaderLine(t *testing.T) {
	// A header line that never ends must stop at the limit, not at
	// the end of memory.
	endless := io.MultiReader(strings.NewReader("Content-Length: "), strings.NewReader(strings.Repeat("9", 64<<10)))
	_, err := ReadMessage(bufio.NewReader(endless))
	if err == nil || !strings.Contains(err.Error(), "header line") {
		t.Fatalf("expected a header line error, got %v", err)
	}
}

func TestReadMessageRejectsTooManyHeaderLines(t *testing.T) {
	in := strings.Repeat("X-Junk: a\r\n", maxHeaders+1) + "Content-Length: 2\r\n\r\n{}"
	_, err := ReadMessage(bufio.NewReader(strings.NewReader(in)))
	if err == nil || !strings.Contains(err.Error(), "too many header lines") {
		t.Fatalf("expected a too many header lines error, got %v", err)
	}
}

func TestReadMessageRejectsNegativeContentLength(t *testing.T) {
	_, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: -5\r\n\r\n")))
	if err == nil || !strings.Contains(err.Error(), "Content-Length") {
		t.Fatalf("expected a bad Content-Length error, got %v", err)
	}
}

func TestReadMessageTruncatedBody(t *testing.T) {
	_, err := ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 10\r\n\r\nabc")))
	if err != io.ErrUnexpectedEOF {
		t.Fatalf("got %v, want io.ErrUnexpectedEOF", err)
	}
	// Nothing at all after the header is just as truncated, not a clean end.
	_, err = ReadMessage(bufio.NewReader(strings.NewReader("Content-Length: 10\r\n\r\n")))
	if err != io.ErrUnexpectedEOF {
		t.Fatalf("got %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestReadMessageLongButAllowedHeaderLine(t *testing.T) {
	// Longer than bufio's default buffer, shorter than the limit: an
	// unknown header with a long value must not break the message.
	in := "X-Long: " + strings.Repeat("a", 6000) + "\r\nContent-Length: 2\r\n\r\n{}"
	got, err := ReadMessage(bufio.NewReader(strings.NewReader(in)))
	if err != nil || string(got) != "{}" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// A reader may report the end of the stream as an error that wraps io.EOF.
// That is still the end, not a fault to report: a wrapped EOF must end the
// pump quietly, as the plain one does.
func TestPumpTreatsAWrappedEOFAsTheEnd(t *testing.T) {
	src := io.MultiReader(
		strings.NewReader("Content-Length: 2\r\n\r\n{}"),
		errReader{fmt.Errorf("the pipe closed: %w", io.EOF)},
	)
	var out bytes.Buffer
	Pump(src, &out, func(b []byte) []byte { return b }, func(err error) {
		t.Errorf("reported as a fault: %v", err)
	})
	if got := out.String(); got != "Content-Length: 2\r\n\r\n{}" {
		t.Errorf("forwarded %q", got)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// A stream that ends inside a header is a sender that was cut off, not one
// that is done: only an end before the first byte of a message is clean.
func TestReadMessageCutOffHeader(t *testing.T) {
	for _, in := range []string{
		"Content-Len",                         // in the middle of a line
		"Content-Length: 5\r\n",               // after a line, before the blank one
		"Content-Length: 5\r\nX-Other: 1\r\n", // the same, with a second header
	} {
		_, err := ReadMessage(bufio.NewReader(strings.NewReader(in)))
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%q: got %v, want io.ErrUnexpectedEOF", in, err)
		}
	}
	// Nothing at all is still the clean end.
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader(""))); err != io.EOF {
		t.Errorf("an empty stream: got %v, want io.EOF", err)
	}
}

// What a cut-off message does to a pump: it is reported, not swallowed.
func TestPumpReportsACutOffMessage(t *testing.T) {
	var got error
	Pump(strings.NewReader("Content-Length: 2\r\n\r\n{}Content-Length: 9\r\n"), io.Discard,
		func(b []byte) []byte { return b }, func(err error) { got = err })
	if !errors.Is(got, io.ErrUnexpectedEOF) {
		t.Errorf("reported %v, want io.ErrUnexpectedEOF", got)
	}
}

// Whatever the bytes are, ReadMessage returns (never panics), and what it
// returns as a message is as long as the header said.
func FuzzReadMessage(f *testing.F) {
	for _, seed := range []string{
		"Content-Length: 2\r\n\r\n{}",
		"content-length: 0\r\n\r\n",
		"Content-Length: 3\r\nContent-Type: x\r\n\r\nabc",
		"Content-Length: 99999999999999999999\r\n\r\n",
		"Content-Len",
		"\r\n\r\n",
		"Content-Length: -1\r\n\r\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		r := bufio.NewReader(bytes.NewReader(in))
		for i := 0; i < 8; i++ { // a few messages in a row, as a pump reads them
			body, err := ReadMessage(r)
			if err != nil {
				return
			}
			var framed bytes.Buffer
			if err := WriteMessage(&framed, body); err != nil {
				t.Fatal(err)
			}
			back, err := ReadMessage(bufio.NewReader(&framed))
			if err != nil || !bytes.Equal(back, body) {
				t.Fatalf("a message did not survive being written and read again: %v", err)
			}
		}
	})
}

func TestReadHeaderLineOverLimitWithLargeBufioReader(t *testing.T) {
	// A bufio.Reader larger than maxHeaderLine (8 KiB) must return an error,
	// never panic in make([]byte, len, cap), when a line exceeds maxHeaderLine.
	huge := bytes.Repeat([]byte("X"), maxHeaderLine+512)
	huge = append(huge, '\n')
	br := bufio.NewReaderSize(bytes.NewReader(huge), 64<<10)
	if _, err := ReadMessage(br); err == nil || !strings.Contains(err.Error(), "over") {
		t.Fatalf("got err = %v, want header line over limit error", err)
	}
}

func BenchmarkReadMessage(b *testing.B) {
	body := bytes.Repeat([]byte("a"), 64<<10)
	var wire bytes.Buffer
	_ = WriteMessage(&wire, body)
	raw := wire.Bytes()
	var br *bufio.Reader
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if br == nil {
			br = bufio.NewReader(bytes.NewReader(raw))
		} else {
			br.Reset(bytes.NewReader(raw))
		}
		if _, err := ReadMessage(br); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteMessage(b *testing.B) {
	body := bytes.Repeat([]byte("a"), 64<<10)
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := WriteMessage(io.Discard, body); err != nil {
			b.Fatal(err)
		}
	}
}
