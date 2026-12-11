//go:build linux

package fmtlsp

import agentserver "github.com/stranger74x/ilmek/internal/agent/server"

func serveAgentForTest() int { return agentserver.Main() }
