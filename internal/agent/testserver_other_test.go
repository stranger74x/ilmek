//go:build !linux

package agent

import "testing"

func serveForTest() int               { return 1 }
func waitGone(t *testing.T, _ string) { t.Helper(); t.Skip("linux-only test helper") }
