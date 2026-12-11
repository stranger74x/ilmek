//go:build linux

package matcache

import "github.com/stranger74x/ilmek/internal/agent/server"

func serveAgentForTest() int { return server.Main() }
