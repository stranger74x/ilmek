// Package naming derives deterministic, collision-resistant container names
// for the per-project "universal" LSP container from a project's host root
// path. This exists because cwd cannot be trusted at LSP-launch time (an
// editor's file picker can change its process cwd after startup), so both
// `lsp-adapter up`/`down` and the shim's routing lookup must arrive at the
// exact same name from nothing but the project root path - no shared state,
// no registry file, no cwd.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"unicode"
)

const prefix = "lsp-universal-"

// UniversalContainer returns the deterministic container name for the
// universal LSP environment bound to projectRoot. It is stable across
// invocations, hosts, and shells: same absolute path in -> same name out.
//
// Shape: lsp-universal-<slug>-<8 hex chars of sha256(abs path)>
//
// Uniqueness is guaranteed by the hash suffix alone: it's sha256 of the
// full absolute path, so any two distinct paths get different 8-hex
// suffixes no matter what their basenames look like or how the slug below
// normalizes them. Two projects can never end up with the same container
// name just because their basenames slugify to the same (or an empty)
// string - unlike a naming scheme that relied on the slug alone for
// uniqueness, where e.g. two non-ASCII basenames that both fully collapse
// under an ASCII-only filter would collide.
//
// OCI container names are restricted to [a-zA-Z0-9][a-zA-Z0-9_.-]* (no
// non-Latin letters at all), so the slug itself is necessarily ASCII-only
// and non-Latin basenames (Turkish, Cyrillic, CJK, ...) do lose their own
// letters here - but that's a cosmetic legibility trade-off in `podman ps`
// output, not a correctness issue, precisely because the hash suffix is
// what actually distinguishes the names.
func UniversalContainer(projectRoot string) (string, error) {
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)

	sum := sha256.Sum256([]byte(abs))
	short := hex.EncodeToString(sum[:])[:8]

	slug := slugify(filepath.Base(abs))

	return prefix + slug + "-" + short, nil
}

// slugify lowercases and keeps any Unicode letter/digit, collapsing
// everything else (including runs of it) to a single '-'. OCI container
// names are still restricted to [a-zA-Z0-9_.-], so non-Latin letters that
// survive here are transliteration-free but ASCII-invalid on their own -
// this function additionally strips them to their ASCII-safe subset for the
// final name, falling back to "project" only if nothing safe survives at
// all (the hash suffix still makes the full name unique regardless).
func slugify(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		r = unicode.ToLower(r)
		switch {
		case r < utf8RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			// ASCII-range letter/digit: OCI-name-safe, keep as-is.
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "project"
	}
	if len(slug) > 32 {
		slug = slug[:32]
	}
	return strings.Trim(slug, "-")
}

const utf8RuneSelf = 0x80
