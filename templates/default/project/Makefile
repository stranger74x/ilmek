NAME             := $(notdir $(CURDIR))
# Override as needed:
#   CONTAINER_ENGINE=docker            # or nerdctl, finch, ...
#   COMPOSE_CMD="docker-compose"       # standalone compose binary if needed
#   COMPOSE_OVERRIDE=                  # empty for base compose.yaml only (e.g. VM engines)
#   FORCE=1 make dev-rebuild           # force fresh image build (--pull --no-cache)
CONTAINER_ENGINE ?= podman
COMPOSE_CMD      ?= $(CONTAINER_ENGINE) compose
COMPOSE_OVERRIDE ?= compose.$(if $(findstring podman,$(notdir $(CONTAINER_ENGINE))),podman,docker).yaml
COMPOSE_FILES     = -f compose.yaml $(if $(COMPOSE_OVERRIDE),-f $(COMPOSE_OVERRIDE))
FORCE            ?=

DEV_CONTAINER := $(NAME)-dev
DEV_IMAGE     := localhost/$(shell NAME='$(subst ','\'',$(NAME))' sh -c 'printf "%s" "$$NAME" | LC_ALL=C tr "[:upper:]" "[:lower:]"')-dev:local
DEV_DIR       := /workspaces/$(NAME)
EXEC          := $(CONTAINER_ENGINE) exec -w "$(DEV_DIR)" "$(DEV_CONTAINER)"
# compose reads its names from here: compose.yaml + optional engine override
COMPOSE        = DEV_IMAGE="$(DEV_IMAGE)" DEV_CONTAINER="$(DEV_CONTAINER)" DEV_DIR="$(DEV_DIR)" DEV_UID=$$(id -u) DEV_GID=$$(id -g) \
                 $(COMPOSE_CMD) $(COMPOSE_FILES)

.DEFAULT_GOAL := help
.PHONY: help dev-build dev-up dev-down dev-shell dev-rebuild require-dev-container

# rebuilds only when dev/Containerfile changed (its hash is kept as an image label),
# shows the build output only on failure, removes the replaced image by id.
# Pass FORCE=1 to pull fresh base images and rebuild without cache.
# If the Containerfile COPYs files: hash them too (find dev -type f | sort | xargs sha256sum | sha256sum).
dev-build: ## build the dev image if dev/Containerfile changed (FORCE=1 to rebuild)
	@set -eu; \
	want=$$( { sha256sum dev/Containerfile 2>/dev/null || shasum -a 256 dev/Containerfile; } | cut -c1-16); \
	[ -n "$$want" ] || { echo "failed to hash dev/Containerfile" >&2; exit 1; }; \
	have=$$($(CONTAINER_ENGINE) image inspect -f '{{if .Config}}{{with .Config.Labels}}{{index . "dev.recipe"}}{{end}}{{end}}' "$(DEV_IMAGE)" 2>/dev/null || true); \
	if [ -z "$(FORCE)" ] && [ "$$want" = "$$have" ]; then echo "$(DEV_IMAGE) is up to date"; exit 0; fi; \
	old=$$($(CONTAINER_ENGINE) image inspect -f '{{.Id}}' "$(DEV_IMAGE)" 2>/dev/null || true); \
	log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
	echo "building $(DEV_IMAGE)"; \
	if ! $(CONTAINER_ENGINE) build $(if $(FORCE),--pull=true --no-cache) --label "dev.recipe=$$want" -t "$(DEV_IMAGE)" -f dev/Containerfile dev >"$$log" 2>&1; then cat "$$log"; exit 1; fi; \
	new=$$($(CONTAINER_ENGINE) image inspect -f '{{.Id}}' "$(DEV_IMAGE)"); \
	if [ -n "$$old" ] && [ "$$old" != "$$new" ]; then $(CONTAINER_ENGINE) rmi "$$old" >/dev/null 2>&1 || true; fi; \
	echo "built $(DEV_IMAGE)"

dev-up: dev-build ## build the image if needed, start the dev container
	$(COMPOSE) up -d

dev-down: ## stop and remove the dev container
	$(COMPOSE) down

dev-shell: require-dev-container ## open a shell in the dev container
	$(CONTAINER_ENGINE) exec -it -w "$(DEV_DIR)" "$(DEV_CONTAINER)" bash

dev-rebuild: ## recreate the container (rebuilds image if dev/Containerfile changed or FORCE=1)
	@$(MAKE) --no-print-directory dev-down
	@$(MAKE) --no-print-directory dev-up

require-dev-container:
	@[ "$$($(CONTAINER_ENGINE) inspect --type container -f '{{.State.Running}}' "$(DEV_CONTAINER)" 2>/dev/null)" = true ] || { echo "$(DEV_CONTAINER) is not running: make dev-up"; exit 1; }

help: ## show this list
	@awk -F':.*## ' '/^[a-zA-Z0-9_.-]+:.*## /{printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# your commands run on the host and reach the container through $(EXEC):
# build: require-dev-container ## build the project
# 	$(EXEC) <command>
