package matcache

import (
	"io"

	"github.com/stranger74x/ilmek/internal/tarfirst"
)

// tarEntry is the first real entry of a tar stream: what fetchEntry needs
// to know about it, and (for a regular file) a reader for its content.
type tarEntry struct {
	typeflag byte // '0' regular file, '2' symlink, anything else: not wanted
	size     int64
	linkname string
	body     io.Reader // the file's content; reads past size return EOF
}

var errEmptyTar = tarfirst.ErrEmpty

func readTarEntry(r io.Reader) (tarEntry, error) {
	e, err := tarfirst.Read(r)
	if err != nil {
		return tarEntry{}, err
	}
	return tarEntry{typeflag: e.Typeflag, size: e.Size, linkname: e.Linkname, body: e.Body}, nil
}
