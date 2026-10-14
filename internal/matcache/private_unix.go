//go:build unix

package matcache

import (
	"os"
	"syscall"
)

// ownedByCurrentUser reports whether info is owned by the user running
// this process.
func ownedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Getuid()
}
