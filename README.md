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
