module lsp-adapter-tools-gopls

go 1.26.0

// Populate with (same toolchain requirement as ../go.mod):
//
//   go get -tool golang.org/x/tools/gopls@latest
//
// Kept isolated in its own module on purpose: gopls ships inside the
// golang.org/x/tools repo with its own release tags, carrying an
// internal version coupling to that same module. Pinning it alongside
// another x/tools-family tool (goimports lives in ../go.mod) in one
// shared go.mod let Go's minimum-version-selection settle on an
// internal x/tools version gopls's own source didn't actually build
// against - a real compile failure this project hit once
// ("undefined: packagepath.IsStdPackage" inside gopls's own analysis
// package). A dedicated single-tool module makes that class of
// conflict structurally impossible: nothing else's requirements can
// ever pull the shared dependency to a version gopls disagrees with.

tool golang.org/x/tools/gopls

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/fatih/camelcase v1.0.0 // indirect
	github.com/fatih/gomodifytags v1.17.1-0.20250423142747-f3939df9aa3c // indirect
	github.com/fatih/structtag v1.2.0 // indirect
	github.com/fsnotify/fsnotify v1.9.0 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/modelcontextprotocol/go-sdk v1.6.0 // indirect
	github.com/segmentio/asm v1.2.1 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/exp/typeparams v0.0.0-20260611194520-c48552f49976 // indirect
	golang.org/x/mod v0.37.0 // indirect
	golang.org/x/oauth2 v0.36.0 // indirect
	golang.org/x/sync v0.21.0 // indirect
	golang.org/x/sys v0.46.0 // indirect
	golang.org/x/telemetry v0.0.0-20260625142307-59b4966ccb57 // indirect
	golang.org/x/text v0.38.0 // indirect
	golang.org/x/tools v0.47.1-0.20260707181000-a299dadba899 // indirect
	golang.org/x/tools/gopls v0.23.0 // indirect
	golang.org/x/vuln v1.4.0 // indirect
	honnef.co/go/tools v0.8.0-rc.1 // indirect
	mvdan.cc/gofumpt v0.10.0 // indirect
	mvdan.cc/xurls/v2 v2.6.0 // indirect
)
