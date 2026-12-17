// Package templates embeds the default files that `ilmek setup` extracts into
// ~/.config/ilmek/ (the universal Containerfile, the project template files,
// and the language presets used by `ilmek init`).
package templates

import "embed"

//go:embed all:universal all:project all:langs
var FS embed.FS
