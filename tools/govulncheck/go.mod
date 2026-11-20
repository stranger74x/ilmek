module lsp-adapter-tools-govulncheck

go 1.26.0

// Populate with (same toolchain requirement as ../go.mod, from the repo
// root, inside the dev container):
//
//   go -C tools/govulncheck get -tool golang.org/x/vuln/cmd/govulncheck@latest
//   make dev-rebuild      (on the host)
//
// then commit this go.mod and the go.sum next to it. Until that is done,
// `go install tool` here only warns that it matched no packages, and
// `make vuln` says what to do.
//
// govulncheck's own install page says `go install ...@latest`. This project
// pins every tool instead, so the version, and the checksum of everything
// it is built from, are in git: nothing floats, and a bump is one change
// that can be read in a diff.
//
// Its own module, the way gopls has one (../gopls/go.mod) and for the same
// structural reason: one tool per module means that bumping it can never
// move another tool's dependencies, and nothing else can move its. It is
// released by the Go team on its own schedule (golang.org/x/vuln), and the
// x/tools it requires has to follow the Go toolchain so that it can read
// today's Go code; goimports (../go.mod) is part of x/tools and should not
// have to move with it.

tool golang.org/x/vuln/cmd/govulncheck

require (
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/telemetry v0.0.0-20261010193011-f71dc92da45e // indirect
	golang.org/x/tools v0.52.0 // indirect
	golang.org/x/vuln v1.9.0 // indirect
)
