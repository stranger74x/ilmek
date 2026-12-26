//go:build release

package agent

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

// maxDecompressedAgentBytes bounds gzip decompression as basic hygiene.
const maxDecompressedAgentBytes = 32 << 20

//go:embed embedded/ilmek-agent-linux-amd64.gz
var embeddedAMD64Gz []byte

//go:embed embedded/ilmek-agent-linux-arm64.gz
var embeddedARM64Gz []byte

type cachedAgent struct {
	once     sync.Once
	data     []byte
	err      error
	hashOnce sync.Once
	hash     string
}

var (
	cachedAMD64 cachedAgent
	cachedARM64 cachedAgent
)

func (c *cachedAgent) get(gz []byte) ([]byte, error) {
	c.once.Do(func() {
		c.data, c.err = decompressGzip(gz)
	})
	return c.data, c.err
}

func (c *cachedAgent) getHash(gz []byte) string {
	c.hashOnce.Do(func() {
		c.hash = bytesHash(gz)
	})
	return c.hash
}

func decompressGzip(gz []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("opening embedded agent archive: %w", err)
	}
	defer r.Close()
	// Pre-size from the 4-byte little-endian gzip ISIZE trailer (clamped to
	// maxDecompressedAgentBytes) so decompression takes one allocation instead
	// of ~13 doubling reallocations.
	var buf bytes.Buffer
	if len(gz) >= 4 {
		hint := int(binary.LittleEndian.Uint32(gz[len(gz)-4:]))
		if hint > 0 && hint <= maxDecompressedAgentBytes {
			buf.Grow(hint + bytes.MinRead)
		}
	}
	if _, err := buf.ReadFrom(io.LimitReader(r, maxDecompressedAgentBytes+1)); err != nil {
		return nil, fmt.Errorf("decompressing embedded agent: %w", err)
	}
	data := buf.Bytes()
	if len(data) > maxDecompressedAgentBytes {
		return nil, fmt.Errorf("embedded agent exceeds %d byte limit", maxDecompressedAgentBytes)
	}
	return data, nil
}

// HasEmbedded reports whether this binary carries embedded in-container agents.
func HasEmbedded() bool { return true }

// EmbeddedArches returns the Linux container architectures embedded in this binary.
func EmbeddedArches() []string { return []string{"amd64", "arm64"} }

// EmbeddedHash returns a stable 12-hex content hash for arch's embedded agent
// without decompressing the gzip payload (for zero-decompression warm starts).
func EmbeddedHash(arch string) (string, error) {
	switch normalizeArch(arch) {
	case "amd64":
		return cachedAMD64.getHash(embeddedAMD64Gz), nil
	case "arm64":
		return cachedARM64.getHash(embeddedARM64Gz), nil
	default:
		return "", &UnsupportedArchError{Arch: arch}
	}
}

// EmbeddedBinary returns the static Linux agent executable for arch.
func EmbeddedBinary(arch string) ([]byte, error) {
	switch normalizeArch(arch) {
	case "amd64":
		return cachedAMD64.get(embeddedAMD64Gz)
	case "arm64":
		return cachedARM64.get(embeddedARM64Gz)
	default:
		return nil, &UnsupportedArchError{Arch: arch}
	}
}
