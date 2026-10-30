package matcache

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
)

// tarEntry is the first real entry of a tar stream: what fetchEntry needs
// to know about it, and (for a regular file) a reader for its content.
type tarEntry struct {
	typeflag byte // '0' regular file, '2' symlink, anything else: not wanted
	size     int64
	linkname string
	body     io.Reader // the file's content; reads past size return EOF
}

var errEmptyTar = errors.New("empty tar stream")

// maxTarGlobalHeaders is how many PAX global headers are skipped before
// the real entry. `podman cp` sends none; the cap only keeps a hostile
// stream from making this loop for long.
const maxTarGlobalHeaders = 8

// readTarEntry returns the first real entry of the stream. Nothing after it
// is read. archive/tar does the parsing (USTAR, PAX and GNU headers) and
// bounds its own allocations; the size of the entry is checked by the
// caller before any content is read.
func readTarEntry(r io.Reader) (tarEntry, error) {
	tr := tar.NewReader(r)
	for skipped := 0; ; skipped++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tarEntry{}, errEmptyTar
		}
		if err != nil {
			return tarEntry{}, fmt.Errorf("reading tar header: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader && skipped < maxTarGlobalHeaders {
			continue // metadata for the whole archive, not an entry
		}
		if hdr.Size < 0 {
			return tarEntry{}, fmt.Errorf("negative tar entry size %d", hdr.Size)
		}
		return tarEntry{typeflag: hdr.Typeflag, size: hdr.Size, linkname: hdr.Linkname, body: tr}, nil
	}
}
