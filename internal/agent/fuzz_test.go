package agent

import (
	"bytes"
	"reflect"
	"testing"
	"time"
)

// FuzzDecodeRun feeds the decoder of a run request anything at all. It must
// never panic, and what it accepts must obey every limit and survive being
// encoded and decoded again unchanged.
func FuzzDecodeRun(f *testing.F) {
	for _, s := range []runSpec{
		{Timeout: time.Second, Dir: "/ws", Argv: []string{"fmt"}},
		{Timeout: 5 * time.Second, Dir: "/ws/proj", Argv: []string{"black", "-q", "-"}, Stdin: []byte("x = 1\n")},
		{Timeout: time.Second, Dir: "/ws", CopyOf: "/ws/a.go", Argv: []string{"sed", "-i", "{file}"}, Stdin: []byte("x")},
	} {
		f.Add(encodeRun(s))
	}
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, body []byte) {
		spec, err := decodeRun(body)
		if err != nil {
			return
		}
		switch {
		case spec.Timeout <= 0 || spec.Timeout > maxRunTimeout:
			t.Fatalf("accepted a time limit of %v", spec.Timeout)
		case len(spec.Argv) == 0 || len(spec.Argv) > maxArgs || spec.Argv[0] == "":
			t.Fatalf("accepted a command line of %d arguments: %q", len(spec.Argv), spec.Argv)
		case spec.Dir == "" || spec.Dir[0] != '/' || len(spec.Dir) > maxPathLen:
			t.Fatalf("accepted the directory %q", spec.Dir)
		case spec.CopyOf != "" && (spec.CopyOf[0] != '/' || !anyArgHasFile(spec.Argv[1:])):
			t.Fatalf("accepted a copy of %q with the command line %q", spec.CopyOf, spec.Argv)
		}
		again, err := decodeRun(encodeRun(spec))
		if err != nil || again.Timeout != spec.Timeout || again.Dir != spec.Dir || again.CopyOf != spec.CopyOf ||
			!reflect.DeepEqual(again.Argv, spec.Argv) || !bytes.Equal(again.Stdin, spec.Stdin) {
			t.Fatalf("a request that was accepted does not survive a round trip: %+v, then %+v, %v", spec, again, err)
		}
	})
}

// FuzzDecodeRunResult is the one that matters most: a run result comes from the
// helper, and whatever runs in the container can be the helper. The lengths in
// it are claims; they must be checked, never trusted, and never panic.
func FuzzDecodeRunResult(f *testing.F) {
	f.Add(encodeRunResult(0, []byte("out\n"), []byte("err")))
	f.Add(encodeRunResult(-1, nil, nil))
	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, payload []byte) {
		exit, stdout, stderr, err := decodeRunResult(payload)
		if err != nil {
			return
		}
		if len(stdout)+len(stderr)+8 != len(payload) {
			t.Fatalf("%d + %d bytes of output from a payload of %d", len(stdout), len(stderr), len(payload))
		}
		again := encodeRunResult(int32(exit), stdout, stderr)
		if !bytes.Equal(again, payload) {
			t.Fatalf("a result that was accepted does not encode back to itself")
		}
	})
}
