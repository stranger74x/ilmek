package proto

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRunRequestRoundTrip(t *testing.T) {
	for _, in := range []RunSpec{
		{Timeout: 5 * time.Second, Dir: "/ws/proj", Argv: []string{"goimports"}, Stdin: []byte("package main\n")},
		{Timeout: 250 * time.Millisecond, Dir: "/", Argv: []string{"black", "-q", "--stdin-filename", "/ws/ünï cödé.py", "-"}},
		{Timeout: time.Second, Dir: "/x", Argv: []string{"a", "", "b"}, Stdin: []byte{0, 1, 2, 0xff, '\n', 0}},
		{Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/pkg/ünï.go", Argv: []string{"fmt", "-w", "{file}"}, Stdin: []byte("package x\n")},
	} {
		got, err := DecodeRun(EncodeRun(in))
		if err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if got.Timeout != in.Timeout || got.Dir != in.Dir || got.CopyOf != in.CopyOf || !reflect.DeepEqual(got.Argv, in.Argv) || !bytes.Equal(got.Stdin, in.Stdin) {
			t.Errorf("got %+v, want %+v", got, in)
		}
	}
}

func TestDecodeRunRejectsWhatIsWrong(t *testing.T) {
	good := RunSpec{Timeout: time.Second, Dir: "/ws", Argv: []string{"fmt"}, Stdin: []byte("x")}
	for name, spec := range map[string]RunSpec{
		"no time":            {Timeout: 0, Dir: "/ws", Argv: []string{"fmt"}},
		"too much time":      {Timeout: MaxRunTimeout + time.Second, Dir: "/ws", Argv: []string{"fmt"}},
		"a relative dir":     {Timeout: time.Second, Dir: "ws", Argv: []string{"fmt"}},
		"no dir":             {Timeout: time.Second, Dir: "", Argv: []string{"fmt"}},
		"no command":         {Timeout: time.Second, Dir: "/ws", Argv: nil},
		"an empty command":   {Timeout: time.Second, Dir: "/ws", Argv: []string{"", "x"}},
		"too many arguments": {Timeout: time.Second, Dir: "/ws", Argv: make([]string, MaxArgs+1)},
		"an argument too long": {Timeout: time.Second, Dir: "/ws",
			Argv: []string{"fmt", strings.Repeat("a", MaxArgLen+1)}},
		"a dir too long":             {Timeout: time.Second, Dir: "/" + strings.Repeat("a", MaxPathLen), Argv: []string{"fmt"}},
		"a relative file to copy":    {Timeout: time.Second, Dir: "/ws", CopyOf: "pkg/a.go", Argv: []string{"fmt", "{file}"}},
		"a copy with no {file}":      {Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/a.go", Argv: []string{"fmt", "-w"}},
		"{file} only as the command": {Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/a.go", Argv: []string{"{file}"}},
		"a file path too long":       {Timeout: time.Second, Dir: "/ws", CopyOf: "/" + strings.Repeat("a", MaxPathLen), Argv: []string{"fmt", "{file}"}},
	} {
		if spec.Argv != nil && spec.Argv[0] == "" && name == "too many arguments" {
			spec.Argv[0] = "fmt"
		}
		if _, err := DecodeRun(EncodeRun(spec)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	whole := EncodeRun(good)
	for n := 0; n < len(whole)-1; n++ { // every truncation that cuts into the command line
		if _, err := DecodeRun(whole[:n]); err == nil && n < len(whole)-len(good.Stdin) {
			t.Fatalf("a body cut to %d of %d bytes was accepted", n, len(whole))
		}
	}
}

func TestRunResultRoundTrip(t *testing.T) {
	for _, exit := range []int32{0, 1, 2, 137, -1} {
		payload := EncodeRunResult(exit, []byte("out\n"), []byte("err"))
		gotExit, out, errOut, err := DecodeRunResult(payload)
		if err != nil || gotExit != int(exit) || string(out) != "out\n" || string(errOut) != "err" {
			t.Errorf("exit %d: %d %q %q %v", exit, gotExit, out, errOut, err)
		}
	}
	// the lengths are claims: they are checked
	bad := EncodeRunResult(0, []byte("abc"), nil)
	binary.BigEndian.PutUint32(bad[4:8], 99)
	for name, p := range map[string][]byte{"short": {1, 2, 3}, "a lying length": bad} {
		if _, _, _, err := DecodeRunResult(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDecodeRunResultDoesNotAliasStderr(t *testing.T) {
	payload := EncodeRunResult(0, []byte("out"), []byte("err"))
	_, stdout, stderr, err := DecodeRunResult(payload)
	if err != nil {
		t.Fatal(err)
	}
	_ = append(stdout, []byte("XXX")...)
	if string(stderr) != "err" {
		t.Fatalf("appending to stdout corrupted stderr: got %q", stderr)
	}
}
