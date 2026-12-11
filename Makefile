# Developer commands for the drone telemetry system. Run `make help` for the list.

SHELL := /bin/bash
.DEFAULT_GOAL := help

# Testcontainers ignores Docker contexts (OrbStack, Colima), so point it at the
# active context's socket unless DOCKER_HOST is already set.
ifeq ($(origin DOCKER_HOST),undefined)
  DOCKER_CONTEXT_HOST := $(shell docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null)
  ifneq ($(DOCKER_CONTEXT_HOST),)
    export DOCKER_HOST := $(DOCKER_CONTEXT_HOST)
  endif
endif

# Go tests that need Docker (Testcontainers) carry this build tag;
# `make test` runs them and `make test-unit` leaves them out.
INTEGRATION_TAG := integration

WEB         := web
CTEST_IMAGE := drone-telemetry-ctest
# Runs a command in the C test image with the repository at /src, as the current user.
CTEST_RUN   := docker run --rm --volume $(CURDIR):/src --workdir /src --user $(shell id -u):$(shell id -g) $(CTEST_IMAGE)
COMPOSE_DIR := deploy
# deploy/.env holds the shared defaults; an untracked deploy/.env.local overrides them per machine.
ENV_FILES   := --env-file $(COMPOSE_DIR)/.env $(if $(wildcard $(COMPOSE_DIR)/.env.local),--env-file $(COMPOSE_DIR)/.env.local)
COMPOSE     := docker compose --file $(COMPOSE_DIR)/docker-compose.yml $(ENV_FILES)

.PHONY: help doctor check lint lint-go lint-web test test-unit test-go test-go-unit test-go-alloc fuzz test-c test-c-unit test-web \
        docker-check ctest-image web-deps up down logs reset demo light-demo images coverage e2e e2e-quick e2e-only e2e-nightly load

help: ## Show this list
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9][a-z0-9-]*:.*## / {printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

doctor: ## Check that the toolchain is installed
	@./scripts/doctor.sh

# ---- Lint ----------------------------------------------------------------

# Runs independent steps side by side; scripts/parallel.sh prints each step's
# output as one block once it ends.
PARALLEL := scripts/parallel.sh
SUBMAKE  := $(MAKE) --no-print-directory

# The gate before every commit: lint, and every test with coverage against
# the floor (make coverage runs everything make test does), side by side.
check: docker-check ctest-image web-deps ## Lint and run every test with coverage, in parallel: the pre-commit gate
	@$(PARALLEL) "lint-go::$(SUBMAKE) lint-go" "lint-web::$(SUBMAKE) lint-web" "coverage::$(SUBMAKE) coverage"

lint: lint-go lint-web ## Run all linters (golangci-lint, go vet, ESLint, TypeScript)

lint-go:
	golangci-lint run --build-tags $(INTEGRATION_TAG) ./...
	go vet -tags $(INTEGRATION_TAG) ./...

lint-web: web-deps
	pnpm --dir $(WEB) lint
	pnpm --dir $(WEB) typecheck

# ---- Test ----------------------------------------------------------------

test: docker-check ctest-image web-deps ## Run every test, including Docker-based integration tests (Go, C and web side by side)
	@$(PARALLEL) "go::$(SUBMAKE) test-go" "c::$(SUBMAKE) test-c" "web::$(SUBMAKE) test-web"

test-unit: test-go-unit test-c-unit test-web ## Run the tests that don't need Docker (fast loop)

docker-check:
	@docker info >/dev/null 2>&1 || { echo "Docker is not running: start OrbStack or Docker Desktop, or use 'make test-unit'." >&2; exit 1; }

test-go: docker-check test-go-alloc
	go test -race -tags $(INTEGRATION_TAG) ./...

test-go-unit: test-go-alloc
	go test -race ./...

# Zero-allocation tests (named *DoesNotAllocate) need a run without the race
# detector, which makes sync.Pool drop items on purpose.
test-go-alloc:
	go test -count=1 -run 'DoesNotAllocate' ./...

# C tests in a Linux container with gcc, AddressSanitizer and UBSan, as in CI.
test-c: ctest-image
	$(CTEST_RUN) make -C kernel test

# C tests built natively; on macOS with UBSan only (see kernel/Makefile).
test-c-unit:
	$(MAKE) -C kernel test

# The C test image (kernel/tests/Dockerfile) also runs the coverage merge.
ctest-image: docker-check
	@docker build --quiet --tag $(CTEST_IMAGE) kernel/tests >/dev/null

test-web: web-deps
	pnpm --dir $(WEB) test

# Install web dependencies on first use or when the lockfile changes.
web-deps: $(WEB)/node_modules/.modules.yaml

$(WEB)/node_modules/.modules.yaml: $(WEB)/package.json $(WEB)/pnpm-lock.yaml
	pnpm --dir $(WEB) install --frozen-lockfile
	@touch $@

# Fuzz targets, each for FUZZTIME (CI uses the default). A failing input is
# saved under the package's testdata/fuzz/; commit it so plain `go test`
# replays it from then on.
FUZZTIME ?= 30s
fuzz: ## Fuzz the kernel record decoder for FUZZTIME (default 30s)
	go test -run '^$$' -fuzz '^FuzzDecoder$$' -fuzztime $(FUZZTIME) ./agent

# ---- Coverage ------------------------------------------------------------

# Runs every test (as `make test` does) with coverage, merges the Go, C and web
# reports into coverage/index.html and fails if the total is below coverage/floor.txt.
coverage: docker-check ctest-image web-deps ## Run all tests with coverage; report in coverage/index.html
	@mkdir -p coverage
	@$(PARALLEL) \
		"go::$(SUBMAKE) test-go-alloc && go test -race -covermode=atomic -tags $(INTEGRATION_TAG) -coverpkg=./... -coverprofile=coverage/go.out ./... && go tool gcov2lcov -infile coverage/go.out -outfile coverage/go.lcov" \
		"web::pnpm --dir $(WEB) coverage" \
		"c::$(CTEST_RUN) make -C kernel coverage"
	$(CTEST_RUN) scripts/coverage-merge.sh
	@scripts/coverage-floor.sh

# ---- Stack ---------------------------------------------------------------

up: ## Build and start the stack; returns once every service is healthy
	$(COMPOSE) up --build --detach --wait

down: ## Stop the stack, keeping its data
	$(COMPOSE) down

logs: ## Follow the stack's logs
	$(COMPOSE) logs --follow

reset: ## Stop the stack and delete its data volumes
	$(COMPOSE) down --volumes --remove-orphans

demo: ## Start afresh with the demo seed, wait until ready, and print the URLs and a guided tour
	@scripts/demo.sh

# The demo for a smaller machine: fewer drones, and only the first few run a C
# generator process (the rest use the Go emitter). The two values go in the
# environment, which Compose reads before the env files, so deploy/.env.local
# is left alone; that file is still the way to override anything else, or to
# make these settings stick for make up and make demo.
LIGHT_DRONE_COUNT     ?= 200
LIGHT_C_KERNEL_DRONES ?= 5
light-demo: ## The demo with LIGHT_DRONE_COUNT (200) drones, LIGHT_C_KERNEL_DRONES (5) of them on the C generator, for a smaller machine
	@DRONE_COUNT=$(LIGHT_DRONE_COUNT) C_KERNEL_DRONES=$(LIGHT_C_KERNEL_DRONES) scripts/demo.sh

images: ## Build the stack's Docker images without starting them
	$(COMPOSE) build

# ---- End-to-end ----------------------------------------------------------

# The end-to-end drills, in order: every [E2E] task adds its drill here, so one
# command runs them all. seed.sh starts the stack afresh (make reset up) and
# smoke.sh checks it; the rest run against it. $(1) is QUICK (1 shortens the
# backpressure outage to 20 s and the flaky fleet to 1 minute) and $(2) the
# flaky drill's own settings, such as FLAKY_MINUTES.
define RUN_DRILLS
	tests/e2e/seed.sh
	tests/e2e/smoke.sh
	COMPOSE="$(COMPOSE)" tests/e2e/ingest.sh
	tests/e2e/control.sh
	tests/e2e/presence.sh
	COMPOSE="$(COMPOSE)" tests/e2e/alerts.sh
	tests/e2e/commands.sh
	tests/e2e/metrics.sh
	COMPOSE="$(COMPOSE)" QUICK="$(1)" tests/e2e/backpressure.sh
	COMPOSE="$(COMPOSE)" QUICK="$(1)" $(2) tests/e2e/flaky.sh
endef

# The browser tests, after the drills: STORM_SECONDS is the log storm's length.
define RUN_BROWSER
	pnpm --dir $(WEB) exec playwright install chromium
	STORM_SECONDS=$(1) QUIET_SAMPLES=3 pnpm --dir $(WEB) e2e
endef

e2e: web-deps ## End-to-end drills: start the stack afresh and check the seed, then the smoke, ingest, control, presence, alerts, commands, metrics, backpressure and flaky-fleet (2 min) drills and browser tests (a 2-minute log storm)
	$(call RUN_DRILLS,,FLAKY_MINUTES=2)
	$(call RUN_BROWSER,120)

# The drills alone, at full length (the flaky fleet runs 10 minutes), for the
# nightly CI run (.github/workflows/nightly.yml). No browser tests.
e2e-nightly: ## The end-to-end drills at full length (a 10-minute flaky fleet), without the browser tests, as the nightly CI runs them
	$(call RUN_DRILLS,,FLAKY_MINUTES=10)

# The same drills, with a 20 s outage in the backpressure drill: quicker, but
# too short to fill the low ring at its default size, so DEBUG shedding is
# reported, not required. The browser's log storm runs 30 s. Use it while
# iterating; make e2e is the real check.
e2e-quick: web-deps ## The e2e drills with a short (20 s) server outage, a 1-minute flaky fleet and a 30 s log storm, for local iteration
	$(call RUN_DRILLS,1)
	$(call RUN_BROWSER,30)

# Only the named drills and browser specs, against the stack that is already
# up (it does not run make up): for changes that touch part of the running
# stack. See tests/e2e/README.md for which to pick. Names are tests/e2e/<name>.sh
# and web/e2e/<name>[.drill].spec.ts; QUICK=1 shortens the backpressure outage
# and the browser log storm as in e2e-quick.
DRILLS ?=
SPECS  ?=
QUICK  ?=
e2e-only: web-deps ## Run named drills and browser specs on the running stack: DRILLS="presence control" SPECS="fleet home" [QUICK=1]
	@COMPOSE="$(COMPOSE)" QUICK="$(QUICK)" DRILLS="$(DRILLS)" SPECS="$(SPECS)" WEB="$(WEB)" scripts/e2e-only.sh

# Starts (or rebuilds) the stack and waits until the server has been up 35
# minutes (its per-drone dedup memory fills for about 34, then holds), so a
# fresh stack takes about 45 minutes in all; then for LOAD_DURATION it times
# live frames from the telemetry of 60 drones to a
# WebSocket client and samples the server's memory and goroutines. Writes
# tests/load/RESULTS.md; fails if the p95 latency is 2 s or more, or memory
# or goroutines grew. Run it on the default 1,000-drone fleet (no smaller
# DRONE_COUNT in deploy/.env.local).
LOAD_DURATION ?= 10m
load: docker-check ## Load test: the 1,000-drone stack, once settled (35 min of uptime), for LOAD_DURATION (10m); latency, memory and goroutines into tests/load/RESULTS.md
	$(COMPOSE) up --build --detach --wait
	go run ./tests/load -duration $(LOAD_DURATION) -out tests/load/RESULTS.md
