#!/bin/sh
# lsp-adapter's own dev-container entrypoint (compose.yaml's "dev"
# service). Not a general template - specific to developing this repo,
# the way a .devcontainer/ would be.
#
# Keeps the tools in /go/bin (this project's own persistent volume, see
# compose.yaml) in line with the recipe in git, at every start. That costs
# nothing when the recipe did not change: dev-sync-tools.sh --if-changed
# compares a fingerprint of the recipe with the one stored when the tools were
# last synced, and stops there. When it did change - a pin bumped, a
# `git pull` or `git am` that touched one, a newer Go image - the next start
# syncs, with nothing to remember to run. (An earlier version only installed
# tools that were missing outright, and left a bumped pin unapplied until
# someone ran the sync by hand.)
set -e

here="$(cd "$(dirname "$0")" && pwd)"
bin_dir="${LSP_ADAPTER_BIN_DIR:-/go/bin}"

# A tool missing outright needs a full sync whatever the stored fingerprint
# says: someone deleted it, or this is a new environment.
flag="--if-changed"
for bin in gopls goimports golangci-lint-langserver golangci-lint govulncheck; do
	[ -e "$bin_dir/$bin" ] || flag=""
done

# A sync that fails (no network, say) must not keep the container from
# starting: the tools that are there still work, the failure is said in words
# (podman logs lsp-adapter-dev), and the next start tries again, because the
# fingerprint is only stored after a sync succeeded.
if ! "$here/dev-sync-tools.sh" $flag; then
	echo "dev-entrypoint: WARNING: the tools could not be brought in line with the recipe in git, so they may be out of date." >&2
	echo "dev-entrypoint: fix the cause (see above), then run: podman exec lsp-adapter-dev /workspaces/lsp-adapter/dev-sync-tools.sh" >&2
fi

# The usual entrypoint ending: run what was asked, or by default stay up.
if [ $# -eq 0 ]; then
	set -- sleep infinity
fi
exec "$@"
