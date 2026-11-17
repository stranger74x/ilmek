#!/bin/sh
# Brings the tools in /go/bin in line with the recipe in git: what
# tools/go.mod, tools/gopls/go.mod and tools/govulncheck/go.mod (with their
# go.sum files) and GOLANGCI_LINT_VERSION below pin.
#
# You do not normally run this yourself. dev-entrypoint.sh runs it with
# --if-changed every time the container starts. It fingerprints the recipe
# (those files, this script, the Go that builds the tools, and the machine
# type), compares that with the fingerprint stored next to the tools when they
# were last synced, and does nothing when the two are the same. So a restart
# costs nothing when nothing changed, and every change reaches the tools at the
# next start: a pin you bumped, a `git pull` or `git am` that touched one, or
# a newer Go image (the tools are rebuilt with it).
#
# Run it by hand, without the flag, to apply a change at once without a restart,
# or to force a rebuild:
#   make dev-sync
#
# Usage: dev-sync-tools.sh [--if-changed]
set -e

here="$(cd "$(dirname "$0")" && pwd)"
cd "$here"
# Where the tools live. Only the tests set this, to use a directory of their own.
bin_dir="${LSP_ADAPTER_BIN_DIR:-/go/bin}"
stamp="$bin_dir/.recipe-stamp"

# What the recipe installs. This is the one list of them: a tool that is
# missing outright (someone deleted it, or this is a new volume) needs a sync
# whatever the stored fingerprint says. A tool added to the recipe is added here.
tools="gopls goimports golangci-lint-langserver golangci-lint govulncheck"

all_tools_present() {
	for tool in $tools; do
		[ -e "$bin_dir/$tool" ] || return 1
	done
}

# recipe prints a fingerprint of everything the tools are built from. A file
# that is not there (a go.sum before its module is populated) counts as empty.
recipe() {
	{
		for f in tools/go.mod tools/go.sum tools/gopls/go.mod tools/gopls/go.sum \
			tools/govulncheck/go.mod tools/govulncheck/go.sum dev-sync-tools.sh; do
			echo "== $f"
			cat "$f" 2>/dev/null || true
		done
		echo "== go"
		go env GOVERSION
		echo "== machine"
		uname -m
	} | sha256sum | cut -d' ' -f1
}

# Taken before anything is installed, and stored only once everything has
# succeeded: if a file changes while this runs, or a step fails, the next start
# syncs again.
want="$(recipe)"
if [ "${1:-}" = "--if-changed" ] && [ "$(cat "$stamp" 2>/dev/null)" = "$want" ] && all_tools_present; then
	exit 0
fi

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
GOLANGCI_LINT_VERSION="v2.15.0"
GOLANGCI_LINT_SHA256_AMD64="9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea"
GOLANGCI_LINT_SHA256_ARM64="b4d8f17068b35ee6060cc2f69a16fb48740d706fbba81661c318649c114a6998"
if ! "$bin_dir/golangci-lint" --version 2>/dev/null | grep -q " ${GOLANGCI_LINT_VERSION#v} "; then
	case "$(uname -m)" in
	x86_64) arch=amd64 sha="$GOLANGCI_LINT_SHA256_AMD64" ;;
	aarch64) arch=arm64 sha="$GOLANGCI_LINT_SHA256_ARM64" ;;
	*) echo "golangci-lint: no pinned download for $(uname -m)" >&2; exit 1 ;;
	esac
	ver="${GOLANGCI_LINT_VERSION#v}"
	tmp="$(mktemp -d)"
	# Whatever goes wrong from here on (no network, a bad checksum), the
	# directory goes: this runs at every container start.
	trap 'rm -rf "$tmp"' EXIT
	curl -sSfL --retry 3 --connect-timeout 10 --max-time 300 -o "$tmp/golangci-lint.tar.gz" \
		"https://github.com/golangci/golangci-lint/releases/download/${GOLANGCI_LINT_VERSION}/golangci-lint-${ver}-linux-${arch}.tar.gz"
	echo "$sha  $tmp/golangci-lint.tar.gz" | sha256sum -c - >/dev/null ||
		{ echo "golangci-lint: checksum mismatch, not installing" >&2; exit 1; }
	tar xzf "$tmp/golangci-lint.tar.gz" -C "$tmp" \
		"golangci-lint-${ver}-linux-${arch}/golangci-lint" --strip-components=1
	install -m 0755 "$tmp/golangci-lint" "$bin_dir/golangci-lint"
fi

printf '%s\n' "$want" >"$stamp"
echo "tools synced to current recipe"
