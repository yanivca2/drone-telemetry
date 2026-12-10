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
make check        # the gate before a commit: lint, and every test with coverage against the floor, side by side
make lint         # golangci-lint, go vet, ESLint and the TypeScript check
make test         # all tests: Go (race detector, integration), C (Linux container) and web, side by side; needs Docker running
make test-unit    # the fast loop without Docker: no integration tests, C built natively
make coverage     # all tests (as make test) with coverage; report in coverage/index.html, fails below coverage/floor.txt
make fuzz         # fuzz the kernel record decoder for 30 s (FUZZTIME=5m for longer)
make doctor       # check the toolchain
make images       # build the stack's Docker images
make load         # load test: the 1,000-drone stack, once up 35 min, for 10 min; writes tests/load/RESULTS.md
make -C kernel    # build the mock kernel generator into kernel/build/<OS>/mockgen
```

GitHub Actions runs `make lint`, `make coverage`, `make fuzz` and `make images` on every push (`.github/workflows/ci.yml`) and keeps the coverage report as a build artifact. On a push to `main` it also starts the stack (with `DRONE_COUNT=200`) and runs the browser smoke test, `web/e2e/smoke.spec.ts`: the fleet counts appear, an alert is acknowledged and Return to Base reaches Completed. Every night (`.github/workflows/nightly.yml`, or by hand from the Actions tab) CI runs the end-to-end drills at full length with a 300-drone fleet: `make e2e-nightly`, which is `make e2e`'s drills with a 10-minute flaky fleet and no browser tests.

[docs/TESTING.md](docs/TESTING.md) explains each kind of test, the test helpers and the coverage floor. In short: Go tests that need Docker start with `//go:build integration`; the C tests run in a Linux container under `make test` (with AddressSanitizer and UBSan) and natively under `make test-unit` (UBSan only on macOS, where Apple clang's AddressSanitizer hangs); browser tests need `pnpm --dir web exec playwright install chromium` once.

## Run the stack

Docker Compose runs four containers from `deploy/docker-compose.yml`: PostgreSQL 16, the central server, the drone simulator (with the C mock kernel) and the web dashboard. Health checks order the start-up.

```sh
make demo     # start afresh with the demo seed, wait until ready, and print the URLs and a guided tour
make up       # build and start everything; returns once every service is healthy
make e2e      # end-to-end drills: seed (from an empty database), smoke, ingest (1,000 drones, no duplicates), control (kill/revive), backpressure (storm + 60 s server outage), flaky fleet (2 minutes of the chaos layer), browser tests (with a 2-minute log storm in the dashboard); see tests/e2e/README.md
make e2e-quick # the same with a 20 s outage, a 1-minute flaky fleet and a 30 s browser log storm, for local iteration (DEBUG shedding reported, not required)
make e2e-only DRILLS="presence" SPECS="fleet"  # only the named drills and browser specs, against the stack already up (no make up)
make logs     # follow the logs
make down     # stop, keeping the data
make reset    # stop and delete the data volume
```

Then open the dashboard at http://localhost:3000: kernel log lines from the simulated drones `drn-0001` … `drn-1000` arrive live (`DRONE_COUNT` and `DRONE_ID_OFFSET` in `deploy/.env` set how many and from which number; set a smaller `DRONE_COUNT` in the untracked `deploy/.env.local` for a lighter run). The server listens on http://localhost:8080 (`/healthz`, `/v1/ingest`, `/ws`, the dashboard API under `/api/`, described by `/api/openapi.json`, and Prometheus metrics at `/metrics`: ingest, shards, database writer, presence, alerts, commands, WebSocket and the agents' reported drops, as listed in the central server design, plus the Go runtime's memory and goroutines). `/healthz` says the process is alive; `/readyz` says whether it is ready (`200`), still starting or stopping, or degraded (`503`, with the reasons: database unreachable, writes failing, backed up or lagging over `DB_WRITE_LAG_MAX`, a shard worker stalled), and drives the server's Compose health check, so `docker compose ps` shows a degraded server as unhealthy. Logs are JSON lines (`make logs`). The Go profiler listens on port 6060 inside the server's container only (`PPROF_ADDR`); for a heap profile, `docker compose -f deploy/docker-compose.yml exec server wget -qO- localhost:6060/debug/pprof/heap > heap.pb.gz`, then `go tool pprof heap.pb.gz`. On every start it first brings the database schema up to date: plain SQL migrations in `internal/store/migrations`, built into the server binary and applied with `golang-migrate` (an already up-to-date database is left as it is). When the database holds no drones, it then loads the demo seed (`SEED=true`): 24 h of per-minute history for every drone, made by fast-forwarding the same drone models the simulator runs (`SIM_SEED`, `DRONE_COUNT`, `DRONE_ID_OFFSET`), with about 200 resolved alerts that each match a breach in the history; the last 15 min of raw telemetry and logs; a dozen commands; the three Warning drones of `WARNING_AT_START`, whose history ends mid-breach with an Active `motor_overheat` and an Acknowledged `low_battery` alert; and ten Offline drones, `drn-9001` … `drn-9010`, silent for about 90 min. It writes everything in one transaction and logs how long it took (about 10 s for the full fleet); a database that already holds drones is not seeded again. The simulator asks the server where the seeded history starts (`GET /v1/seed`) and fast-forwards each drone model from there, so every drone's live data continues its history without a jump, and the Warning drones go on breaching (their seeded alerts keep updating) for about 15 minutes before they recover by themselves.

The simulator's control API listens on http://localhost:9090 (reachable from this machine only):

```sh
curl localhost:9090/control/drones                      # every drone's state, boot_id and counters
curl -X POST localhost:9090/control/drones/drn-0005/kill    # stop a drone: its traffic stops
curl -X POST localhost:9090/control/drones/drn-0005/revive  # restart it, with a new boot_id
curl -X POST localhost:9090/control/drones/drn-0005/burst   # a 10 s log storm: its kernel logs 250 times faster
curl -X POST localhost:9090/control/drones/drn-0005/scenario -d '{"scenario": "anomalous"}'  # breach episodes from about 10 s on
curl -X POST localhost:9090/control/fleet/mix -d '{"nominal": 70, "anomalous": 20, "flaky": 10}'  # reassign the whole fleet (as FLEET_MIX does)
```

Each drone runs a scenario: `nominal`, `anomalous` (a breach episode every 2–4 minutes: motor overheat, battery sag or weak signal, each with a burst of kernel ERROR logs) or `flaky` (a chaos layer around the drone's HTTP client drops 20% of sends, sends 10% of batches twice, holds 15% back until after the next batch, delays command collection by 0–40 s, and goes silent for 20–40 s every 3–6 minutes; the faults so far show under `counters.chaos` in `/control/drones`, and the same `SIM_SEED` replays the same faults). `FLEET_MIX` in `deploy/.env` shares them out (default 85/10/5 %); `go run ./cmd/simulator --scenario=anomalous` runs every drone in one.

Shared settings live in `deploy/.env`. To override one on your machine, put it in `deploy/.env.local`, which git ignores; `make up` reads it after `deploy/.env`. A setting reaches a container only once `deploy/docker-compose.yml` passes it to that service under `environment:`; each task wires in the settings its service starts reading. For example, `POSTGRES_PORT=55432` moves PostgreSQL off port 5432 if that port is taken. Connect with `psql postgres://fleet:fleet@localhost:5432/fleet`.

Alert rules live in `deploy/alerts.yaml`: each rule names a metric (`battery_pct`, `motor_temp_c` or `signal_dbm`), a `breach` and a safer `clear` threshold, an optional `for` and a severity (`WARN` or `CRITICAL`). Compose mounts the file into the server, so after an edit `docker compose -f deploy/docker-compose.yml restart server` is enough. An invalid file stops the server at start-up with a message naming the rule and the problem (`docker compose -f deploy/docker-compose.yml logs server`). `curl localhost:8080/api/alert-rules` shows the rules the server loaded.

## Work on the Go code

The Go code is one module, `drone-telemetry`, at the repository root. To work on it directly:

```sh
go build ./...            # build everything
go test -race ./...       # run the Go unit tests with the race detector
ALERT_RULES_FILE=deploy/alerts.yaml go run ./cmd/server   # start the central server (needs PostgreSQL, see below; stop with Ctrl-C)
go run ./cmd/simulator    # start the drone simulator
```

The server needs PostgreSQL. To run the server and one simulated drone locally, start only the database in Docker, build the mock kernel, and start each in its own terminal:

```sh
docker compose --file deploy/docker-compose.yml --env-file deploy/.env up --detach postgres
make -C kernel
DATABASE_URL="postgres://fleet:fleet@localhost:${POSTGRES_PORT:-5432}/fleet?sslmode=disable" \
  ALERT_RULES_FILE=deploy/alerts.yaml \
  LOG_LEVEL=debug go run ./cmd/server                    # debug logs each batch received
SERVER_URL=http://localhost:8080 \
  MOCKGEN_PATH=$PWD/kernel/build/$(uname -s)/mockgen \
  go run ./cmd/simulator
```

Every setting is an environment variable with a default; `deploy/.env` lists the shared ones with their defaults, and the Configuration tables of the edge and server design docs (`docs/design/02-edge-layer.md`, `docs/design/03-central-server.md`) describe the main ones.

## Work on the mock kernel

The C mock kernel in `kernel/` stands in for a drone's kernel: `kernel_log.h` defines the 128-byte record, and `mockgen` creates a Unix socket and writes records to the agent connected to it. If the socket closes, the agent logs a WARN line and reconnects with backoff (100 ms doubling to 5 s; `KERNEL_RECONNECT_MIN`, `KERNEL_RECONNECT_MAX`), and the simulator restarts a generator that exited.

```sh
make -C kernel                              # build kernel/build/<OS>/mockgen
make -C kernel test                         # its C tests
make -C kernel golden                       # regenerate the golden records in kernel/testdata
go generate ./agent/kernelabi               # regenerate the decoder's layout from kernel_log.h
kernel/build/$(uname -s)/mockgen [--rate <events/s>] [--seed <n>] <socket-path>
```

`--rate` is the average number of events per second (default 1) and `--seed` fixes the randomness, so a seed replays the same levels, messages and flows. `mockgen --golden <n> --seed <s> <file>` writes n records to a file without a socket and prints the JSON they must decode to; `kernel/testdata/records.bin` and `records.json` come from it. Single characters on stdin switch the mode: `n` normal, `e` a 5 s error episode (ERROR and CRITICAL only, in one flow), `s` a 10 s log storm (50 times the rate), `q` quit. Closing stdin leaves the mode as it is. To watch the messages, start the generator in one terminal and connect to its socket from another, then type `e` and Enter in the first for an error burst:

```sh
kernel/build/$(uname -s)/mockgen /tmp/k.sock                          # terminal 1
nc -U /tmp/k.sock | LC_ALL=C tr -c '[:print:]' '\n' | grep -E '.{6,}'  # terminal 2
```

After changing `kernel_log.h` (and the layout checks in it and in `kernel/tests`, which pin our own header's layout), run both regenerate commands above and commit the results. The agent's decoder reads the record layout only from the generated `agent/kernelabi/layout_gen.go`, so it needs no code change, and tests fail while either output is stale. Generating needs cgo (a C compiler); building the agent does not.

The simulator starts each drone's generator from `KERNEL_GEN_CMD`, a command template in which `{socket}` becomes the drone's socket path and `{rate}` the `KERNEL_LOG_RATE` in events per second (`deploy/.env` sets `mockgen --rate {rate} {socket}`). It runs without a shell, split on whitespace with no quoting, and must contain `{socket}`; without `{rate}` the generator keeps its own rate. `KERNEL_LOG_RATE` (default `1/s`) also sets the Go emitter's rate. If `KERNEL_GEN_CMD` is unset, the command is `$MOCKGEN_PATH --rate {rate} {socket}` (`MOCKGEN_PATH` defaults to `mockgen` and may contain spaces); when `KERNEL_GEN_CMD` is set, `MOCKGEN_PATH` is ignored. A different generator only needs this setting, as long as it serves the socket and writes `struct kernel_log` records; a different header also needs the regenerate commands above.

By default (`C_KERNEL_DRONES=all`) every drone runs the C generator. Set `C_KERNEL_DRONES` to a number, for example `5` in the untracked `deploy/.env.local`, for a lighter run: the first that many drones use C and the rest use the Go emitter in `simulator/kernelgen`, a port of `kernel/gen.c` that writes byte-identical records into an in-memory pipe the agent decodes the same way. At `0` no generator process runs. If you change the generator's templates, level mix or random number streams, change `simulator/kernelgen` to match: its test compares it with `kernel/testdata/records.bin`.

## Work on the web dashboard

The web dashboard is a Next.js app in `web/` and needs Node.js 26 or later:

```sh
pnpm --dir web install    # install dependencies
pnpm --dir web lint       # ESLint
pnpm --dir web gen:types  # lib/types.ts from the server's OpenAPI spec (typecheck and build run it)
pnpm --dir web typecheck  # TypeScript
pnpm --dir web test       # Vitest and Testing Library
pnpm --dir web build      # production build
pnpm --dir web dev        # development server on http://localhost:3000
```

**`NEXT_PUBLIC_*` settings are baked in at build time.** Next.js copies `NEXT_PUBLIC_API_URL`, `NEXT_PUBLIC_WS_BACKOFF_MIN_MS`, `NEXT_PUBLIC_WS_BACKOFF_MAX_MS`, `NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS`, `NEXT_PUBLIC_LOG_BUFFER_LINES`, `NEXT_PUBLIC_LOG_BACKFILL_LINES`, `NEXT_PUBLIC_FLEET_RECONCILE_MS`, `NEXT_PUBLIC_ALERT_FADE_MS`, `NEXT_PUBLIC_CHART_RELOAD_MS`, `NEXT_PUBLIC_CHART_GAP_MIN_MS`, `NEXT_PUBLIC_CHART_LIVE_FRAMES`, `NEXT_PUBLIC_LOG_RATE_WINDOW_S`, `NEXT_PUBLIC_LOG_RATE_SKIPPING_S` and `NEXT_PUBLIC_HEALTH_POLL_MS` into the browser bundle when the web image is built, so changing one in `deploy/.env` (or `.env.local`) takes effect only after a rebuild of the web image: `make up` rebuilds it, or run `make images`. Restarting the container is not enough.

The UI is built from shadcn/ui components (Tailwind CSS with Radix), lucide icons and the Geist font. Add a kit component with `pnpm --dir web dlx shadcn@latest add <name>`: its source lands in `web/components/ui/`, which is left out of the coverage goal. Design tokens, including the four status colours (Nominal, Warning, Critical, Offline), are CSS variables in `web/app/globals.css`, for the dark theme (the default) and the light one.

## Repository layout

```text
cmd/         entry points: server, simulator
agent/       edge agent: decoder, rings, shipper, command poller
simulator/   drone model, fleet, scenarios, chaos layer, control API
internal/    shared and server packages: contract (agent-server JSON types), ingest, shard, store, ..., testutil
web/         Next.js dashboard
deploy/      Docker Compose file, shared settings (.env) and alert rules (alerts.yaml)
docs/        implementation plan and design docs
scripts/     developer scripts (doctor, coverage)
kernel/      C kernel header, mock log generator and their tests
coverage/    coverage floor (floor.txt); make coverage writes the report here
```
