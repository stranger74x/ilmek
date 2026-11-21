# Build, test and install ilmek. `make help` lists the commands (the
# README, "Developing ilmek itself", has the long version).
#
# make runs on the host, always. Go lives only in the dev container, so the Go of
# the host never matters: every Go command here is a `podman exec` (or docker) into
# the container, and the files it writes (the binary, formatted code) land in
# your checkout through the bind mount. Nothing is typed inside the container;
# `make dev-shell` opens one if you want to look around.

SHELL       := /bin/bash
.SHELLFLAGS := -o pipefail -c

# These must match compose.yaml (container_name, the image, and where it mounts
# the repo); a test checks it. The image is built from tools/Containerfile here,
# and not by compose: the same command for podman and docker, and for every
# compose provider (which disagree about when `build:` rebuilds).
DEV_CONTAINER := ilmek-dev
DEV_IMAGE     := localhost/ilmek-dev:local
CONTAINER_DIR := /workspaces/ilmek

# Makefile.local is not in git. `make set-engine ENGINE=docker` writes it, so
# you say which engine you use once per checkout and never type it again. It
# holds one word, the engine. It is read as plain text and never run as make
# code: it is not in git, and the project is writable from the container, so
# anything else in it would be a way for the container to run a command on the
# host without git showing it. Typing ENGINE=... on the command line still
# wins over it. (Reading a file this way needs GNU make 4.2 or newer.)
ENGINE_LOCAL := $(strip $(file < Makefile.local))
ifneq ($(filter-out podman docker,$(ENGINE_LOCAL)),)
$(error Makefile.local must hold just "podman" or "docker", not "$(ENGINE_LOCAL)". Delete it (rm Makefile.local); if you did not write it, look at what changed your project)
endif

ENGINE   ?= $(if $(ENGINE_LOCAL),$(ENGINE_LOCAL),podman)
# The compose file of the dev container: the docker one for docker.
COMPOSE_FILE = $(if $(filter docker,$(ENGINE)),compose.docker.yaml,compose.yaml)
PREFIX   ?= $(HOME)/.local/bin
FUZZTIME ?= 30s
# The container test-live runs against: the dev container unless told otherwise.
TARGET   ?= $(DEV_CONTAINER)

# -buildvcs=false: Go would stamp the build from git itself, and fail the whole
# build ("error obtaining VCS status") when git, inside the container, refuses
# the bind-mounted checkout. The version is worked out here, on the host, which
# owns the checkout, and handed to the linker.
# Static, and the same file for the same commit (see "Install" in the README).
# These use = and not := on purpose: they are only evaluated by the commands
# that build, so `make help` never runs git.
MODULE  = $(shell sed -n 's/^module //p' go.mod)
VERSION = $(shell git describe --tags --always --dirty 2>/dev/null)

# Runs a command in the dev container.
EXEC    = $(ENGINE) exec -w $(CONTAINER_DIR) $(DEV_CONTAINER)
GOBUILD = $(EXEC) env CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags='-s -w -X $(MODULE)/internal/cli.stampedVersion=$(VERSION)'

# The commands that need the dev container to be running.
DEV_COMMANDS := build fmt test lint vuln fuzz live-files

# One line per package plus every failure and its messages; the rest is hidden.
# A data race report is kept whole (its header, who read and wrote, and the
# frames): "race detected" alone does not say where.
# --line-buffered: grep writes at once what it finds instead of in big blocks.
# Without it, results typed on the host (through `podman exec`, which gives no
# terminal, so a pipe) all come at the end; with a terminal they came as they
# were found. Measured: four results that finish at 7s, 12s, 13s and 13s all
# showed up at 17s.
FILTER := grep --line-buffered -E '^(ok|FAIL|---|panic)|\.go:[0-9]+:|^        |^WARNING: DATA RACE|^(Previous )?([Rr]ead|[Ww]rite) at |^Goroutine [0-9]+ |^  [A-Za-z].*\)$$|\.go:[0-9]+ \+0x'

.DEFAULT_GOAL := help
.PHONY: help version $(DEV_COMMANDS) install test-live clean require-dev-container set-engine dev-build dev-up dev-down dev-rebuild dev-shell

# --- the Go commands: run in the dev container ------------------------------

$(DEV_COMMANDS): require-dev-container

##@ Build and check (they run in the dev container, which must be running)
build: ## build ./ilmek, the way a release is built
	$(GOBUILD) -o ilmek .

install: build ## build, then put the binary in PREFIX
	install -D -m 755 ilmek $(PREFIX)/ilmek
	@$(MAKE) --no-print-directory version

fmt: ## format the code (test only checks it)
	$(EXEC) gofmt -l -w .

test: ## before a commit: gofmt, vet, lint, race tests (V=1: full output)
	@out=$$($(EXEC) gofmt -l .); [ -z "$$out" ] || { echo "not formatted (make fmt fixes it):"; echo "$$out"; exit 1; }
	$(EXEC) go vet ./...
	@$(MAKE) --no-print-directory lint
	$(EXEC) go test -count=1 -race $(if $(V),-v) ./... 2>&1 | $(if $(V),cat,$(FILTER))

# golangci-lint reads the standard library the way the container's Go compiled
# it, and can only read what it is new enough to know. When the Go in the
# container outruns it, it stops with a wall of "could not import" errors that
# ends in "export data version N is greater than maximum supported version M"
# and says nothing about what to do. That error is what is looked for here, and
# not a comparison of Go versions: two releases of golangci-lint that both say
# "built with go1.27.0" behaved differently against the same compiler.
lint: ## static analysis (golangci-lint, rules in .golangci.yml)
	@out=$$($(EXEC) golangci-lint run ./... 2>&1); code=$$?; \
	printf '%s\n' "$$out"; \
	if [ $$code -ne 0 ]; then \
		case "$$out" in *"export data version"*|*"could not load export data"*) \
			echo; \
			echo "lint: $$($(EXEC) golangci-lint --version | sed 's/ built with.*//; s/ has version//') is too old for the Go in this container ($$($(EXEC) go env GOVERSION)): it cannot read its standard library."; \
			echo "lint: bump GOLANGCI_LINT_VERSION and the two checksums in tools/Containerfile (from the release's checksums.txt), then run make dev-rebuild." ;; \
		esac; \
	fi; \
	exit $$code

# Not part of `make test`: it needs the network and reads a database that
# changes every day, so the same commit could pass today and fail tomorrow,
# and a gate before a commit has to give the same answer twice. Run it now and
# then, and before a release. The program is scanned as it is built for
# release (stripped); if govulncheck ever says it cannot read it, build one
# without -s -w for the scan.
vuln: build ## known vulnerabilities in what the code calls (needs network)
	@$(EXEC) sh -c 'command -v govulncheck' >/dev/null || { echo "govulncheck is not in the image: see tools/govulncheck/go.mod (one go get -tool, then make dev-rebuild)"; exit 1; }
	$(EXEC) govulncheck ./...
	$(EXEC) govulncheck -mode=binary ilmek

# Finds every Fuzz* test in the project and runs each for FUZZTIME, so that a new
# fuzz test is never forgotten. The name is anchored: -fuzz takes a pattern, and
# one that matches two tests (FuzzParse also matches FuzzParseFormatSteps) makes
# go test refuse to run at all.
fuzz: ## fuzz every Fuzz* test for FUZZTIME each (default 30s)
	@set -e; for pkg in $$($(EXEC) go list ./...); do \
	  for t in $$($(EXEC) go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
	    echo "fuzzing $$t in $$pkg"; \
	    $(EXEC) go test -run '^$$' -fuzz "^$$t\$$" -fuzztime=$(FUZZTIME) $$pkg; \
	  done; \
	done

test-live: live-files ## tests against a real container: TARGET=<name> (default: dev)
	@ILMEK_LIVE_CONTAINER=$(TARGET) ILMEK_LIVE_ENGINE=$(ENGINE) ILMEK_LIVE_BIN=$(CURDIR)/ilmek \
		./live.test -test.v -test.run TestLive 2>&1 | $(FILTER)

# The two files test-live runs: the compiled tests and the binary they inject
# into the container.
live-files:
	$(EXEC) env CGO_ENABLED=0 go test -c -o live.test ./internal/matcache
	$(GOBUILD) -o ilmek .

require-dev-container:
	@[ "$$($(ENGINE) inspect -f '{{.State.Running}}' $(DEV_CONTAINER) 2>/dev/null)" = true ] || { echo "the dev container $(DEV_CONTAINER) is not running: start it first (make dev-up)."; exit 1; }

# --- the dev container itself, and what needs the host ------------------------

# The image is built only when tools/ (the Containerfile and the pins next to
# it) is not what the image was built from. The build puts a fingerprint of
# tools/ on the image as a label; here the current one is compared with it, which
# is a few files and one `image inspect`, instead of the engine walking every
# build step to find out that everything is cached. The build's output is shown
# only if it fails.
#
# Nothing is left untagged, and nothing is pruned. A multi-stage build leaves an
# image per stage, and a rebuilt tag leaves the old image without a name. So each
# stage of the Containerfile (every "FROM ... AS name") is built on its own with
# a tag of its own, the final image is built from the cache of those, and then
# the stage tags are removed by name and the old image by the id it had before.
# An old image that a running container still uses cannot be removed: it stays
# until `make dev-rebuild`, which removes the container first.
RECIPE_LABEL := ilmek.recipe
STAGE_TAG    := localhost/ilmek-dev-stage

##@ The dev container (run on the host)
dev-build: ## build the dev image if tools/ changed
	@want=$$(cd tools && find . -type f | LC_ALL=C sort | xargs sha256sum | sha256sum | cut -c1-16); \
	have=$$($(ENGINE) image inspect -f '{{index .Config.Labels "$(RECIPE_LABEL)"}}' $(DEV_IMAGE) 2>/dev/null); \
	if [ "$$want" = "$$have" ]; then echo "$(DEV_IMAGE) is up to date (tools/ $$want)"; exit 0; fi; \
	echo "building $(DEV_IMAGE) from tools/ ($$want): a minute or two if the tools changed"; \
	log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
	old=$$($(ENGINE) image inspect -f '{{.Id}}' $(DEV_IMAGE) 2>/dev/null); \
	stages=$$(sed -n 's/^FROM .* AS \(.*\)$$/\1/p' tools/Containerfile); \
	for st in $$stages; do \
		$(ENGINE) build --target "$$st" -t "$(STAGE_TAG)-$$st:build" -f tools/Containerfile tools >>"$$log" 2>&1 || { cat "$$log"; exit 1; }; \
	done; \
	$(ENGINE) build --label $(RECIPE_LABEL)=$$want -t $(DEV_IMAGE) -f tools/Containerfile tools >>"$$log" 2>&1 || { cat "$$log"; exit 1; }; \
	new=$$($(ENGINE) image inspect -f '{{.Id}}' $(DEV_IMAGE) 2>/dev/null); \
	for st in $$stages; do $(ENGINE) rmi "$(STAGE_TAG)-$$st:build" >/dev/null 2>&1 || true; done; \
	if [ -n "$$old" ] && [ "$$old" != "$$new" ]; then $(ENGINE) rmi "$$old" >/dev/null 2>&1 || true; fi; \
	echo "built $(DEV_IMAGE)"

# Every compose command of the dev container: compose.docker.yaml wants the
# user and group id, compose.yaml (keep-id) ignores them.
COMPOSE = ILMEK_UID=$$(id -u) ILMEK_GID=$$(id -g) $(ENGINE) compose -f $(COMPOSE_FILE)

dev-up: dev-build ## build the image if needed, start the dev container
	$(COMPOSE) up -d

dev-down: ## stop and remove the dev container
	$(COMPOSE) down

dev-shell: require-dev-container ## open a shell in the dev container
	$(ENGINE) exec -it -w $(CONTAINER_DIR) $(DEV_CONTAINER) bash

# `up` alone keeps a container that is running, and not every compose provider
# notices a new image; down and up always give a container from the new one.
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
	rm -f ilmek live.test


set-engine: ## remember the engine: make set-engine ENGINE=docker|podman
	@[ "$(origin ENGINE)" = "command line" ] || { echo "say which engine: make set-engine ENGINE=docker (or ENGINE=podman). It is $(ENGINE) now."; exit 1; }
	@case "$(ENGINE)" in podman|docker) ;; *) echo "ENGINE must be podman or docker, not \"$(ENGINE)\"."; exit 1;; esac
	@printf '%s\n' "$(ENGINE)" > Makefile.local
	@echo "engine for this checkout: $(ENGINE) (kept in Makefile.local)"

help: ## show this list
	@echo "engine: $(ENGINE)$(if $(ENGINE_LOCAL),  (kept in Makefile.local))"
	@echo "variables: V=1 full test output, FUZZTIME=$(FUZZTIME), TARGET=<container> for test-live,"
	@echo "           PREFIX=$(PREFIX), ENGINE=podman|docker"
	@awk -F':.*## ' 'NR==FNR { if ($$0 ~ /^[a-z-]+:.*## / && length($$1) > w) w = length($$1); next } /^##@ / { printf "\n%s\n", substr($$0, 5); next } /^[a-z-]+:.*## / { printf "  %-" w "s  %s\n", $$1, $$2 }' $(MAKEFILE_LIST) $(MAKEFILE_LIST)
