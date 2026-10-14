package matcache

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// A deliberately small reader for the FIRST entry of a tar stream: its type,
// size and (for symlinks) target - everything fetchEntry needs, nothing else.
//
// Why not archive/tar: it imports os/user, which uses cgo, and a cgo package
// anywhere in the dependency graph turns a plain `go build` into a
// dynamically linked binary. This is a "copy it anywhere and run it" tool
// and is meant to stay static (a container image may have a different
// libc, or none at all). main_test.go fails if cgo creeps back into the
// graph. archive/tar is still used by the tests, to produce the streams
// this reader is checked against (tests don't link into the binary).
//
// It reads USTAR, PAX (extended headers: long link targets, big sizes) and
// GNU (long link targets) headers - what `podman cp` and tar tools produce.
// It validates the header checksum, bounds every allocation, and treats
// anything unexpected as an error.

const (
	tarBlock   = 512
	maxTarMeta = 1 << 20 // upper bound for one PAX/GNU extension body
	maxTarHops = 8       // extension headers tolerated before the real one
)

type tarEntry struct {
	typeflag byte // '0' regular file, '2' symlink, anything else: not wanted
	size     int64
	linkname string
}

var errEmptyTar = errors.New("empty tar stream")

// readTarEntry returns the first real entry of the stream and leaves r
// positioned at the start of its content.
func readTarEntry(r io.Reader) (tarEntry, error) {
	var (
		linkname    string
		hasLinkname bool
		paxSize     int64
		hasPaxSize  bool
	)
	for hop := 0; hop <= maxTarHops; hop++ {
		var blk [tarBlock]byte
		if _, err := io.ReadFull(r, blk[:]); err != nil {
			if err == io.EOF { // not a single byte
				return tarEntry{}, errEmptyTar
			}
			return tarEntry{}, fmt.Errorf("reading tar header: %w", err)
		}
		if allZero(blk[:]) {
			return tarEntry{}, errEmptyTar
		}
		if !validTarChecksum(blk[:]) {
			return tarEntry{}, errors.New("tar header checksum mismatch")
		}
		size, err := parseTarNumber(blk[124:136])
		if err != nil {
			return tarEntry{}, fmt.Errorf("tar header size: %w", err)
		}

		switch typ := blk[156]; typ {
		case 'x', 'g', 'L', 'K': // metadata about the next entry (or global): consume it
			if size < 0 || size > maxTarMeta {
				return tarEntry{}, fmt.Errorf("tar extension header of %d bytes", size)
			}
			body := make([]byte, size)
			if _, err := io.ReadFull(r, body); err != nil {
				return tarEntry{}, fmt.Errorf("reading tar extension header: %w", err)
			}
			if pad := (tarBlock - size%tarBlock) % tarBlock; pad > 0 {
				if _, err := io.CopyN(io.Discard, r, pad); err != nil {
					return tarEntry{}, fmt.Errorf("reading tar extension header: %w", err)
				}
			}
			switch typ {
			case 'x':
				recs, err := parsePAX(body)
				if err != nil {
					return tarEntry{}, err
				}
				if v, ok := recs["linkpath"]; ok {
					linkname, hasLinkname = v, true
				}
				if v, ok := recs["size"]; ok {
					n, err := strconv.ParseInt(v, 10, 64)
					if err != nil || n < 0 {
						return tarEntry{}, fmt.Errorf("bad PAX size %q", v)
					}
					paxSize, hasPaxSize = n, true
				}
			case 'K': // GNU long link target
				linkname, hasLinkname = cString(body), true
			}
			continue // 'g' (global) and 'L' (long name: we never use names) are ignored
		}

		e := tarEntry{typeflag: blk[156], size: size, linkname: cString(blk[157:257])}
		if e.typeflag == 0 { // the pre-POSIX spelling of a regular file
			e.typeflag = '0'
		}
		if hasLinkname {
			e.linkname = linkname
		}
		if hasPaxSize {
			e.size = paxSize
		}
		if e.size < 0 {
			return tarEntry{}, fmt.Errorf("negative tar entry size %d", e.size)
		}
		return e, nil
	}
	return tarEntry{}, errors.New("too many tar extension headers")
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// validTarChecksum checks the header against its stored checksum: the sum
// of all 512 bytes with the checksum field itself counted as spaces
// (historic tars summed signed bytes, so that variant is accepted too).
func validTarChecksum(blk []byte) bool {
	want, err := parseTarNumber(blk[148:156])
	if err != nil {
		return false
	}
	var unsigned, signed int64
	for i, c := range blk {
		if i >= 148 && i < 156 {
			c = ' '
		}
		unsigned += int64(c)
		signed += int64(int8(c))
	}
	return want == unsigned || want == signed
}

// parseTarNumber decodes a numeric header field: octal text padded with
// spaces/NULs, or (GNU) base-256 when the high bit of the first byte is set.
func parseTarNumber(b []byte) (int64, error) {
	if len(b) > 0 && b[0]&0x80 != 0 {
		if b[0]&0x40 != 0 {
			return 0, errors.New("negative number")
		}
		v := uint64(b[0] & 0x3f)
		for _, c := range b[1:] {
			if v > math.MaxInt64>>8 {
				return 0, errors.New("number out of range")
			}
			v = v<<8 | uint64(c)
		}
		return int64(v), nil
	}
	s := strings.Trim(string(b), " \x00")
	if s == "" {
		return 0, nil
	}
	return strconv.ParseInt(s, 8, 64)
}

// cString returns b up to its first NUL.
func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// parsePAX parses PAX extended header records, each "<len> <key>=<value>\n"
// where <len> counts the whole record including itself.
func parsePAX(body []byte) (map[string]string, error) {
	recs := map[string]string{}
	for len(body) > 0 {
		sp := bytes.IndexByte(body, ' ')
		if sp <= 0 {
			return nil, errors.New("malformed PAX record")
		}
		n, err := strconv.Atoi(string(body[:sp]))
		if err != nil || n <= sp+1 || n > len(body) {
			return nil, errors.New("malformed PAX record length")
		}
		rec := body[sp+1 : n]
		if len(rec) == 0 || rec[len(rec)-1] != '\n' {
			return nil, errors.New("malformed PAX record")
		}
		kv := string(rec[:len(rec)-1])
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			return nil, errors.New("malformed PAX record")
		}
		recs[kv[:eq]] = kv[eq+1:]
		body = body[n:]
	}
	return recs, nil
}
