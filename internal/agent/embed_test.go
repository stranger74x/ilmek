package agent

import (
	"bytes"
	"errors"
	"testing"
)

func TestNormalizeArch(t *testing.T) {
	for in, want := range map[string]string{
		"amd64":       "amd64",
		"AMD64\n":     "amd64",
		"x86_64":      "amd64",
		"arm64":       "arm64",
		"aarch64":     "arm64",
		"  AARCH64  ": "arm64",
		"riscv64":     "riscv64",
	} {
		if got := normalizeArch(in); got != want {
			t.Errorf("normalizeArch(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmbeddedBinaryContract(t *testing.T) {
	if !HasEmbedded() {
		if len(EmbeddedArches()) != 0 {
			t.Errorf("EmbeddedArches() = %v in non-release build", EmbeddedArches())
		}
		if _, err := EmbeddedBinary("amd64"); !errors.Is(err, ErrNoEmbeddedAgent) {
			t.Errorf("EmbeddedBinary = %v, want ErrNoEmbeddedAgent", err)
		}
		return
	}

	// Built with -tags release: both amd64 and arm64 must decompress to Linux ELF binaries.
	for _, arch := range []string{"amd64", "arm64", "x86_64", "aarch64"} {
		bin, err := EmbeddedBinary(arch)
		if err != nil {
			t.Fatalf("EmbeddedBinary(%q): %v", arch, err)
		}
		if len(bin) < 4 || !bytes.Equal(bin[:4], []byte{0x7f, 'E', 'L', 'F'}) {
			t.Errorf("EmbeddedBinary(%q) is not an ELF binary (len=%d)", arch, len(bin))
		}
	}
	var ua *UnsupportedArchError
	if _, err := EmbeddedBinary("riscv64"); !errors.As(err, &ua) || ua.Arch != "riscv64" {
		t.Errorf("EmbeddedBinary(riscv64) = %v, want *UnsupportedArchError", err)
	}
}
