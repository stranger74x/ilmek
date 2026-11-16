#!/bin/sh
# Full reconciliation: makes /go/bin match exactly what tools/go.mod,
# tools/gopls/go.mod, tools/govulncheck/go.mod, and GOLANGCI_LINT_VERSION
# below currently pin.
#
# Run this EXPLICITLY, whenever you know the recipe actually changed:
#   - right after your own `go get -tool ...@version` / bumping
#     GOLANGCI_LINT_VERSION below
#   - after a `git pull` that touched tools/go.mod, tools/gopls/go.mod,
#     tools/govulncheck/go.mod, or this file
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
go -C tools/govulncheck install tool

# golangci-lint: fetched as a plain release tarball and extracted by
# hand, rather than piping their install.sh into sh - install scripts have
# their own habits (assuming paths, silently doing more than asked) that a
# `tar` extraction with an exact, explicit target path just doesn't have.
# The tarball is checked against the sha256 pinned here before anything is
# unpacked: the values come from golangci-lint-<version>-checksums.txt in
# the release. To bump: change the version, copy the two linux lines from
# that file, run this script.
GOLANGCI_LINT_VERSION="v2.13.2"
GOLANGCI_LINT_SHA256_AMD64="2277d43b98ec0054280f2ac26b53268bae97682444678a59a657dd565da021d6"
GOLANGCI_LINT_SHA256_ARM64="a2a4e0065aa41be71f7c5ac90f271b61751331e5d04314e62afe4027855f0893"
if ! /go/bin/golangci-lint --version 2>/dev/null | grep -q " ${GOLANGCI_LINT_VERSION#v} "; then
	case "$(uname -m)" in
	x86_64) arch=amd64 sha="$GOLANGCI_LINT_SHA256_AMD64" ;;
	aarch64) arch=arm64 sha="$GOLANGCI_LINT_SHA256_ARM64" ;;
	*) echo "golangci-lint: no pinned download for $(uname -m)" >&2; exit 1 ;;
	esac
	ver="${GOLANGCI_LINT_VERSION#v}"
	tmp="$(mktemp -d)"
	curl -sSfL -o "$tmp/golangci-lint.tar.gz" \
		"https://github.com/golangci/golangci-lint/releases/download/${GOLANGCI_LINT_VERSION}/golangci-lint-${ver}-linux-${arch}.tar.gz"
	echo "$sha  $tmp/golangci-lint.tar.gz" | sha256sum -c - >/dev/null ||
		{ echo "golangci-lint: checksum mismatch, not installing" >&2; rm -rf "$tmp"; exit 1; }
	tar xzf "$tmp/golangci-lint.tar.gz" -C "$tmp" \
		"golangci-lint-${ver}-linux-${arch}/golangci-lint" --strip-components=1
	install -m 0755 "$tmp/golangci-lint" /go/bin/golangci-lint
	rm -rf "$tmp"
fi

echo "tools synced to current recipe"
