//go:build linux

package server

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

// pruneSuperseded removes the copies of the agent that older builds left
// next to self. The shim injects the binary under a name derived from its
// content, so every rebuild adds a file to the container's /tmp; without this
// a development container collects them. Only files named exactly like an
// injected agent (prefix + 12 hex digits) and older than self are touched, and
// nothing is touched unless self itself is named like one. Deleting a copy
// that is still running is safe (the process keeps its inode); a later session
// of that older build simply injects it again. Errors are ignored: this is
// housekeeping.
func pruneSuperseded(self string) {
	if !isAgentFileName(filepath.Base(self)) {
		return
	}
	selfInfo, err := os.Stat(self)
	if err != nil {
		return
	}
	dir := filepath.Dir(self)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == filepath.Base(self) || !isAgentFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(selfInfo.ModTime()) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// isAgentFileName reports whether name is proto.NamePrefix followed by exactly
// twelve lowercase hex digits - the shape of every injected copy.
func isAgentFileName(name string) bool {
	rest, ok := strings.CutPrefix(name, proto.NamePrefix)
	if !ok || len(rest) != 12 {
		return false
	}
	for _, c := range rest {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
