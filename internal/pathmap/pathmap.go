// Package pathmap implements the bidirectional H/C/R path translation that
// makes the host editor believe it is talking to a locally-installed LSP.
//
//	H = host project root       (e.g. /home/user/proj or /C:/Users/user/proj)
//	C = in-container project root, i.e. what the project dir is bind-mounted
//	    to inside the container (e.g. /workspace)
//	R = the local cache root for files outside the project (e.g.
//	    /tmp/ilmek-cache/<container-name>) - see Mapper.Materialize
//
// Outgoing (editor -> LSP, i.e. paths the host editor sends into the
// container):
//   - a path rooted at R is a cached copy of a foreign (outside-project)
//     file the editor was previously handed by ToHost -> strip R (and reverse
//     any Windows cache-name escaping), use the remainder as the
//     container-native path it was copied from
//   - a path rooted at H -> rewrite to C
//   - anything else is left untouched (rare; shouldn't normally occur)
//
// Incoming (LSP -> editor, i.e. paths the container sends out to the host):
//   - a path rooted at C (inside the project) -> rewrite to H, so the host
//     editor opens the real, host-native project file
//   - anything else (system headers, other packages) -> materialized (see
//     Mapper.Materialize) into R and rewritten to that cached copy's path,
//     so the host editor can open it directly like any other local file
//
// All prefix checks are path-segment aware: "/workspace" must not match
// "/workspace2". Host-side matching follows Flavor (case-sensitive on POSIX,
// case-insensitive on Darwin and Windows); container paths are always POSIX.
package pathmap

import (
	"path"
	"strings"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

// Mapper holds one resolved H/C/R triple for a single shim invocation.
type Mapper struct {
	H      string          // host project root in slash form, no trailing slash
	C      string          // in-container project root, no trailing slash
	R      string          // local cache root in slash form, no trailing slash
	Flavor hostpath.Flavor // host path flavor (defaults to hostpath.Native())

	// Materialize, if set, is called for any container path that falls
	// outside the project mount (i.e. would otherwise just become R+path)
	// so the caller can fetch/cache a real local copy of that specific
	// file and hand back its host path instead. If it's nil, or it
	// returns an error, ToHost falls back to plain R+path string
	// prefixing - which is also exactly what every existing caller that
	// leaves Materialize unset gets, so this is purely additive.
	Materialize func(containerPath string) (hostPath string, err error)
}

// New creates a Mapper using the current host's native path flavor.
func New(host, container, cacheRoot string) Mapper {
	return NewWithFlavor(host, container, cacheRoot, hostpath.Native())
}

// NewWithFlavor creates a Mapper using an explicit hostpath.Flavor (used by
// tests to exercise Windows and macOS path translation on any host OS).
func NewWithFlavor(host, container, cacheRoot string, f hostpath.Flavor) Mapper {
	return Mapper{
		H:      normalizeHostRoot(host, f),
		C:      strings.TrimRight(container, "/"),
		R:      normalizeHostRoot(cacheRoot, f),
		Flavor: f,
	}
}

func normalizeHostRoot(p string, f hostpath.Flavor) string {
	if f.IsWindows() && f.LooksLikeNativeAbs(p) {
		if slash, err := f.FromNative(p); err == nil {
			p = slash
		}
	}
	return strings.TrimRight(p, "/")
}

// ToContainer rewrites a path the editor is sending inward (outgoing),
// producing the path as it should be seen from inside the container.
func (m Mapper) ToContainer(p string) string {
	in := p
	if m.Flavor.IsWindows() && m.Flavor.LooksLikeNativeAbs(in) {
		if slash, err := m.Flavor.FromNative(in); err == nil {
			in = slash
		}
	}
	if rest, ok := m.Flavor.TrimPrefix(in, m.R); ok {
		if rest == "" {
			return ""
		}
		if dec, ok := m.Flavor.CacheDecode(rest); ok {
			return dec
		}
		return rest
	}
	if rest, ok := m.Flavor.TrimPrefix(in, m.H); ok {
		return m.C + rest
	}
	return p
}

// ToHost rewrites a path the container LSP is sending outward (incoming),
// producing the path as the host editor should see it (in slash form).
func (m Mapper) ToHost(p string) string {
	// The path comes from the container, i.e. from software that is not
	// trusted: resolve "." and ".." lexically first, so that
	// /workspace/../../etc/passwd is recognized for what it is (a path
	// outside the project mount) instead of being turned into
	// <host root>/../../etc/passwd, and so R+path below can never climb
	// out of the cache root.
	p = cleanAbs(p)
	if !strings.HasPrefix(p, "/") {
		// Not a path inside the container (an empty "file://", or the
		// authority part of file://server/share): nothing to map or fetch.
		return p
	}
	if rest, ok := hostpath.POSIX.TrimPrefix(p, m.C); ok {
		return m.H + rest
	}
	// outside the project mount entirely (system headers, other
	// packages inside the container)
	if m.Materialize != nil {
		if hostPath, err := m.Materialize(p); err == nil {
			if m.Flavor.IsWindows() && m.Flavor.LooksLikeNativeAbs(hostPath) {
				if slash, err := m.Flavor.FromNative(hostPath); err == nil {
					return slash
				}
			}
			return hostPath
		}
		// materialization failed - fall through to the best-effort
		// R+path form below rather than losing the reference entirely
	}
	return m.R + m.Flavor.CacheEncode(p)
}

// cleanAbs lexically cleans an absolute path (collapsing ".", ".." and
// repeated slashes; ".." at the root stays at the root), keeping a trailing
// slash if there was one. Anything that is not absolute is returned as is.
func cleanAbs(p string) string {
	if !strings.HasPrefix(p, "/") {
		return p
	}
	cleaned := path.Clean(p)
	if strings.HasSuffix(p, "/") && cleaned != "/" {
		cleaned += "/"
	}
	return cleaned
}

// HasControlChars reports whether s contains a C0 control character or
// DEL. A real path or URI never does (even a newline in a file name is not
// something to map), so text that does is not treated as one: it is log
// output or a message that merely looks like a path. One rule, used by
// everything that decides whether a string is a path.
func HasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
