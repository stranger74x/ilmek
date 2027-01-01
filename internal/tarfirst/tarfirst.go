// Package tarfirst reads only the first real entry of a tar stream (as
// produced by `<engine> cp <ctr>:<path> -`), without reading or buffering
// anything after it.
package tarfirst

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
)

// Entry is the first real entry of a tar stream: its type, size, symlink
// target, and (for a regular file) a reader for its content.
type Entry struct {
	Typeflag byte // '0' regular file, '2' symlink, anything else: not wanted
	Size     int64
	Linkname string
	Body     io.Reader // the file's content; reads past Size return EOF
}

// ErrEmpty is returned when the tar stream contains no entries.
var ErrEmpty = errors.New("empty tar stream")

// maxTarGlobalHeaders is how many PAX global headers are skipped before
// the real entry. `podman cp` sends none; the cap only keeps a hostile
// stream from making this loop for long.
const maxTarGlobalHeaders = 8

// Read returns the first real entry of the stream. Nothing after it
// is read. archive/tar does the parsing (USTAR, PAX and GNU headers) and
// bounds its own allocations; the size of the entry is checked by the
// caller before any content is read.
func Read(r io.Reader) (Entry, error) {
	tr := tar.NewReader(r)
	for skipped := 0; ; skipped++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return Entry{}, ErrEmpty
		}
		if err != nil {
			return Entry{}, fmt.Errorf("reading tar header: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader && skipped < maxTarGlobalHeaders {
			continue // metadata for the whole archive, not an entry
		}
		if hdr.Size < 0 {
			return Entry{}, fmt.Errorf("negative tar entry size %d", hdr.Size)
		}
		return Entry{Typeflag: hdr.Typeflag, Size: hdr.Size, Linkname: hdr.Linkname, Body: tr}, nil
	}
}
