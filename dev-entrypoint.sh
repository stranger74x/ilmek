#!/bin/sh
# lsp-adapter's own dev-container entrypoint (compose.yaml's "dev"
# service). Not a general template - specific to developing this repo,
# the way a .devcontainer/ would be.
#
# Bootstrap only: if this is a brand new environment (any pinned tool
# straightforwardly missing from /go/bin - this project's own
# persistent volume, see compose.yaml), install everything once via
# dev-sync-tools.sh. Deliberately NOT a full recipe-consistency check
# on every single start/restart - that's dev-sync-tools.sh's job, run
# explicitly whenever the recipe actually changed. Conflating "make
# sure the environment is usable at all" (this file's only job) with
# "make sure it matches the latest intentional recipe change" (a
# distinct, developer-triggered action) meant every routine restart -
# including ones with nothing to do with a recipe change at all - paid
# for a full reconciliation pass whether it needed one or not.
set -e

need_sync=0
for bin in gopls goimports golangci-lint-langserver golangci-lint govulncheck; do
	[ -e "/go/bin/$bin" ] || need_sync=1
done
[ "$need_sync" = 1 ] && /workspaces/lsp-adapter/dev-sync-tools.sh

exec sleep infinity
