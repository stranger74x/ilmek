# Build, test and install lsp-adapter. `make help` lists the commands, and
# `make where` says where make thinks it is running.
#
# Every command belongs to one of two places and refuses to run in the other:
#
#   dev container  build, test, test-full, fuzz
#                  Go lives only there, so the Go version of the host never
#                  matters.
#   host           install, test-container
#                  They need the container engine. The Go part of them runs in
#                  the dev container, through the engine.
#
# compose.yaml sets LSP_ADAPTER_IN_DEV=1 in the dev container; that is how make
# knows which place it is in. Anywhere else the variable is not set. To run a
# dev-container command somewhere else on purpose:
#
#   make build LSP_ADAPTER_IN_DEV=1

SHELL       := /bin/bash
.SHELLFLAGS := -o pipefail -c

# These must match compose.yaml (container_name, and where it mounts the repo).
DEV_CONTAINER := lsp-adapter-dev
CONTAINER_DIR := /workspaces/lsp-adapter

ENGINE   ?= podman
PREFIX   ?= $(HOME)/.local/bin
FUZZTIME ?= 30s
# The container test-container runs against: the dev container unless told otherwise.
TARGET   ?= $(DEV_CONTAINER)

# Static, and the same file for the same commit (see "Install" in the README).
# These use = and not := on purpose: they are only evaluated by the commands
# that build, so `make help` and the host-side commands never run git or go.
MODULE  = $(shell sed -n 's/^module //p' go.mod)
VERSION = $(shell git describe --tags --always --dirty 2>/dev/null)
GOBUILD = CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X $(MODULE)/internal/cli.stampedVersion=$(VERSION)"

# Runs a command in the dev container, from the host. It passes the variable
# itself, so this works even in a container made before compose.yaml set it.
EXEC_DEV = $(ENGINE) exec -e LSP_ADAPTER_IN_DEV=1 -w $(CONTAINER_DIR) $(DEV_CONTAINER)

# One line per package plus every failure and its messages; the rest is hidden.
FILTER := grep -E '^(ok|FAIL|---|panic)|\.go:[0-9]+:|^        '

.PHONY: help where build test test-full fuzz test-container-files install test-container clean \
        require-container require-host require-dev-container

help: ## [any] list the commands
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/'

where: ## [any] say whether make is in the dev container or on the host
	@echo "make sees: $(if $(filter 1,$(LSP_ADAPTER_IN_DEV)),the dev container  (LSP_ADAPTER_IN_DEV=1),the host  (LSP_ADAPTER_IN_DEV is $(if $(LSP_ADAPTER_IN_DEV),\"$(LSP_ADAPTER_IN_DEV)\",not set)))"

# The places. Each command that has one lists the matching guard first.
ifeq ($(LSP_ADAPTER_IN_DEV),1)
require-container:
	@:
require-host:
	@echo "make $(MAKECMDGOALS) runs on the host: it needs the container engine, and this is the dev container."; exit 1
else
require-container:
	@echo "make $(MAKECMDGOALS) runs in the dev container ($(DEV_CONTAINER)), where Go is: the Go on a host can be another version."
	@echo "  from the host:  make install     (builds there, installs here)"
	@echo "  to go in:       $(ENGINE) exec -it -w $(CONTAINER_DIR) $(DEV_CONTAINER) bash"
	@echo "  already inside? compose.yaml sets LSP_ADAPTER_IN_DEV=1: recreate the container if it was made before that."
	@echo "  to run it here anyway:  make $(MAKECMDGOALS) LSP_ADAPTER_IN_DEV=1"
	@exit 1
require-host:
	@:
endif

require-dev-container:
	@[ "$$($(ENGINE) inspect -f '{{.State.Running}}' $(DEV_CONTAINER) 2>/dev/null)" = true ] || { echo "the dev container $(DEV_CONTAINER) is not running: start it first."; exit 1; }

# --- in the dev container --------------------------------------------------

build: require-container ## [container] build ./lsp-adapter, the way a release is built
	$(GOBUILD) -o lsp-adapter .

test: require-container ## [container] everything before a commit: gofmt, vet, tests with -race (short output)
	@out=$$(gofmt -l .); [ -z "$$out" ] || { echo "not formatted:"; echo "$$out"; exit 1; }
	go vet ./...
	go test -count=1 -race ./... 2>&1 | $(FILTER)

test-full: require-container ## [container] the same tests with all of their output
	go test -count=1 -race -v ./...

fuzz: require-container ## [container] fuzz the three parsers for FUZZTIME each (default 30s)
	go test -run xxx -fuzz=FuzzBody -fuzztime=$(FUZZTIME) ./internal/rewrite
	go test -run xxx -fuzz=FuzzReadTarEntry -fuzztime=$(FUZZTIME) ./internal/matcache
	go test -run xxx -fuzz=FuzzParse -fuzztime=$(FUZZTIME) ./internal/config

# The two files test-container runs: the compiled tests and the binary they
# inject into the container.
test-container-files: require-container
	CGO_ENABLED=0 go test -c -o live.test ./internal/matcache
	$(GOBUILD) -o lsp-adapter .

# --- on the host -------------------------------------------------------------

install: require-host require-dev-container ## [host] build in the dev container, then put the binary in PREFIX (default ~/.local/bin)
	$(EXEC_DEV) make build
	install -D -m 755 lsp-adapter $(PREFIX)/lsp-adapter

test-container: require-host require-dev-container ## [host] tests against a real container: TARGET=<name>, default the dev container
	$(EXEC_DEV) make test-container-files
	@LSP_ADAPTER_LIVE_CONTAINER=$(TARGET) LSP_ADAPTER_LIVE_ENGINE=$(ENGINE) LSP_ADAPTER_LIVE_BIN=$(CURDIR)/lsp-adapter \
		./live.test -test.v -test.run TestLive 2>&1 | $(FILTER)

clean: ## [any] remove the built files
	rm -f lsp-adapter live.test
