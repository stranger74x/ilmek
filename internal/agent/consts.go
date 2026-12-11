// Package agent is the host-side client, supervisor, and launcher for the
// in-container helper (cmd/ilmek-agent). It has no Linux-only dependencies so
// ilmek can run on any host OS while talking to Linux containers.
package agent

import "github.com/stranger74x/ilmek/internal/agent/proto"

// Public protocol constants re-exported from internal/agent/proto so callers
// only need to import internal/agent.
const (
	Hello         = proto.Hello
	NamePrefix    = proto.NamePrefix
	ScratchPrefix = proto.ScratchPrefix
	MaxFileBytes  = proto.MaxFileBytes
	MinRunTimeout = proto.MinRunTimeout
	MaxRunTimeout = proto.MaxRunTimeout
)
