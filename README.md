# Drone Telemetry System

Collects kernel logs and telemetry from a fleet of drones, ships them to a central server and shows them live in a web dashboard.

## Setup

Install the toolchain (macOS with Homebrew):

```sh
xcode-select --install            # clang and make
brew install git go node pnpm golangci-lint jq
brew install --cask orbstack      # or Docker Desktop
brew install libpq websocat       # optional: psql and WebSocket debugging
```

On Linux, install `build-essential`, Docker Engine with the Compose plugin, Go from go.dev and Node via `nvm`. On Windows, do everything inside WSL2 (Ubuntu) with Docker Desktop's WSL integration on.

Then check that everything is in place:

```sh
./scripts/doctor.sh
```

## Build and test

The Makefile runs everything; `make help` lists the targets.

```sh
make lint         # golangci-lint, go vet, ESLint and the TypeScript check
make test         # all tests: Go (with the race detector), C and web; needs Docker running
make test-unit    # the same without the Docker-based integration tests, for a fast loop
make doctor       # check the toolchain
```

Go tests that need Docker (Testcontainers) start with the build constraint `//go:build integration`, so `make test` runs them and `make test-unit` skips them. The first web target installs the web dependencies with pnpm.

The Go code is one module, `drone-telemetry`, at the repository root. To work on it directly:

```sh
go build ./...            # build everything
go test -race ./...       # run the Go unit tests with the race detector
go run ./cmd/server       # start the central server (stop with Ctrl-C)
go run ./cmd/simulator    # start the drone simulator
```

The web dashboard is a Next.js app in `web/` and needs Node.js 26 or later:

```sh
pnpm --dir web install    # install dependencies
pnpm --dir web lint       # ESLint
pnpm --dir web typecheck  # TypeScript
pnpm --dir web test       # Vitest and Testing Library
pnpm --dir web build      # production build
pnpm --dir web dev        # development server on http://localhost:3000
```

## Repository layout

```text
cmd/         entry points: server, simulator
agent/       edge agent: decoder, rings, shipper, command poller
simulator/   drone model, fleet, scenarios, chaos layer, control API
internal/    shared and server packages: contract (agent-server JSON types), ingest, shard, store, ..., testutil
web/         Next.js dashboard
docs/        implementation plan and design docs
scripts/     developer scripts (doctor.sh)
```
