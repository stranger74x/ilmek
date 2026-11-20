module lsp-adapter-tools

go 1.25.0

// Populate this with (needs a local Go 1.24+ toolchain, run from inside
// this directory or via `go -C tools ...`):
//
//   go get -tool golang.org/x/tools/cmd/goimports@latest
//   go get -tool github.com/nametake/golangci-lint-langserver@latest
//
// golangci-lint itself is NOT here - it's installed from its official
// prebuilt binary release (tools/Containerfile), not built from source
// via go install: `go install` pulls its full source tree plus every
// analyzer's own dependencies into GOMODCACHE and compiles all of it
// just for one binary, where the release asset is already-linked and
// self-contained - also golangci-lint's own documented preferred
// install method. See tools/Containerfile to bump its pinned version.
//
// gopls deliberately lives in its own sibling module (../gopls) instead
// of here - see that module's go.mod for why.

tool (
	github.com/nametake/golangci-lint-langserver
	golang.org/x/tools/cmd/goimports
)

require (
	github.com/nametake/golangci-lint-langserver v0.0.12 // indirect
	github.com/sourcegraph/jsonrpc2 v0.2.0 // indirect
	golang.org/x/mod v0.39.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/telemetry v0.0.0-20260811182544-a038080d80e5 // indirect
	golang.org/x/tools v0.49.0 // indirect
)
