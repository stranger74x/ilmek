//go:build unix

package container

import (
	"os"
	"strconv"
)

// composeUserEnv supplies the caller's UID and GID for compose files that run
// containers as the host user (for example docker without keep-id).
func composeUserEnv() []string {
	return []string{
		"ILMEK_UID=" + strconv.Itoa(os.Getuid()),
		"ILMEK_GID=" + strconv.Itoa(os.Getgid()),
	}
}
