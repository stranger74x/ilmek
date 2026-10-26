// Package pathmap implements the bidirectional H/C/R path translation that
// makes the host editor believe it is talking to a locally-installed LSP.
//
//	H = host project root       (e.g. /home/user/proj)
//	C = in-container project root, i.e. what the project dir is bind-mounted
//	    to inside the container (e.g. /workspace)
//	R = the local cache root for files outside the project (e.g.
//	    /tmp/lsp-adapter-cache/<container-name>) - see Mapper.Materialize
//
// Outgoing (editor -> LSP, i.e. paths the host editor sends into the
// container):
//   - a path rooted at R is a cached copy of a foreign (outside-project)
//     file the editor was previously handed by ToHost -> strip R, use the
//     remainder as the container-native path it was copied from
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
// "/workspace2".
package pathmap

import (
	"path"
	"strings"
)

// Mapper holds one resolved H/C/R triple for a single shim invocation.
type Mapper struct {
	H string // host project root, no trailing slash
	C string // in-container project root, no trailing slash
	R string // local cache root for paths outside the project

	// Materialize, if set, is called for any container path that falls
	// outside the project mount (i.e. would otherwise just become R+path)
	// so the caller can fetch/cache a real local copy of that specific
	// file and hand back its host path instead. If it's nil, or it
	// returns an error, ToHost falls back to plain R+path string
	// prefixing - which is also exactly what every existing caller that
	// leaves Materialize unset gets, so this is purely additive.
	Materialize func(containerPath string) (hostPath string, err error)
}

func New(host, container, cacheRoot string) Mapper {
	return Mapper{
		H: strings.TrimRight(host, "/"),
		C: strings.TrimRight(container, "/"),
		R: strings.TrimRight(cacheRoot, "/"),
	}
}

// hasPrefixSegment reports whether p is prefix or is prefix followed by a
// "/", i.e. prefix is a real path-segment ancestor of p (or equal to it).
func hasPrefixSegment(p, prefix string) bool {
	if prefix == "" {
		return false
	}
	if p == prefix {
		return true
	}
	return strings.HasPrefix(p, prefix+"/")
}

// ToContainer rewrites a path the editor is sending inward (outgoing),
// producing the path as it should be seen from inside the container.
func (m Mapper) ToContainer(p string) string {
	switch {
	case hasPrefixSegment(p, m.R):
		return p[len(m.R):]
	case hasPrefixSegment(p, m.H):
		return m.C + p[len(m.H):]
	default:
		return p
	}
}

// ToHost rewrites a path the container LSP is sending outward (incoming),
// producing the path as the host editor should see it.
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
	switch {
	case hasPrefixSegment(p, m.C):
		return m.H + p[len(m.C):]
	default:
		// outside the project mount entirely (system headers, other
		// packages inside the container)
		if m.Materialize != nil {
			if hostPath, err := m.Materialize(p); err == nil {
				return hostPath
			}
			// materialization failed - fall through to the best-effort
			// R+path form below rather than losing the reference entirely
		}
		return m.R + p
	}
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
