# Build, test and install lsp-adapter. `make help` lists the commands, and
# `make where` says where make thinks it is running.
#
# Go lives only in the dev container, so the Go version of the host never
# matters. You can type every command in either place:
#
#   build, test, test-full, lint, vuln, fuzz   run in the dev container. Typed on the host,
#                                  make runs them there for you, through the
#                                  container engine.
#   install, test-live             need the host (the engine, and PREFIX, are
#                                  there). Their Go part runs in the dev
#                                  container. Typed inside it, they say so and
#                                  stop: nothing inside can reach the host.
#   help, where, version, clean    anywhere.
#   set-engine, dev-up, dev-down   need the host (they run the engine).
#
# compose.yaml sets LSP_ADAPTER_IN_DEV=1 in the dev container; that is how make
# knows which place it is in. Anywhere else the variable is not set. To run a
# dev-container command on the host on purpose (a host with the right Go):
#
#   make build LSP_ADAPTER_IN_DEV=1

SHELL       := /bin/bash
.SHELLFLAGS := -o pipefail -c

# These must match compose.yaml (container_name, and where it mounts the repo).
DEV_CONTAINER := lsp-adapter-dev
CONTAINER_DIR := /workspaces/lsp-adapter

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

# The host decides the version, because the host owns the git checkout: when a
# command is run in the dev container for you it is told the version (see the
# forwarding rule below), so that a build is stamped the same whatever git
# thinks of the bind-mounted checkout from inside. -buildvcs=false is the other
# half: Go would stamp the build from git itself, and fail the whole build
# ("error obtaining VCS status") when git refuses the checkout.
# Static, and the same file for the same commit (see "Install" in the README).
# These use = and not := on purpose: they are only evaluated by the commands
# that build, so `make help` and the host-side commands never run git or go.
MODULE  = $(shell sed -n 's/^module //p' go.mod)
VERSION = $(shell git describe --tags --always --dirty 2>/dev/null)
GOBUILD = CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w -X $(MODULE)/internal/cli.stampedVersion=$(VERSION)"

# Runs a command in the dev container, from the host. It passes the variable
# itself, so this works even in a container made before compose.yaml set it.
EXEC_DEV = $(ENGINE) exec -e LSP_ADAPTER_IN_DEV=1 -w $(CONTAINER_DIR) $(DEV_CONTAINER)

# The commands that run in the dev container.
DEV_COMMANDS := build test test-full lint vuln fuzz live-files dev-sync

# One line per package plus every failure and its messages; the rest is hidden.
# A data race report is kept whole (its header, who read and wrote, and the
# frames): "race detected" alone does not say where.
# --line-buffered: grep writes at once what it finds instead of in big blocks.
# Without it, results typed on the host (through `podman exec`, which gives no
# terminal, so a pipe) all come at the end; with a terminal they came as they
# were found. Measured: four results that finish at 7s, 12s, 13s and 13s all
# showed up at 17s.
FILTER := grep --line-buffered -E '^(ok|FAIL|---|panic)|\.go:[0-9]+:|^        |^WARNING: DATA RACE|^(Previous )?([Rr]ead|[Ww]rite) at |^Goroutine [0-9]+ |^  [A-Za-z].*\)$$|\.go:[0-9]+ \+0x'

IN_DEV := $(filter 1,$(LSP_ADAPTER_IN_DEV))
WHERE   = make sees: $(if $(IN_DEV),the dev container  (LSP_ADAPTER_IN_DEV=1),the host  (LSP_ADAPTER_IN_DEV is $(if $(LSP_ADAPTER_IN_DEV),\"$(LSP_ADAPTER_IN_DEV)\",not set)))

ENGINE_SAYS = engine: $(ENGINE)$(if $(ENGINE_LOCAL),  (set in Makefile.local; make set-engine changes it))

.PHONY: help where version $(DEV_COMMANDS) install test-live clean require-host require-dev-container set-engine dev-up dev-down

help: ## list the commands
	@echo "$(WHERE)"
	@echo "$(ENGINE_SAYS)"
	@echo "Typed on the host, the Go commands run in $(DEV_CONTAINER) for you. [host only] ones refuse to run inside it."
	@echo
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/'

where: ## say whether make is in the dev container or on the host, and which engine
	@echo "$(WHERE)"
	@echo "$(ENGINE_SAYS)"

version: ## show the version of this checkout, and of the lsp-adapter that is installed
	@echo "this checkout:  $(if $(VERSION),$(VERSION),unknown - git cannot describe this checkout)"
	@found=$$(command -v lsp-adapter 2>/dev/null); \
	if [ -z "$$found" ]; then \
		echo "installed:      none on PATH (is $(PREFIX) in your PATH?)"; \
	else \
		inst=$$("$$found" version 2>/dev/null | sed -E 's/^lsp-adapter //; s/ \(go[^)]*\)$$//'); \
		echo "installed:      $$inst  ($$found)"; \
		[ -z "$(VERSION)" ] || [ "$$inst" = "$(VERSION)" ] || echo "                ^ not the version of this checkout"; \
		[ "$$found" -ef "$(PREFIX)/lsp-adapter" ] || echo "                ^ make install puts it in $(PREFIX), but the one on PATH is another file: see which -a lsp-adapter"; \
	fi

# --- the places --------------------------------------------------------------

ifeq ($(IN_DEV),1)

# In the dev container: the Go commands run here, and the host commands cannot.
require-host:
	@echo "make $(MAKECMDGOALS) runs on the host, because it needs the container engine (or the host's files), and this is the dev container."
	@exit 1

build: ## build ./lsp-adapter, the way a release is built
	$(GOBUILD) -o lsp-adapter .

test: ## everything before a commit: gofmt, vet, lint, tests with -race (short output)
	@out=$$(gofmt -l .); [ -z "$$out" ] || { echo "not formatted:"; echo "$$out"; exit 1; }
	go vet ./...
	@$(MAKE) --no-print-directory lint
	go test -count=1 -race ./... 2>&1 | $(FILTER)

# golangci-lint reads the standard library the way the container's Go compiled
# it, and can only read what it is new enough to know. When the Go in the
# container outruns it, it stops with a wall of "could not import" errors that
# ends in "export data version N is greater than maximum supported version M"
# and says nothing about what to do. That error is what is looked for here, and
# not a comparison of Go versions: two releases of golangci-lint that both say
# "built with go1.27.0" behaved differently against the same compiler.
lint: ## static analysis with golangci-lint; the rules, and every exception, are in .golangci.yml
	@out=$$(golangci-lint run ./... 2>&1); code=$$?; \
	printf '%s\n' "$$out"; \
	if [ $$code -ne 0 ]; then \
		case "$$out" in *"export data version"*|*"could not load export data"*) \
			echo; \
			echo "lint: $$(golangci-lint --version | sed 's/ built with.*//; s/ has version//') is too old for the Go in this container ($$(go env GOVERSION)): it cannot read its standard library."; \
			echo "lint: bump GOLANGCI_LINT_VERSION and the two checksums in dev-sync-tools.sh (from the release's checksums.txt), then restart the container: it installs the new one by itself." ;; \
		esac; \
	fi; \
	exit $$code

# Not part of `make test`: it needs the network and reads a database that
# changes every day, so the same commit could pass today and fail tomorrow,
# and a gate before a commit has to give the same answer twice. Run it now and
# then, and before a release. The program is scanned as it is built for
# release (stripped); if govulncheck ever says it cannot read it, build one
# without -s -w for the scan.
vuln: build ## known vulnerabilities in what the code calls (govulncheck, needs the network)
	@command -v govulncheck >/dev/null || { echo "govulncheck is not installed: see tools/govulncheck/go.mod (one go get -tool, then ./dev-sync-tools.sh)"; exit 1; }
	govulncheck ./...
	govulncheck -mode=binary lsp-adapter

test-full: ## the same tests with all of their output
	go test -count=1 -race -v ./...

# Finds every Fuzz* test in the project and runs each for FUZZTIME, so that a new
# fuzz test is never forgotten. The name is anchored: -fuzz takes a pattern, and
# one that matches two tests (FuzzParse also matches FuzzParseFormatSteps) makes
# go test refuse to run at all.
fuzz: ## fuzz every Fuzz* test in the project for FUZZTIME each (default 30s)
	@set -e; for pkg in $$(go list ./...); do \
	  for t in $$(go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
	    echo "fuzzing $$t in $$pkg"; \
	    go test -run '^$$' -fuzz "^$$t\$$" -fuzztime=$(FUZZTIME) $$pkg; \
	  done; \
	done

# Brings the tools in /go/bin in line with the recipe in git. The container does
# it by itself at every start; this is for applying a change without a restart.
dev-sync: ## bring the dev container's tools (gopls, golangci-lint, ...) in line with the recipe in git, now
	./dev-sync-tools.sh

# The two files test-live runs: the compiled tests and the binary they inject
# into the container.
live-files:
	CGO_ENABLED=0 go test -c -o live.test ./internal/matcache
	$(GOBUILD) -o lsp-adapter .

else

# On the host: the Go commands are run in the dev container, through the engine.
require-host:
	@:

$(DEV_COMMANDS): require-dev-container
	@echo "[host] running in $(DEV_CONTAINER): make $@"
	@$(EXEC_DEV) make --no-print-directory $@ FUZZTIME=$(FUZZTIME) VERSION='$(VERSION)'

endif

require-dev-container:
	@[ "$$($(ENGINE) inspect -f '{{.State.Running}}' $(DEV_CONTAINER) 2>/dev/null)" = true ] || { echo "the dev container $(DEV_CONTAINER) is not running: start it first (make dev-up)."; exit 1; }

# --- only on the host --------------------------------------------------------

set-engine: ## [host only] remember the engine for this checkout: make set-engine ENGINE=docker (or podman)
	@[ "$(origin ENGINE)" = "command line" ] || { echo "say which engine: make set-engine ENGINE=docker (or ENGINE=podman). It is $(ENGINE) now."; exit 1; }
	@case "$(ENGINE)" in podman|docker) ;; *) echo "ENGINE must be podman or docker, not \"$(ENGINE)\"."; exit 1;; esac
	@printf '%s\n' "$(ENGINE)" > Makefile.local
	@echo "engine for this checkout: $(ENGINE) (kept in Makefile.local)"

dev-up: require-host ## [host only] start the dev container (compose.yaml for podman, compose.docker.yaml for docker)
	LSP_ADAPTER_UID=$$(id -u) LSP_ADAPTER_GID=$$(id -g) $(ENGINE) compose -f $(COMPOSE_FILE) up -d

dev-down: require-host ## [host only] stop and remove the dev container
	LSP_ADAPTER_UID=$$(id -u) LSP_ADAPTER_GID=$$(id -g) $(ENGINE) compose -f $(COMPOSE_FILE) down

install: require-host build ## [host only] build, then put the binary in PREFIX (default ~/.local/bin)
	install -D -m 755 lsp-adapter $(PREFIX)/lsp-adapter
	@$(MAKE) --no-print-directory version

test-live: require-host live-files ## [host only] tests against a real container: TARGET=<name>, default the dev container
	@LSP_ADAPTER_LIVE_CONTAINER=$(TARGET) LSP_ADAPTER_LIVE_ENGINE=$(ENGINE) LSP_ADAPTER_LIVE_BIN=$(CURDIR)/lsp-adapter \
		./live.test -test.v -test.run TestLive 2>&1 | $(FILTER)

clean: ## remove the built files
	rm -f lsp-adapter live.test
