//go:build !release

package agent

// HasEmbedded reports whether this binary carries embedded in-container agents.
func HasEmbedded() bool { return false }

// EmbeddedArches returns the Linux container architectures embedded in this binary.
func EmbeddedArches() []string { return nil }

// EmbeddedHash returns ErrNoEmbeddedAgent in non-release builds.
func EmbeddedHash(string) (string, error) { return "", ErrNoEmbeddedAgent }

// EmbeddedBinary returns ErrNoEmbeddedAgent in non-release builds.
func EmbeddedBinary(string) ([]byte, error) { return nil, ErrNoEmbeddedAgent }
