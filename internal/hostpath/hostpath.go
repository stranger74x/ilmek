// Package hostpath holds pure, OS-flavor-parameterized host path and URI
// helpers. Parameterizing by Flavor (instead of switching on runtime.GOOS
// everywhere) lets Windows and macOS path logic be unit-tested on Linux CI.
//
// Inside ilmek, host paths are kept in URI slash form ("/home/u/proj" on
// POSIX, "/C:/Users/u/proj" on Windows) and converted to/from native paths
// only at filesystem edges. Container paths are always POSIX.
package hostpath

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"runtime"
	"strings"
)

// Flavor identifies the host filesystem and path conventions.
type Flavor uint8

const (
	POSIX   Flavor = iota // Linux and other case-sensitive POSIX hosts
	Darwin                // macOS: POSIX syntax, case-insensitive prefix matching
	Windows               // Windows: drive-letter paths, case-insensitive, restricted filenames
)

// Native returns the Flavor of the host running this binary.
func Native() Flavor {
	switch runtime.GOOS {
	case "windows":
		return Windows
	case "darwin":
		return Darwin
	default:
		return POSIX
	}
}

// IsWindows reports whether f uses Windows drive-letter path syntax.
func (f Flavor) IsWindows() bool { return f == Windows }

// CaseInsensitive reports whether f folds case when matching path prefixes.
func (f Flavor) CaseInsensitive() bool { return f == Windows || f == Darwin }

// LooksLikeNativeAbs reports whether p is an absolute path in f's native syntax
// (e.g. "/a/b" on POSIX/Darwin, "C:\a\b" or "C:/a/b" on Windows).
func (f Flavor) LooksLikeNativeAbs(p string) bool {
	if f == Windows {
		return isDriveAbs(p)
	}
	return strings.HasPrefix(p, "/")
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func isDriveAbs(p string) bool {
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// isSlashDrive reports whether p is a Windows URI slash path ("/C:/..." or "/C:").
func isSlashDrive(p string) bool {
	if len(p) < 3 || p[0] != '/' || !isASCIIAlpha(p[1]) || p[2] != ':' {
		return false
	}
	return len(p) == 3 || p[3] == '/'
}

// FromNative converts a native host path to ilmek's internal slash form
// ("/home/u/proj" on POSIX/Darwin, "/C:/Users/u/proj" on Windows).
// Unsupported Windows forms (UNC, \\?\, \\wsl$\, drive-relative) return a
// clear error.
func (f Flavor) FromNative(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	if f != Windows {
		if !strings.HasPrefix(p, "/") {
			return "", fmt.Errorf("%q is not an absolute path", p)
		}
		return cleanSlash(p), nil
	}

	switch {
	case strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`):
		return "", fmt.Errorf("extended-length Windows path %q is not supported", p)
	case strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`):
		return "", fmt.Errorf("UNC/network path %q is not supported", p)
	case len(p) >= 2 && isASCIIAlpha(p[0]) && p[1] == ':' && !isDriveAbs(p):
		return "", fmt.Errorf("drive-relative path %q is not supported (use a full path like %c:\\...)", p, p[0])
	case !isDriveAbs(p):
		return "", fmt.Errorf("%q is not an absolute Windows path", p)
	}
	slashed := "/" + strings.ReplaceAll(p, `\`, "/")
	return cleanWindowsSlash(slashed), nil
}

// ToNative converts an internal slash path to native host syntax.
// On POSIX/Darwin it returns slash unchanged; on Windows "/C:/Users/u"
// becomes `C:\Users\u` (and "/C:" or "/C:/" becomes `C:\`).
func (f Flavor) ToNative(slash string) string {
	if f != Windows || !isSlashDrive(slash) {
		return slash
	}
	trimmed := slash[1:] // "C:/..." or "C:"
	if len(trimmed) == 2 {
		return trimmed + `\`
	}
	return strings.ReplaceAll(trimmed, "/", `\`)
}

// ParseFileURI extracts the internal slash path from a file:// or
// file://localhost/ URI. Non-local authorities (such as UNC shares) and
// non-file schemes are rejected.
func (f Flavor) ParseFileURI(rawURI string) (string, error) {
	u, err := url.Parse(rawURI)
	if err != nil || u.Scheme != "file" || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) || !strings.HasPrefix(u.Path, "/") {
		return "", fmt.Errorf("URI %q is not a local file path", rawURI)
	}
	if f == Windows {
		if !isSlashDrive(u.Path) {
			return "", fmt.Errorf("URI %q is not a drive-rooted Windows path", rawURI)
		}
		return cleanWindowsSlash(u.Path), nil
	}
	return cleanSlash(u.Path), nil
}

func cleanSlash(p string) string {
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

// cleanWindowsSlash lexically cleans a "/C:/..." path while keeping the drive
// prefix intact (so ".." cannot climb above "/C:").
func cleanWindowsSlash(p string) string {
	drive := p[:3] // "/C:"
	rest := p[3:]
	if rest == "" || rest == "/" {
		return drive + "/"
	}
	cleaned := path.Clean(rest)
	if cleaned == "/" {
		return drive + "/"
	}
	return drive + cleaned
}

// TrimPrefix reports whether p is equal to prefix or has prefix as a real
// path-segment ancestor (never matching "/workspace2" for "/workspace").
// When matched, rest is the untouched suffix of p ("" or starting with "/"),
// preserving p's original casing.
func (f Flavor) TrimPrefix(p, prefix string) (rest string, ok bool) {
	if prefix == "" {
		return "", false
	}
	trimmed := strings.TrimRight(prefix, "/")
	if trimmed == "" {
		// prefix was "/" (or "///"): root matches every absolute path on POSIX/Darwin.
		if f == Windows || !strings.HasPrefix(p, "/") {
			return "", false
		}
		if p == "/" {
			return "", true
		}
		return p, true
	}
	prefix = trimmed
	if !f.CaseInsensitive() {
		if p == prefix {
			return "", true
		}
		if len(p) > len(prefix) && p[len(prefix)] == '/' && strings.HasPrefix(p, prefix) {
			return p[len(prefix):], true
		}
		return "", false
	}

	// Segment-by-segment case-folded match so slice bounds in p are always
	// exact '/' boundaries even under multi-byte Unicode case folds.
	pPos, prefPos := 0, 0
	for {
		pNext := strings.IndexByte(p[pPos:], '/')
		prefNext := strings.IndexByte(prefix[prefPos:], '/')

		var pSeg, prefSeg string
		if pNext < 0 {
			pSeg = p[pPos:]
		} else {
			pSeg = p[pPos : pPos+pNext]
		}
		if prefNext < 0 {
			prefSeg = prefix[prefPos:]
		} else {
			prefSeg = prefix[prefPos : prefPos+prefNext]
		}

		if !strings.EqualFold(pSeg, prefSeg) {
			return "", false
		}

		if prefNext < 0 {
			// Matched the last segment of prefix.
			if pNext < 0 {
				return "", true
			}
			return p[pPos+pNext:], true
		}
		if pNext < 0 {
			// p ended before prefix did.
			return "", false
		}
		pPos += pNext + 1
		prefPos += prefNext + 1
	}
}

// HasPrefix reports whether prefix is equal to or a path-segment ancestor of p.
func (f Flavor) HasPrefix(p, prefix string) bool {
	_, ok := f.TrimPrefix(p, prefix)
	return ok
}

// CacheEncode turns a clean absolute container path ("/usr/include/...") into
// a relative slash-separated path safe to store under a host cache root.
// On POSIX and Darwin it returns containerPath unchanged. On Windows it
// deterministically escapes characters and reserved names that NTFS rejects,
// reversibly via CacheDecode.
func (f Flavor) CacheEncode(containerPath string) string {
	if f != Windows || !strings.HasPrefix(containerPath, "/") {
		return containerPath
	}
	if !pathNeedsWindowsEncode(containerPath) {
		return containerPath
	}
	var b strings.Builder
	b.Grow(len(containerPath) + 16)
	rest := containerPath[1:]
	for {
		b.WriteByte('/')
		seg, after, hasSlash := strings.Cut(rest, "/")
		writeEncodedWindowsSegment(&b, seg)
		if !hasSlash {
			break
		}
		rest = after
	}
	return b.String()
}

func pathNeedsWindowsEncode(containerPath string) bool {
	rest := containerPath[1:]
	for {
		seg, after, hasSlash := strings.Cut(rest, "/")
		if segNeedsWindowsEncode(seg) {
			return true
		}
		if !hasSlash {
			return false
		}
		rest = after
	}
}

func segNeedsWindowsEncode(seg string) bool {
	if seg == "" {
		return false
	}
	if isWindowsReserved(seg) {
		return true
	}
	last := seg[len(seg)-1]
	if last == '.' || last == ' ' {
		return true
	}
	for i := 0; i < len(seg); i++ {
		if needsWindowsEscape(seg[i]) {
			return true
		}
	}
	return false
}

// CacheDecode reverses CacheEncode. On POSIX and Darwin it returns relPath
// unchanged.
func (f Flavor) CacheDecode(relPath string) (string, bool) {
	if f != Windows || !strings.HasPrefix(relPath, "/") {
		return relPath, true
	}
	if !strings.ContainsRune(relPath, '%') {
		return relPath, true
	}
	var b strings.Builder
	b.Grow(len(relPath))
	rest := relPath[1:]
	for {
		b.WriteByte('/')
		seg, after, hasSlash := strings.Cut(rest, "/")
		if !writeDecodedWindowsSegment(&b, seg) {
			return "", false
		}
		if !hasSlash {
			break
		}
		rest = after
	}
	return b.String(), true
}

func writeEncodedWindowsSegment(b *strings.Builder, seg string) {
	if seg == "" {
		return
	}
	const hexDigits = "0123456789ABCDEF"
	if isWindowsReserved(seg) {
		b.WriteString("%_")
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		trailing := i == len(seg)-1 && (c == '.' || c == ' ')
		if trailing || needsWindowsEscape(c) {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0xF])
		} else {
			b.WriteByte(c)
		}
	}
}

func writeDecodedWindowsSegment(b *strings.Builder, seg string) bool {
	seg = strings.TrimPrefix(seg, "%_")
	if !strings.ContainsRune(seg, '%') {
		b.WriteString(seg)
		return true
	}
	for i := 0; i < len(seg); i++ {
		if seg[i] != '%' {
			b.WriteByte(seg[i])
			continue
		}
		if i+2 >= len(seg) {
			return false
		}
		hi, ok1 := fromHex(seg[i+1])
		lo, ok2 := fromHex(seg[i+2])
		if !ok1 || !ok2 {
			return false
		}
		b.WriteByte(hi<<4 | lo)
		i += 2
	}
	return true
}

func needsWindowsEscape(c byte) bool {
	if c < 0x20 || c == 0x7f {
		return true
	}
	switch c {
	case '%', '<', '>', ':', '"', '\\', '|', '?', '*':
		return true
	}
	return false
}

func fromHex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

// isWindowsReserved reports whether seg's stem (before the first '.') is a
// Windows DOS device name (CON, PRN, AUX, NUL, COM1..COM9, LPT1..LPT9).
func isWindowsReserved(seg string) bool {
	stem := seg
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	for len(stem) > 0 && stem[len(stem)-1] == ' ' {
		stem = stem[:len(stem)-1]
	}
	switch len(stem) {
	case 3:
		return strings.EqualFold(stem, "CON") ||
			strings.EqualFold(stem, "PRN") ||
			strings.EqualFold(stem, "AUX") ||
			strings.EqualFold(stem, "NUL")
	case 4:
		d := stem[3]
		if d < '1' || d > '9' {
			return false
		}
		return strings.EqualFold(stem[:3], "COM") || strings.EqualFold(stem[:3], "LPT")
	default:
		return false
	}
}
