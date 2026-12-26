// Package naming derives deterministic, collision-resistant container names
// for the per-project "universal" LSP container from a project's host root
// path. This exists because cwd cannot be trusted at LSP-launch time (an
// editor's file picker can change its process cwd after startup), so both
// `ilmek up`/`down` and the shim's routing lookup must arrive at the
// exact same name from nothing but the project root path - no shared state,
// no registry file, no cwd.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

const prefix = "ilmek-universal-"

// UniversalContainer returns the deterministic container name for the
// universal LSP environment bound to projectRoot. It is stable across
// invocations, hosts, and shells: same absolute path in -> same name out.
//
// Shape: ilmek-universal-<slug>-<8 hex chars of sha256(abs path)>
//
// Uniqueness comes from the hash suffix alone: it's sha256 of the full
// absolute path (8 hex characters, so 32 bits: two different paths clash
// only by a 1 in 4 billion chance), no matter what their basenames look
// like or how the slug below normalizes them. Two projects can never end
// up with the same container name just because their basenames slugify to
// the same (or an empty) string - unlike a naming scheme that relied on
// the slug alone for uniqueness, where e.g. two non-ASCII basenames that
// both fully collapse under an ASCII-only filter would collide.
//
// OCI container names are restricted to [a-zA-Z0-9][a-zA-Z0-9_.-]* (no
// non-Latin letters at all), so the slug itself is necessarily ASCII-only
// and non-Latin basenames (Turkish, Cyrillic, CJK, ...) do lose their own
// letters here - but that's a cosmetic legibility trade-off in `podman ps`
// output, not a correctness issue, precisely because the hash suffix is
// what actually distinguishes the names.
func UniversalContainer(projectRoot string) (string, error) {
	return UniversalContainerWithFlavor(projectRoot, hostpath.Native())
}

// UniversalContainerWithFlavor is UniversalContainer parameterized by host path
// flavor. On POSIX (Linux) it hashes the cleaned absolute path unchanged so
// existing container names never shift. On case-insensitive hosts (Darwin and
// Windows) it resolves symlinks when possible and hashes the case-folded
// canonical path so C:\Proj, c:/proj, and /var/... vs /private/var/... derive
// the exact same container name.
func UniversalContainerWithFlavor(projectRoot string, f hostpath.Flavor) (string, error) {
	var hashInput, base string
	if f.IsWindows() {
		native := projectRoot
		if strings.HasPrefix(native, "/") {
			native = f.ToNative(native)
		}
		// Resolve relative paths on native Windows hosts so they hash the exact
		// same canonical slash form as absolute Windows paths.
		if !f.LooksLikeNativeAbs(native) && hostpath.Native().IsWindows() {
			if abs, err := filepath.Abs(native); err == nil {
				native = abs
			}
		}
		if f.LooksLikeNativeAbs(native) {
			slash, err := f.FromNative(native)
			if err != nil {
				return "", err
			}
			// Resolve symlinks only when running natively on Windows.
			if hostpath.Native().IsWindows() {
				if resolved, err := evalSymlinksOrAncestor(f.ToNative(slash)); err == nil {
					if s, err := f.FromNative(resolved); err == nil {
						slash = s
					}
				}
			}
			return formatUniversalName(path.Base(slash), strings.ToLower(slash)), nil
		}
	}
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if f.CaseInsensitive() {
		if resolved, err := evalSymlinksOrAncestor(abs); err == nil {
			abs = filepath.Clean(resolved)
		}
		hashInput = strings.ToLower(abs)
	} else {
		hashInput = abs
	}
	base = filepath.Base(abs)

	return formatUniversalName(base, hashInput), nil
}

func formatUniversalName(base, hashInput string) string {
	sum := sha256.Sum256([]byte(hashInput))
	short := hex.EncodeToString(sum[:])[:8]
	return prefix + slugify(base) + "-" + short
}

// evalSymlinksOrAncestor resolves symlinks on p, and if p itself was deleted
// (e.g. `ilmek down --project /deleted/dir` under macOS /var -> /private/var),
// resolves symlinks on the nearest existing ancestor and re-appends the tail so
// the derived container name still matches what `ilmek up` created.
func evalSymlinksOrAncestor(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}
	var tail []string
	cur := filepath.Clean(p)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if r, rerr := filepath.EvalSymlinks(cur); rerr == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return r, nil
		}
	}
}

// slugify lowercases s and keeps only its ASCII letters and digits,
// collapsing everything else (runs of it too) into a single '-'. OCI
// container names allow only [a-zA-Z0-9_.-], so non-Latin letters cannot
// be kept. The result is cut to 32 characters, and is "project" when
// nothing is left. It is only there to make names readable: the hash
// suffix is what tells them apart.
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
