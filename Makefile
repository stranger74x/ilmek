# The same commands as in the README, so there is one way to run each.
# `make help` lists them.

SHELL := /bin/bash
.SHELLFLAGS := -o pipefail -c

PREFIX   ?= $(HOME)/.local/bin
FUZZTIME ?= 30s

# Static, and the same file for the same commit (see "Install" in the README).
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags="-s -w"

.PHONY: help build install test test-full fuzz live live-build clean

help: ## list the commands
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/'

build: ## build ./lsp-adapter, the way a release is built
	$(GOBUILD) -o lsp-adapter .

install: ## build and put it in PREFIX (default ~/.local/bin)
	$(GOBUILD) -o $(PREFIX)/lsp-adapter .

# One line per package plus every failure and its messages; the rest is hidden.
FILTER := grep -E '^(ok|FAIL|---|panic)|\.go:[0-9]+:'

test: ## everything before a commit: gofmt, vet, tests with -race (short output)
	@out=$$(gofmt -l .); [ -z "$$out" ] || { echo "not formatted:"; echo "$$out"; exit 1; }
	go vet ./...
	go test -count=1 -race ./... 2>&1 | $(FILTER)

test-full: ## the same tests with all of their output
	go test -count=1 -race -v ./...

fuzz: ## fuzz the three parsers for FUZZTIME each (default 30s)
	go test -run xxx -fuzz=FuzzBody -fuzztime=$(FUZZTIME) ./internal/rewrite
	go test -run xxx -fuzz=FuzzReadTarEntry -fuzztime=$(FUZZTIME) ./internal/matcache
	go test -run xxx -fuzz=FuzzParse -fuzztime=$(FUZZTIME) ./internal/config

live-build: ## in the dev container: build ./live.test and ./lsp-adapter, so `make live` works on a host without Go
	CGO_ENABLED=0 go test -c -o live.test ./internal/matcache
	$(GOBUILD) -o lsp-adapter .

live: ## tests against a real container: make live CONTAINER=lsp-adapter-dev
	@[ -n "$(CONTAINER)" ] || { echo "usage: make live CONTAINER=<running container name>"; exit 1; }
	@if command -v go >/dev/null; then run='go test -count=1 -v -run TestLive ./internal/matcache'; \
	else [ -x live.test ] && [ -x lsp-adapter ] || { echo "no Go here: run 'make live-build' in the dev container first"; exit 1; }; \
	run='LSP_ADAPTER_LIVE_BIN=$(CURDIR)/lsp-adapter ./live.test -test.v -test.run TestLive'; fi; \
	LSP_ADAPTER_LIVE_CONTAINER=$(CONTAINER) bash -c "$$run" 2>&1 | grep -E '^(--- |PASS|FAIL|ok)|live:'

clean: ## remove the built binaries
	rm -f lsp-adapter live.test
