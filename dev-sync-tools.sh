#!/bin/sh
# Full reconciliation: makes /go/bin match exactly what tools/go.mod,
# tools/gopls/go.mod, and GOLANGCI_LINT_VERSION below currently pin.
#
# Run this EXPLICITLY, whenever you know the recipe actually changed:
#   - right after your own `go get -tool ...@version` / bumping
#     GOLANGCI_LINT_VERSION below
#   - after a `git pull` that touched tools/go.mod, tools/gopls/go.mod,
#     or this file
#
# NOT run automatically on every container start/restart - see
# dev-entrypoint.sh, which only calls this once, on first boot, if a
# tool is completely missing. A routine restart unrelated to any
# recipe change (host reboot, container recreated for some unrelated
# reason) shouldn't pay for a full go.sum/GOCACHE consistency pass
# every single time nothing actually changed.
#
# Usage: podman exec lsp-adapter-dev /workspaces/lsp-adapter/dev-sync-tools.sh
set -e

go -C tools install tool
go -C tools/gopls install tool

# golangci-lint: fetched as a plain release tarball and extracted by
# hand, rather than piping their install.sh into sh - not primarily a
# security concern (see the reasoning around this in the commit log),
# but install scripts have their own habits (assuming paths, silently
# doing more than asked) that a `tar` extraction with an exact,
# explicit target path just doesn't have. Bump the pin below, run this
# script, done.
GOLANGCI_LINT_VERSION="v2.13.2"
if ! /go/bin/golangci-lint --version 2>/dev/null | grep -q " ${GOLANGCI_LINT_VERSION#v} "; then
	ver="${GOLANGCI_LINT_VERSION#v}"
	tmp="$(mktemp -d)"
	curl -sSfL -o "$tmp/golangci-lint.tar.gz" \
		"https://github.com/golangci/golangci-lint/releases/download/${GOLANGCI_LINT_VERSION}/golangci-lint-${ver}-linux-amd64.tar.gz"
	tar xzf "$tmp/golangci-lint.tar.gz" -C "$tmp" \
		"golangci-lint-${ver}-linux-amd64/golangci-lint" --strip-components=1
	install -m 0755 "$tmp/golangci-lint" /go/bin/golangci-lint
	rm -rf "$tmp"
fi

echo "tools synced to current recipe"
