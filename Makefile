# Developer commands for the drone telemetry system. Run `make help` for the list.

SHELL := /bin/bash
.DEFAULT_GOAL := help

# Go tests that need Docker (Testcontainers) carry this build tag;
# `make test` runs them and `make test-unit` leaves them out.
INTEGRATION_TAG := integration

WEB         := web
COMPOSE_DIR := deploy
# deploy/.env holds the shared defaults; an untracked deploy/.env.local overrides them per machine.
ENV_FILES   := --env-file $(COMPOSE_DIR)/.env $(if $(wildcard $(COMPOSE_DIR)/.env.local),--env-file $(COMPOSE_DIR)/.env.local)
COMPOSE     := docker compose --file $(COMPOSE_DIR)/docker-compose.yml $(ENV_FILES)

.PHONY: help doctor lint lint-go lint-web test test-unit test-go test-go-unit test-c test-web \
        web-deps up down logs reset images coverage e2e load

help: ## Show this list
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9][a-z0-9-]*:.*## / {printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

doctor: ## Check that the toolchain is installed
	@./scripts/doctor.sh

# ---- Lint ----------------------------------------------------------------

lint: lint-go lint-web ## Run all linters (golangci-lint, go vet, ESLint, TypeScript)

lint-go:
	golangci-lint run --build-tags $(INTEGRATION_TAG) ./...
	go vet -tags $(INTEGRATION_TAG) ./...

lint-web: web-deps
	pnpm --dir $(WEB) lint
	pnpm --dir $(WEB) typecheck

# ---- Test ----------------------------------------------------------------

test: test-go test-c test-web ## Run every test, including Docker-based integration tests

test-unit: test-go-unit test-c test-web ## Run the tests that don't need Docker (fast loop)

test-go:
	@docker info >/dev/null 2>&1 || { echo "Docker is not running: start OrbStack or Docker Desktop, or use 'make test-unit'." >&2; exit 1; }
	go test -race -tags $(INTEGRATION_TAG) ./...

test-go-unit:
	go test -race ./...

# The C tests arrive with the kernel code (E1.2, E0.8); until then there is nothing to run.
test-c:
	@if [ -f kernel/Makefile ]; then $(MAKE) -C kernel test; else echo "test-c: no kernel/ yet, skipping"; fi

test-web: web-deps
	pnpm --dir $(WEB) test

# Install web dependencies on first use or when the lockfile changes.
web-deps: $(WEB)/node_modules/.modules.yaml

$(WEB)/node_modules/.modules.yaml: $(WEB)/package.json $(WEB)/pnpm-lock.yaml
	pnpm --dir $(WEB) install --frozen-lockfile
	@touch $@

# ---- Stack ---------------------------------------------------------------

up: ## Build and start the stack in the background
	$(COMPOSE) up --build -d

down: ## Stop the stack, keeping its data
	$(COMPOSE) down

logs: ## Follow the stack's logs
	$(COMPOSE) logs --follow

reset: ## Stop the stack and delete its data volumes
	$(COMPOSE) down --volumes --remove-orphans

images: ## Build the stack's Docker images without starting them
	$(COMPOSE) build

# ---- Placeholders --------------------------------------------------------

coverage: ## Merged Go, C and web coverage report (E0.8)
	@echo "coverage: not set up yet; E0.8 adds the merged report." >&2; exit 1

e2e: ## End-to-end drills against the running stack
	@echo "e2e: no drills yet; [E2E] tasks add theirs here."

load: ## Load test with 1,000 drones (E13.4)
	@echo "load: no load test yet; E13.4 adds it."
