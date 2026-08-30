package framing

import (
	"bufio"
	"bytes"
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
