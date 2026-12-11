package agent

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNoEmbeddedAgent is returned by EmbeddedBinary when ilmek was built without
// the "release" build tag (for example via plain `go build` or `go install`).
var ErrNoEmbeddedAgent = errors.New("this ilmek binary was built without embedded agents (unsupported build; use `make build` or download a release binary)")

// UnsupportedArchError is returned when a container's architecture has no
// embedded agent binary.
type UnsupportedArchError struct {
	Arch string
}

func (e *UnsupportedArchError) Error() string {
	return fmt.Sprintf("unsupported container architecture %q (supported: amd64, arm64)", e.Arch)
}

// normalizeArch maps common OCI/uname architecture spellings to Go arch names.
func normalizeArch(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "amd64", "x86_64":
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	default:
		return strings.ToLower(strings.TrimSpace(s))
	}
}
