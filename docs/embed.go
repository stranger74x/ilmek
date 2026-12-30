// Package docs embeds the user-facing documentation shipped inside the ilmek
// binary for `ilmek help <topic>`.
package docs

import "embed"

//go:embed index.md quickstart.md editors.md multi-container.md configuration.md projects.md formatting.md install.md paths.md agent.md shutdown.md debugging.md limits.md
var FS embed.FS
