// Package templates embeds the default files that `ilmek setup` extracts into
// ~/.config/ilmek/ (the universal Containerfile and the default project
// template with its language presets used by `ilmek init`).
package templates

import "embed"

//go:embed all:universal all:default
var FS embed.FS

//go:embed README.md
var ReadmeMD string
