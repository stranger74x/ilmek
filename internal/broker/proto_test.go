package broker

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateContainer(t *testing.T) {
	valid := []string{"a", "my-container", "proj_1.dev", "ilmek-univ-abc123", strings.Repeat("a", MaxContainerLen)}
	for _, name := range valid {
		if err := ValidateContainer(name); err != nil {
			t.Errorf("ValidateContainer(%q) = %v, want nil", name, err)
		}
	}
	invalid := []string{
		"",
		"-privileged",
		"--user=root",
		".hidden",
		"_leading",
		"has space",
		"a/b",
		"a:b",
		"../etc",
		"bad\x00name",
		strings.Repeat("a", MaxContainerLen+1),
	}
	for _, name := range invalid {
		if err := ValidateContainer(name); err == nil {
			t.Errorf("ValidateContainer(%q) = nil, want error", name)
		}
	}
}

func TestValidateWorkdir(t *testing.T) {
	for _, dir := range []string{"", "/", "/workspaces/proj", "/tmp/a b"} {
		if err := ValidateWorkdir(dir); err != nil {
			t.Errorf("ValidateWorkdir(%q) = %v, want nil", dir, err)
		}
	}
	for _, dir := range []string{"relative", "foo/bar", "/bad\nline", "/bad\x00nul", "/" + strings.Repeat("a", MaxPathLen)} {
		if err := ValidateWorkdir(dir); err == nil {
			t.Errorf("ValidateWorkdir(%q) = nil, want error", dir)
		}
	}
}

func TestValidateArgv(t *testing.T) {
	if err := ValidateArgv([]string{"gopls", "-mode=stdio"}); err != nil {
		t.Fatalf("valid argv rejected: %v", err)
	}
	if err := ValidateArgv(nil); err == nil {
		t.Error("empty argv accepted")
	}
	if err := ValidateArgv([]string{""}); err == nil {
		t.Error("empty argv[0] accepted")
	}
	if err := ValidateArgv([]string{"gopls", "bad\x00arg"}); err == nil {
		t.Error("NUL byte in argv accepted")
	}
	tooMany := make([]string, MaxArgvCount+1)
	for i := range tooMany {
		tooMany[i] = "a"
	}
	if err := ValidateArgv(tooMany); err == nil {
		t.Error("oversized argv count accepted")
	}
	if err := ValidateArgv([]string{"gopls", strings.Repeat("x", MaxArgvBytes)}); err == nil {
		t.Error("oversized argv bytes accepted")
	}
}

func TestValidateFetchPath(t *testing.T) {
	clean, err := ValidateFetchPath("/usr/include/../include/stdio.h")
	if err != nil || clean != "/usr/include/stdio.h" {
		t.Fatalf("ValidateFetchPath = %q, %v", clean, err)
	}
	for _, bad := range []string{"", "/", "/../", "relative/path", "/bad\npath", "/bad\x00path", "/" + strings.Repeat("a", MaxPathLen)} {
		if _, err := ValidateFetchPath(bad); err == nil {
			t.Errorf("ValidateFetchPath(%q) = nil, want error", bad)
		}
	}
}

func TestJSONHeaderFraming(t *testing.T) {
	var buf bytes.Buffer
	in := Request{Version: ProtocolVersion, Op: OpInspect, Container: "my-ctr", NeedArch: true}
	if err := writeJSON(&buf, in); err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := readJSON(&buf, &out); err != nil {
		t.Fatal(err)
	}
	if out.Op != in.Op || out.Container != in.Container || !out.NeedArch {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", out, in)
	}

	// Unknown field must be rejected.
	var bad bytes.Buffer
	raw := []byte(`{"version":1,"op":"inspect","container":"c","extra":true}`)
	bad.Write([]byte{0, 0, 0, byte(len(raw))})
	bad.Write(raw)
	if err := readJSON(&bad, &out); err == nil {
		t.Error("unknown JSON field was accepted")
	}
}

func TestStreamFramingAndExitPayload(t *testing.T) {
	var buf bytes.Buffer
	if err := writeFrame(&buf, frameStdout, []byte("hello world")); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := readFrame(&buf)
	if err != nil || typ != frameStdout || string(payload) != "hello world" {
		t.Fatalf("readFrame = (%d, %q, %v)", typ, payload, err)
	}

	for _, tc := range []struct {
		code int
		msg  string
	}{
		{0, ""},
		{137, ""},
		{-1, "wait failed"},
	} {
		enc := encodeExitPayload(tc.code, tc.msg)
		code, msg, err := decodeExitPayload(enc)
		if err != nil || code != tc.code || msg != tc.msg {
			t.Errorf("exit round-trip (%d, %q) -> (%d, %q, %v)", tc.code, tc.msg, code, msg, err)
		}
	}
}
