//go:build !unix

package matcache

import "os"

// ownedByCurrentUser: no ownership notion to check on this platform.
func ownedByCurrentUser(os.FileInfo) bool { return true }
