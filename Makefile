# Build, check and install ilmek. `make help` lists the commands;
# docs/development.md says why it is shaped this way.
#
# make runs on the host. Go lives only in the dev container, so every Go command
# below is an `exec` into it (nothing is typed inside; `make dev-shell` opens a
# shell there). What it writes lands in your checkout through the bind mount.

SHELL       := /bin/bash
.SHELLFLAGS := -o pipefail -c

# --- settings ----------------------------------------------------------------

# The engine of the dev container (not oci_engine, which is what ilmek uses for
# your projects). Podman unless your environment says otherwise:
#   CONTAINER_ENGINE=docker            # or nerdctl, finch, ...
#   COMPOSE_CMD="docker-compose"       # standalone compose binary if needed
#   COMPOSE_OVERRIDE=                  # empty for base compose.yaml only (e.g. VM engines)
CONTAINER_ENGINE ?= podman
COMPOSE_CMD      ?= $(CONTAINER_ENGINE) compose
COMPOSE_OVERRIDE ?= compose.$(if $(findstring podman,$(notdir $(CONTAINER_ENGINE))),podman,docker).yaml
COMPOSE_FILES     = -f compose.yaml $(if $(COMPOSE_OVERRIDE),-f $(COMPOSE_OVERRIDE))
PREFIX           ?= $(HOME)/.local/bin
FUZZTIME         ?= 30s
TARGET           ?= $(DEV_CONTAINER)

# compose reads these names from here (see COMPOSE), so each is written once.
NAME          := $(notdir $(CURDIR))
DEV_CONTAINER := $(NAME)-dev
DEV_IMAGE     := localhost/$(shell echo '$(NAME)' | tr '[:upper:]' '[:lower:]')-dev:local
CONTAINER_DIR := /workspaces/$(NAME)
COMPOSE        = DEV_IMAGE=$(DEV_IMAGE) DEV_CONTAINER=$(DEV_CONTAINER) DEV_DIR=$(CONTAINER_DIR) DEV_UID=$$(id -u) DEV_GID=$$(id -g) \
                 $(COMPOSE_CMD) $(COMPOSE_FILES)
EXEC           = $(CONTAINER_ENGINE) exec -w $(CONTAINER_DIR) $(DEV_CONTAINER)

# -buildvcs=false: git inside the container refuses the bind-mounted checkout, so
# the version comes from git on the host and is handed to the linker. These two
# use = so that only the commands that build run git, never `make help`.
MODULE  = $(shell sed -n 's/^module //p' go.mod)
VERSION = $(shell git describe --tags --always --dirty 2>/dev/null)
GOBUILD = $(EXEC) env CGO_ENABLED=0 go build -tags release -trimpath -buildvcs=false -ldflags='-s -w -X $(MODULE)/internal/cli.stampedVersion=$(VERSION)'

# Test output: a line per package, every failure with its messages, a race report
# whole. --line-buffered: results appear as they come, not all at the end (there
# is no terminal through `exec`, so grep would otherwise write in big blocks).
FILTER := grep --line-buffered -E '^(ok|FAIL|---|panic)|\.go:[0-9]+:|^        |^WARNING: DATA RACE|^(Previous )?([Rr]ead|[Ww]rite) at |^Goroutine [0-9]+ |^  [A-Za-z].*\)$$|\.go:[0-9]+ \+0x'

.DEFAULT_GOAL := help
.PHONY: help version install clean agents build fmt lint test vuln fuzz test-live \
        require-dev-container dev-build dev-up dev-down dev-shell dev-rebuild

##@ Build and check (they run in the dev container, which must be running)
agents: require-dev-container ## build and compress the embedded Linux agents (amd64, arm64)
	$(EXEC) sh -ec 'mkdir -p internal/agent/embedded; for arch in amd64 arm64; do \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /tmp/ilmek-agent-$$arch ./cmd/ilmek-agent; \
	  gzip -n -9 -c /tmp/ilmek-agent-$$arch > internal/agent/embedded/ilmek-agent-linux-$$arch.gz; \
	  rm -f /tmp/ilmek-agent-$$arch; \
	done'

build: agents ## build ./ilmek, the way a release is built
	$(GOBUILD) -o ilmek .

install: build ## build, then put the binary in PREFIX
	mkdir -p "$(PREFIX)" && install -m 755 ilmek "$(PREFIX)/ilmek"
	@$(MAKE) --no-print-directory version

fmt: require-dev-container ## format the code (lint only checks it)
	$(EXEC) golangci-lint fmt

# Besides the linters this checks gofmt (see .golangci.yml). A golangci-lint older
# than the container's Go cannot read its standard library and fails with a wall
# of "export data version" errors that say nothing about what to do: that error is
# recognized here and the fix is said.
lint: require-dev-container ## static analysis and format check (.golangci.yml)
	@out=$$($(EXEC) golangci-lint run ./... 2>&1); code=$$?; printf '%s\n' "$$out"; \
	if [ $$code -ne 0 ] && grep -qE 'export data version|could not load export data' <<<"$$out"; then \
		echo; \
		echo "lint: golangci-lint $$($(EXEC) golangci-lint --version | cut -d' ' -f4) is too old for the Go in this container ($$($(EXEC) go version | cut -d' ' -f3)): it cannot read its standard library."; \
		echo "lint: bump GOLANGCI_LINT_VERSION in dev/Containerfile, then run make dev-rebuild."; \
	fi; \
	exit $$code

test: lint ## before a commit: lint, then the race tests (V=1: full output)
	$(EXEC) go test -count=1 -race $(if $(V),-v) ./... 2>&1 | $(if $(V),cat,$(FILTER))

# Not part of `make test`: it needs the network and a database that changes every
# day, so a gate built on it would not give the same answer twice. Source only: a
# scan of a binary built from this tree with this Go would repeat it. It belongs
# to release files, which can differ (another architecture, another Go).
vuln: require-dev-container ## known vulnerabilities in what the code calls (needs network)
	$(EXEC) govulncheck ./...

# Every Fuzz* test, so a new one is never forgotten. The name is anchored: -fuzz
# takes a pattern, and one that matches two tests makes go test refuse to run.
fuzz: require-dev-container ## fuzz every Fuzz* test for FUZZTIME each (default 30s)
	@set -e; for pkg in $$($(EXEC) go list ./...); do \
	  for t in $$($(EXEC) go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
	    echo "fuzzing $$t in $$pkg"; \
	    $(EXEC) go test -run '^$$' -fuzz "^$$t\$$" -fuzztime=$(FUZZTIME) $$pkg; \
	  done; \
	done

# The tests are compiled in the container, with the binary they inject into it,
# and run on the host against that container.
test-live: agents ## tests against a real container: TARGET=<name> (default: dev)
	$(EXEC) env CGO_ENABLED=0 go test -tags release -c -o live.test ./internal/matcache
	$(GOBUILD) -o ilmek .
	@ILMEK_LIVE_CONTAINER=$(TARGET) ILMEK_LIVE_ENGINE=$(CONTAINER_ENGINE) ILMEK_LIVE_BIN=$(CURDIR)/ilmek \
		./live.test -test.v -test.run TestLive 2>&1 | $(FILTER)

require-dev-container:
	@[ "$$($(CONTAINER_ENGINE) inspect --type container -f '{{.State.Running}}' $(DEV_CONTAINER) 2>/dev/null)" = true ] || { echo "the dev container $(DEV_CONTAINER) is not running: start it first (make dev-up)."; exit 1; }

##@ The dev container (run on the host)

# Builds only when dev/Containerfile changed since the image was built. Its hash is
# kept on the image as a label, so "nothing changed" is one inspect and not a
# cached build walking every step. The build's output is shown only on failure,
# and the image that loses the tag is removed by id (a prune would take other
# untagged images too).
dev-build: ## build the dev image if dev/Containerfile changed
	@set -eu; \
	want=$$( { sha256sum dev/Containerfile 2>/dev/null || shasum -a 256 dev/Containerfile; } | cut -c1-16); \
	[ -n "$$want" ] || { echo "failed to hash dev/Containerfile" >&2; exit 1; }; \
	have=$$($(CONTAINER_ENGINE) image inspect -f '{{if .Config}}{{with .Config.Labels}}{{index . "ilmek.recipe"}}{{end}}{{end}}' $(DEV_IMAGE) 2>/dev/null || true); \
	if [ "$$want" = "$$have" ]; then echo "$(DEV_IMAGE) is up to date ($$want)"; exit 0; fi; \
	echo "building $(DEV_IMAGE) ($$want): a few minutes if the tools changed"; \
	old=$$($(CONTAINER_ENGINE) image inspect -f '{{.Id}}' $(DEV_IMAGE) 2>/dev/null || true); \
	log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
	if ! $(CONTAINER_ENGINE) build --label ilmek.recipe=$$want -t $(DEV_IMAGE) -f dev/Containerfile dev >"$$log" 2>&1; then cat "$$log"; exit 1; fi; \
	new=$$($(CONTAINER_ENGINE) image inspect -f '{{.Id}}' $(DEV_IMAGE) 2>/dev/null || true); \
	if [ -n "$$old" ] && [ "$$old" != "$$new" ]; then $(CONTAINER_ENGINE) rmi "$$old" >/dev/null 2>&1 || true; fi; \
	echo "built $(DEV_IMAGE)"

dev-up: dev-build ## build the image if needed, start the dev container
	$(COMPOSE) up -d

dev-down: ## stop and remove the dev container
	$(COMPOSE) down

dev-shell: require-dev-container ## open a shell in the dev container
	$(CONTAINER_ENGINE) exec -it -w $(CONTAINER_DIR) $(DEV_CONTAINER) bash

# `up` keeps a running container, and not every compose provider notices a new
# image: down and up always give a container from the new one.
dev-rebuild: ## recreate the container from a freshly built image
	@$(MAKE) --no-print-directory dev-down
	@$(MAKE) --no-print-directory dev-up

##@ Other
version: ## version of this checkout and of the installed ilmek
	@echo "this checkout:  $(if $(VERSION),$(VERSION),unknown - git cannot describe this checkout)"
	@found=$$(command -v ilmek 2>/dev/null); \
	if [ -z "$$found" ]; then \
		echo "installed:      none on PATH (is $(PREFIX) in your PATH?)"; \
	else \
		inst=$$("$$found" version 2>/dev/null | sed -E 's/^ilmek //; s/ \(go[^)]*\)$$//'); \
		echo "installed:      $$inst  ($$found)"; \
		[ -z "$(VERSION)" ] || [ "$$inst" = "$(VERSION)" ] || echo "                ^ not the version of this checkout"; \
		[ "$$found" -ef "$(PREFIX)/ilmek" ] || echo "                ^ make install puts it in $(PREFIX), but the one on PATH is another file: see which -a ilmek"; \
	fi

clean: ## remove the built files
	rm -rf ilmek live.test internal/agent/embedded

help: ## show this list
	@echo "engine: $(CONTAINER_ENGINE) ($(COMPOSE_CMD) $(COMPOSE_FILES))"
	@echo "variables: V=1 full test output, FUZZTIME=$(FUZZTIME), TARGET=<container> for test-live"
	@echo "           PREFIX=$(PREFIX)"
	@echo "           CONTAINER_ENGINE=podman|docker|..., COMPOSE_CMD='<engine> compose'"
	@echo "           COMPOSE_OVERRIDE=compose.podman.yaml|compose.docker.yaml|''"
	@awk -F':.*## ' '/^##@ /{printf "\n%s\n", substr($$0, 5)} /^[a-z-]+:.*## /{printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
