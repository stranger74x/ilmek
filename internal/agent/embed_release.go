//go:build release

package agent

import (
	"bytes"
	"compress/gzip"
	_ "embed"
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
	once sync.Once
	data []byte
	err  error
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

func decompressGzip(gz []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("opening embedded agent archive: %w", err)
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxDecompressedAgentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("decompressing embedded agent: %w", err)
	}
	if len(data) > maxDecompressedAgentBytes {
		return nil, fmt.Errorf("embedded agent exceeds %d byte limit", maxDecompressedAgentBytes)
	}
	return data, nil
}

// HasEmbedded reports whether this binary carries embedded in-container agents.
func HasEmbedded() bool { return true }

// EmbeddedArches returns the Linux container architectures embedded in this binary.
func EmbeddedArches() []string { return []string{"amd64", "arm64"} }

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
