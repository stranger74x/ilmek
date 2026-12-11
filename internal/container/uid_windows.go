//go:build !unix

package container

// composeUserEnv returns nil on non-Unix hosts where os.Getuid() returns -1.
func composeUserEnv() []string { return nil }
