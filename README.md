# Drone Telemetry System

## TL;DR

After installing the [prerequisites](#1-install-the-prerequisites) (Docker, make, curl and bash are enough for the demo), start the demo and open [http://localhost:3000](#3-open-it):

```sh
make demo
```

For a lighter run on a smaller machine, [200 drones rather than 1,000](#a-lighter-run):

```sh
make light-demo
```

To run the tests: lint and [every kind of test](#tests) with coverage. The end-to-end drills have their own guide in [tests/e2e/README.md](tests/e2e/README.md).

```sh
make check
```

To [stop the stack](#4-stop-it), and to list [every target](#make-targets):

```sh
make down
make help
```

## What it is

Collects kernel logs, agent logs and telemetry from a fleet of 1,000 simulated drones, ships them to a central Go server, and shows them live in a Next.js dashboard, where operators handle alerts and send commands.

Each drone runs a C mock kernel that writes fixed-size log records to a Unix socket. A Go agent on the drone reads them, buffers them with priorities, and ships them in gzip JSON batches. The server checks, deduplicates and orders what arrives, keeps each drone's state, raises alerts and routes commands. It stores everything in PostgreSQL and pushes live updates to the dashboard over WebSockets. Docker Compose runs the whole stack with one command.

**Contents:** [TL;DR](#tldr) · [What it is](#what-it-is) · [Quick start](#quick-start) · [Make targets](#make-targets) · [Tests](#tests) · [Configuration](#configuration) · [Using the stack](#using-the-stack) · [Architecture decisions](#architecture-decisions) · [Resilience strategy](#resilience-strategy) · [Containers](#containers) · [Trade-offs](#trade-offs) · [Load test results](#load-test-results) · [Scaling past 10,000 drones](#scaling-past-10000-drones) · [Components](#components) · [Work on the code](#work-on-the-go-code) · [Repository layout](#repository-layout)

The design docs in [docs/design/](docs/design/) describe the design and the reasons for it, starting with [the high-level design](docs/design/01-high-level-design.md). [docs/IMPLEMENTATION_PLAN.md](docs/IMPLEMENTATION_PLAN.md) gives the order it was built in.

## Quick start

### 1. Install the prerequisites

| Tool | Minimum | macOS (Homebrew) |
| --- | --- | --- |
| Docker with Compose v2 | Compose 2.0 | `brew install --cask orbstack` (or Docker Desktop) |
| Go | 1.24 | `brew install go` |
| Node.js | 26 | `brew install node` |
| pnpm | 9 | `brew install pnpm` |
| C compiler and make | any | `xcode-select --install` |
| git, jq | 2.30, 1.6 | `brew install git jq` |
| golangci-lint | 2.0 | `brew install golangci-lint` |
| psql, websocat | optional | `brew install libpq websocat` (database and WebSocket debugging; libpq's `psql` is not linked, so add `$(brew --prefix libpq)/bin` to `PATH`) |

Only Docker, make, curl and bash are needed to run the demo; the others are for building and testing. On Linux, install `build-essential`, Docker Engine with the Compose plugin, Go from go.dev and Node via `nvm`. On Windows, do everything inside WSL2 (Ubuntu) with Docker Desktop's WSL integration on.

Check that everything is in place:

```sh
./scripts/doctor.sh       # or: make doctor
```

**Resources.** The default fleet is 1,000 drones, each with its own C generator process. It was built and measured on a Docker VM with 10 CPUs and 7.8 GiB of memory. Once settled, the server takes about 770 MB (most of it per-drone duplicate-detection memory, which fills over the first 35 minutes), the simulator about 300 MB and PostgreSQL about 160 MB. For a lighter run on a smaller machine, see [A lighter run](#a-lighter-run).

### 2. Start the demo

```sh
make demo
```

This deletes any old data, builds the four images, starts PostgreSQL, the server, the simulator and the dashboard, and waits until the server is ready. The first build takes a few minutes. When it finishes it prints the URLs and a guided tour: five `curl` commands that cause a log storm, a flaky network, a drone crash, a command and an anomaly, each to watch in the dashboard.

Without `make`, Docker Compose alone starts the same stack; every setting has its default in the Compose file, so no env file is needed (this keeps any data from an earlier run, and prints no tour):

```sh
docker compose -f deploy/docker-compose.yml up --build --detach --wait
```

On an empty database the server first loads the demo seed: 24 hours of history for every drone, about 200 resolved alerts, three Warning drones with open alerts, and ten Offline drones. The live drones then carry on from that history. See [The demo seed](#the-demo-seed).

### 3. Open it

| What | Where |
| --- | --- |
| Fleet Dashboard | http://localhost:3000 |
| Drone Inspector, a Warning drone mid-breach | http://localhost:3000/drones/drn-0007 |
| Drone Inspector, an Offline drone | http://localhost:3000/drones/drn-9001 |
| Server REST API (OpenAPI spec) | http://localhost:8080/api/openapi.json |
| Server health: alive / ready | http://localhost:8080/healthz, http://localhost:8080/readyz |
| Prometheus metrics | http://localhost:8080/metrics |
| Simulator control API (this machine only) | http://localhost:9090/control/drones |
| PostgreSQL | `docker compose -f deploy/docker-compose.yml exec postgres psql -U fleet fleet`, or `psql postgres://fleet:fleet@localhost:5432/fleet` |

### 4. Stop it

```sh
make down     # stop, keeping the data; make up starts it again
make reset    # stop and delete the data; the next start seeds again
```

### A lighter run

`make light-demo` is `make demo` with 200 drones, of which only the first 5 run a C generator process; the rest use the in-process Go emitter. The two values can be changed on the command line:

```sh
make light-demo                                              # 200 drones, 5 C generators
make light-demo LIGHT_DRONE_COUNT=100 LIGHT_C_KERNEL_DRONES=0   # smaller still; keep at least 42 drones for the guided tour
```

It passes `DRONE_COUNT` and `C_KERNEL_DRONES` in the environment, which Compose reads before the env files, so nothing is edited and those two settings win over `deploy/.env.local` for that run. They last for that run only: a plain `make up` or `make demo` goes back to the defaults.

To make a lighter fleet stick, or to change any other setting, put overrides in `deploy/.env.local`, which git ignores and `make` reads after `deploy/.env`:

```sh
DRONE_COUNT=200        # fewer drones
C_KERNEL_DRONES=5      # only the first 5 drones run a C generator process; the rest use the in-process Go emitter
```

Then `make demo` again. Settings that start with `NEXT_PUBLIC_` are built into the dashboard, so they need a rebuild, which `make up` and `make demo` do.

## Make targets

`make help` lists them all.

**The stack**

| Target | What it does |
| --- | --- |
| `make demo` | Start afresh with the demo seed, wait until ready, print the URLs and a guided tour |
| `make light-demo` | The same with `LIGHT_DRONE_COUNT` (200) drones, `LIGHT_C_KERNEL_DRONES` (5) of them on the C generator, without editing `deploy/.env.local` |
| `make up` | Build and start everything; returns once every service is healthy |
| `make down` | Stop, keeping the data |
| `make reset` | Stop and delete the data volume |
| `make logs` | Follow the logs (JSON lines) |
| `make images` | Build the Docker images without starting them |
| `make doctor` | Check the toolchain |

**Tests**

| Target | What it runs | Needs |
| --- | --- | --- |
| `make check` | `make lint` and `make coverage` side by side: the gate before every commit | Docker |
| `make lint` | golangci-lint, `go vet`, ESLint and the TypeScript check | |
| `make test` | Every test: Go (race detector, integration tests on PostgreSQL in Testcontainers), C (in a Linux container with AddressSanitizer and UBSan) and web | Docker |
| `make test-unit` | The fast loop: Go without integration tests, C built natively, web | |
| `make coverage` | Everything `make test` runs, with coverage; report in `coverage/index.html`; fails below `coverage/floor.txt` | Docker |
| `make fuzz` | Fuzz the kernel record decoder for `FUZZTIME` (default `30s`) | |
| `make -C kernel test` | Only the C tests, built natively | |

**End-to-end drills and load test** (each starts or needs the stack)

| Target | What it runs | Time |
| --- | --- | --- |
| `make e2e` | Start afresh, then every drill (seed, smoke, ingest, control, presence, alerts, commands, metrics, backpressure with a 60 s server outage, a 2-minute flaky fleet) and every browser test (with a 2-minute log storm) | about 14 min |
| `make e2e-quick` | The same with a 20 s outage, a 1-minute flaky fleet and a 30 s log storm, for iteration | |
| `make e2e-only DRILLS="presence" SPECS="fleet"` | Only the named drills and browser specs, on the stack already up (`QUICK=1` for the short versions) | |
| `make e2e-nightly` | Every drill at full length (a 10-minute flaky fleet), no browser tests, as the nightly CI runs it | |
| `make load` | 1,000 drones for `LOAD_DURATION` (default `10m`) once the server has been up 35 minutes; writes [tests/load/RESULTS.md](tests/load/RESULTS.md) | 10 min on a warm stack, else about 45 |

## Tests

Every kind of test runs with one command. [docs/TESTING.md](docs/TESTING.md) explains each kind, the test helpers and the coverage floor; [tests/e2e/README.md](tests/e2e/README.md) gives each drill's exact checks and which ones to run for a given change.

| Kind | What it checks | Where | Run with |
| --- | --- | --- | --- |
| Unit (Go) | Decoder, rings, batcher, backoff, frame classification, alert and command state machines, configuration | `*_test.go` next to the code | `make test-unit`, or `go test -race ./...` |
| Unit (C) | `mockgen`'s record layout, message templates and control channel | `kernel/tests/` | `make -C kernel test` (in a Linux container with ASan and UBSan under `make test`) |
| Property and fuzz | Ring drop accounting, shuffled and duplicated frames, decoder robustness | `*_test.go` using `rapid`, `agent/record_fuzz_test.go` | `make test`; `make fuzz` for the fuzzer |
| Component (web) | Hooks, `logBuffer`, `LiveSocket`, views and controls | `web/**/*.test.ts(x)` | `pnpm --dir web test` |
| Integration | Batch writer, partitions, rollup, seed, alert and command persistence, crash recovery, the server and simulator as real processes | `*_integration_test.go` (`//go:build integration`) | `make test` (needs Docker) |
| Contract | Agent–server JSON (golden files), REST responses against the OpenAPI spec, the generated kernel layout matching `kernel_log.h` | `internal/contract`, `internal/api`, `agent/kernelabi`, `tests/kernel` | `make test`; the web's types are regenerated from the spec by `pnpm --dir web typecheck` |
| End-to-end drills | The whole stack: backpressure, presence, alerts, commands, flaky network, seed, metrics | `tests/e2e/*.sh` | `make e2e` |
| Browser | User journeys, memory during a log storm, accessibility, layout at three widths | `web/e2e/*.spec.ts` | `make e2e` (once: `pnpm --dir web exec playwright install chromium`) |
| Load | 1,000 drones for 10 minutes: latency, memory, goroutines | `tests/load/` | `make load` |

**Coverage.** `make coverage` merges Go, C and web coverage into one report, **`coverage/index.html`**, and prints the total. It fails if the total is below `coverage/floor.txt`, which is 100.0. `cmd/` wiring, test helpers and generated code are left out of the count; [docs/TESTING.md](docs/TESTING.md#coverage) lists every exclusion and why.

**CI.** GitHub Actions (`.github/workflows/ci.yml`) runs `make lint`, `make coverage`, `make fuzz` and `make images` on every push and keeps the coverage report as a build artifact. On a push to `main` it also starts the stack with 200 drones and runs the browser smoke test (`web/e2e/smoke.spec.ts`). Every night `.github/workflows/nightly.yml` runs `make e2e-nightly` with 300 drones; it can also be started by hand from the Actions tab.

## Configuration

Every limit, interval and timeout is an environment variable with a default. The shared values live in [deploy/.env](deploy/.env), with a comment on each. To change one on your machine, put it in `deploy/.env.local` (git ignores it), then `make up`.

A setting reaches a container only if [deploy/docker-compose.yml](deploy/docker-compose.yml) passes it to that service under `environment:`. The settings marked "not in Compose" below are read by the program, but Compose leaves them at their defaults. `NEXT_PUBLIC_*` settings are built into the dashboard's JavaScript when the web image is built, so changing one needs a rebuild (`make up` rebuilds), not just a restart.

Durations use Go syntax (`250ms`, `5s`, `1h`), sizes accept `KB` and `MB`, and rates are written `N/s`.

<details>
<summary><b>Simulator and drone agent</b> (simulator container)</summary>

| Variable | Default | What it sets |
| --- | --- | --- |
| `DRONE_COUNT` | `1000` | Drones simulated (the server's seed uses it too) |
| `DRONE_ID_OFFSET` | `0` | Drone IDs start at `drn-<offset+1>` |
| `SIM_SEED` | `42` | Seed for all the simulator's randomness; the same seed replays the same fleet, faults and seed data |
| `FLEET_MIX` | `nominal=85,anomalous=10,flaky=5` | Scenario shares in percent |
| `WARNING_AT_START` | `drn-0007,drn-0013,drn-0021` | Drones that start in the middle of a breach episode, matching their seeded open alerts |
| `TELEMETRY_INTERVAL` | `1s` | One telemetry frame per drone this often |
| `C_KERNEL_DRONES` | `all` | `all`, or how many drones (the first ones) run the C generator; the rest use the Go emitter |
| `KERNEL_GEN_CMD` | `mockgen --rate {rate} {socket}` in Compose; unset in code | Command that starts a drone's kernel generator; `{socket}` and `{rate}` are filled in |
| `MOCKGEN_PATH` | `mockgen` | The generator binary, used only when `KERNEL_GEN_CMD` is unset (running without Docker); not in Compose |
| `KERNEL_LOG_RATE` | `1/s` | Average kernel log events per drone |
| `KERNEL_SOCKET_DIR` | `/tmp/kernel` | Where the drones' Unix sockets are made; not in Compose |
| `KERNEL_RECONNECT_MIN` / `_MAX` | `100ms` / `5s` | The agent's reconnect backoff to a closed kernel socket |
| `GENERATOR_RESTART_DELAY` | `1s` | Wait before restarting a generator that exited; not in Compose |
| `GENERATOR_STOP_TIMEOUT` | `5s` | Time a generator gets to exit at shutdown before it is killed; not in Compose |
| `RING_HIGH` | `50000` | Ring for ERROR, CRITICAL and UNKNOWN logs |
| `RING_LOW` | `10000` | Ring for DEBUG, INFO and WARN logs |
| `RING_TELEMETRY` | `600` | Ring for telemetry frames (10 minutes at 1 Hz) |
| `RING_LOW_DEBUG_PCT` | `80` | The low ring refuses DEBUG above this percentage full |
| `BATCH_MAX_ITEMS` / `BATCH_MAX_BYTES` / `BATCH_MAX_WAIT` | `500` / `256KB` / `1s` | A batch goes out at whichever comes first |
| `RETRY_BACKOFF_BASE` / `_MAX` | `250ms` / `30s` | Resend backoff for a batch the server did not take (jittered, doubling) |
| `INGEST_TIMEOUT` | `10s` | Timeout of one ingest request; not in Compose |
| `COMMAND_POLL_WAIT` | `25s` | How long the agent's command long-poll asks the server to wait |
| `COMMAND_DEDUP_IDS` / `COMMAND_DEDUP_TTL` | `1000` / `10m` | Commands remembered, so one delivered twice runs once |
| `COMMAND_OUTBOX_SIZE` | `1000` | Command reports kept until the server confirms them |
| `SERVER_URL` | `http://server:8080` | The server's address |
| `CONTROL_ADDR` | `:9090` | Control API listen address (published on 127.0.0.1 only) |
| `READY_FILE` | empty (Compose: `/tmp/simulator.ready`) | File created once every agent reached its generator, for the health check |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

</details>

<details>
<summary><b>Central server</b> (server container)</summary>

| Variable | Default | What it sets |
| --- | --- | --- |
| `DATABASE_URL` | built from `POSTGRES_*` in Compose | PostgreSQL connection string |
| `DB_MAX_CONNS` | `20` | Connections in the pool |
| `DB_FLUSH_INTERVAL` / `DB_FLUSH_ROWS` | `200ms` / `5000` | Telemetry and log rows are written every interval, or sooner at this many rows |
| `DB_QUEUE_ROWS` | `50000` | Rows queued per table; past it INFO rows are shed, then ingest answers 503 |
| `DB_WRITE_LAG_MAX` | `10s` | `/readyz` is degraded when the oldest queued row has waited longer |
| `TELEMETRY_RETENTION` / `LOG_RETENTION` | `6h` / `2h` | Raw rows kept (hourly partitions); older data arriving is dropped and counted |
| `PARTITIONS_AHEAD` | `3` | Hourly partitions made ahead of now |
| `PARTITION_UPKEEP_INTERVAL` | `5m` | How often partitions are made and dropped (under `1h`) |
| `PARTITION_LOCK_TIMEOUT` | `2s` | Upkeep gives up on a table lock after this long |
| `ROLLUP_INTERVAL` / `ROLLUP_WINDOW` | `60s` / `3m` | The per-minute rollup recomputes the last window every interval (window ≥ interval + 1m) |
| `ROLLUP_RETENTION` | `168h` | Per-minute rollups kept (7 days) |
| `EVENT_RETENTION` / `EVENT_RETENTION_INTERVAL` | `720h` / `24h` | Resolved alerts and finished commands kept 30 days; checked daily |
| `SHARD_COUNT` / `SHARD_INBOX` | `32` / `256` | Shard workers holding drone state, and batches each queues; a full inbox answers 429 |
| `STALE_AFTER` | `30s` | Older frames update state but skip alerts; such logs are marked late |
| `DEDUP_KEYS` | `2048` | `(boot_id, seq)` keys remembered per stream per drone |
| `DRONE_ROW_INTERVAL` | `5s` | A drone's latest state is written to its row at most this often |
| `OFFLINE_AFTER` / `PRESENCE_SWEEP_INTERVAL` | `10s` / `1s` | Silence before a drone is Offline, and how often shards check |
| `CLOCK_SKEW_MAX` | `5m` | Items further ahead of the server's clock are dropped (at most `PARTITIONS_AHEAD`−1 hours) |
| `CLOCK_SKEW_LOG_INTERVAL` | `1h` | At most one CRITICAL clock-skew log per drone per interval |
| `INGEST_MAX_BODY_BYTES` / `INGEST_MAX_DECOMPRESSED_BYTES` | `1MB` / `16MB` | Ingest body limits, gzipped and unpacked |
| `INGEST_READ_TIMEOUT` | `10s` | Time to read an ingest body; not in Compose |
| `HTTP_ADDR` | `:8080` | Listen address; not in Compose |
| `HTTP_IDLE_TIMEOUT` | `60s` | Keep-alive idle timeout; not in Compose |
| `SHUTDOWN_TIMEOUT` | `10s` | Graceful-stop budget: stop ingest, drain shards, flush the writer |
| `STARTUP_TIMEOUT` | `2m` | Time allowed for start-up (schema, partitions, seed, loading the stored drones); a database that never answers makes the server exit instead of hanging |
| `ALERT_RULES_FILE` | `/config/alerts.yaml` | Alert rules ([deploy/alerts.yaml](deploy/alerts.yaml), mounted by Compose) |
| `ALERT_PUBLISH_INTERVAL` | `5s` | An open alert's updates reach the dashboard at most this often |
| `COMMAND_TIMEOUT` | `30s` | A command not finished by then is Timed Out |
| `COMMAND_POLL_WAIT` / `COMMAND_POLL_MAX_WAIT` | `25s` / `60s` | Default and longest command long-poll |
| `COMMAND_SWEEP_INTERVAL` | `1s` | How often overdue commands are timed out |
| `WS_CLIENT_BUFFER` | `1024` | Messages queued per dashboard socket before drops are reported to it |
| `WS_PING_INTERVAL` / `WS_WRITE_TIMEOUT` | `15s` / `10s` | Socket heartbeat (two missed pongs close it) and write timeout |
| `WS_MAX_SUBSCRIPTIONS` | `64` | Subscriptions per socket |
| `WS_LOG_RATE` | `200/s` | Log lines per second per log subscription; the rest are reported as skipped |
| `WS_ALLOWED_ORIGINS` | `localhost:3000,127.0.0.1:3000` | Browser origins allowed to open a WebSocket |
| `FLEET_DELTA_INTERVAL` / `FLEET_SUMMARY_INTERVAL` | `250ms` / `1s` | Fleet stream: changed drones, and the fleet's counts |
| `API_PAGE_SIZE` | `100` | Drones per page of `GET /api/drones` |
| `API_DB_TIMEOUT` | `5s` | A dashboard request's query time before 503 |
| `API_LOG_LIMIT_MAX` | `1000` | Most lines one page of `GET /api/logs` returns |
| `HEALTH_CHECK_INTERVAL` | `2s` | `/readyz` database ping interval, and the stall limit for a shard worker |
| `PPROF_ADDR` | `:6060` | Go profiler address inside the container (not published); empty turns it off |
| `SEED` | `true` | Load the demo seed into a database that holds no drones |
| `SIM_SEED`, `DRONE_COUNT`, `DRONE_ID_OFFSET`, `KERNEL_LOG_RATE`, `WARNING_AT_START` | as the simulator | Shared with the simulator, so the seed matches the live fleet |
| `LOG_LEVEL` | `info` | `debug` logs each batch received |

</details>

<details>
<summary><b>Web dashboard</b> (built into the web image)</summary>

| Variable | Default | What it sets |
| --- | --- | --- |
| `NEXT_PUBLIC_API_URL` | `http://localhost:8080` | The server's address as the browser sees it; if changed, update `WS_ALLOWED_ORIGINS` |
| `NEXT_PUBLIC_WS_BACKOFF_MIN_MS` / `_MAX_MS` | `500` / `10000` | Live socket reconnect backoff (jittered, doubling) |
| `NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS` | `30000` | A silent socket is taken for dead and reopened |
| `NEXT_PUBLIC_LOG_BUFFER_LINES` | `5000` | Lines the live log view keeps |
| `NEXT_PUBLIC_LOG_BACKFILL_LINES` | `200` | Stored lines loaded after a filter change, reconnect or return to the tab |
| `NEXT_PUBLIC_LOG_RATE_WINDOW_S` / `_SKIPPING_S` | `5` / `3` | When skipping is continuous, one rate line replaces the "lines skipped" dividers |
| `NEXT_PUBLIC_FLEET_RECONCILE_MS` | `5000` | How long the drone list may disagree with the fleet total before it reloads |
| `NEXT_PUBLIC_ALERT_FADE_MS` | `5000` | How long a resolved alert stays in the feed, fading |
| `NEXT_PUBLIC_CHART_RELOAD_MS` | `60000` | How often the 6 h and 24 h chart ranges reload |
| `NEXT_PUBLIC_CHART_GAP_MIN_MS` | `30000` | Shortest silence drawn as a gap in the chart |
| `NEXT_PUBLIC_CHART_LIVE_FRAMES` | `4000` | Live frames kept for the 15 min and 1 h ranges |
| `NEXT_PUBLIC_HEALTH_POLL_MS` | `5000` | How often the dashboard checks `/readyz` for its "Live data may be delayed" banner |

</details>

<details>
<summary><b>PostgreSQL and test tools</b></summary>

| Variable | Default | What it sets |
| --- | --- | --- |
| `POSTGRES_DB` / `POSTGRES_USER` / `POSTGRES_PASSWORD` | `fleet` / `fleet` / `fleet` | Local demo database credentials (not a secret) |
| `POSTGRES_PORT` | `5432` | Port published on this machine; set e.g. `55432` if 5432 is taken |
| `FUZZTIME` | `30s` | `make fuzz` duration |
| `LOAD_DURATION` | `10m` | `make load` measuring time |
| `DRILLS`, `SPECS`, `QUICK` | empty | `make e2e-only`'s drills, browser specs and short mode |
| `BASE_URL` | `http://localhost:3000` | Where Playwright points |

The drills' own knobs are in [tests/e2e/README.md](tests/e2e/README.md).

</details>

## Using the stack

### The server

The server listens on http://localhost:8080:

- `POST /v1/ingest` takes the agents' batches. `GET /v1/agents/{id}/commands` is their command long-poll, and `POST /v1/agents/{id}/commands/{cid}/result` takes a command's result. `GET /v1/seed` tells the simulator where the seeded history starts.
- `/ws` is the dashboard's WebSocket, and the REST API under `/api/` is described by `/api/openapi.json`.
- `/metrics` serves Prometheus metrics: ingest, shards, database writer, presence, alerts, commands, WebSocket and the agents' reported drops, plus Go's memory and goroutines.
- `/healthz` says the process is alive. `/readyz` says whether it is ready (`200`), still starting or stopping, or degraded (`503`, with the reasons: database unreachable, writes failing, backed up or lagging over `DB_WRITE_LAG_MAX`, or a shard worker stalled). `/readyz` drives the Compose health check, so `docker compose ps` shows a degraded server as unhealthy, and the dashboard shows a "Live data may be delayed" banner.

Logs are JSON lines (`make logs`). The Go profiler listens on port 6060 inside the server's container only (`PPROF_ADDR`). For a heap profile:

```sh
docker compose -f deploy/docker-compose.yml exec server wget -qO- localhost:6060/debug/pprof/heap > heap.pb.gz
go tool pprof heap.pb.gz
```

On every start the server brings the database schema up to date. The migrations are plain SQL files in `internal/store/migrations`, built into the binary and applied with `golang-migrate`.

### The demo seed

When the database holds no drones and `SEED=true`, the server loads the demo seed before it opens ingest, in one transaction (about 10 s for 1,000 drones). It contains:

- 24 h of per-minute history for every drone, made by fast-forwarding the same drone models the simulator runs (`SIM_SEED`, `DRONE_COUNT`, `DRONE_ID_OFFSET`), with about 200 resolved alerts that each match a breach in the history;
- the last 15 minutes of raw telemetry and logs, and a dozen commands;
- three Warning drones (`WARNING_AT_START`), whose history ends mid-breach with an Active `motor_overheat` and an Acknowledged `low_battery` alert;
- ten Offline drones, `drn-9001` … `drn-9010`, silent for about 90 minutes.

The simulator asks the server where the seeded history starts (`GET /v1/seed`) and fast-forwards each drone model from there. Each drone's live data continues its history without a jump, and the Warning drones keep breaching for about 15 minutes before they recover by themselves. A database that already holds drones is not seeded again; `make reset` or `make demo` starts from a fresh seed.

### The simulator's control API

It listens on http://localhost:9090, reachable from this machine only:

```sh
curl localhost:9090/control/drones                          # every drone's state, boot_id and counters
curl -X POST localhost:9090/control/drones/drn-0005/kill    # stop a drone: its traffic stops
curl -X POST localhost:9090/control/drones/drn-0005/revive  # restart it, with a new boot_id
curl -X POST localhost:9090/control/drones/drn-0005/burst   # a 10 s log storm: its kernel logs 250 times faster
curl -X POST localhost:9090/control/drones/drn-0005/scenario -d '{"scenario": "anomalous"}'  # breach episodes from about 10 s on
curl -X POST localhost:9090/control/fleet/mix -d '{"nominal": 70, "anomalous": 20, "flaky": 10}'  # reassign the whole fleet (as FLEET_MIX does)
```

Each drone runs one of three scenarios:

- `nominal`: normal flight.
- `anomalous`: a breach episode every 2–4 minutes (motor overheat, battery sag or weak signal), each with a burst of kernel ERROR logs.
- `flaky`: a chaos layer around the drone's HTTP client drops 20% of sends, sends 10% of batches twice, and holds 15% back until after the next batch. It also delays command collection by 0–40 s, and goes silent for 20–40 s every 3–6 minutes. The faults so far show under `counters.chaos` in `/control/drones`, and the same `SIM_SEED` replays the same faults.

`FLEET_MIX` shares them out (default 85/10/5 %); `go run ./cmd/simulator --scenario=anomalous` runs every drone in one.

### Alert rules

Alert rules live in [deploy/alerts.yaml](deploy/alerts.yaml). Each rule names a metric (`battery_pct`, `motor_temp_c` or `signal_dbm`), a `breach` threshold and a safer `clear` threshold, an optional `for` duration, and a severity (`WARN` or `CRITICAL`). Compose mounts the file into the server, so after an edit `docker compose -f deploy/docker-compose.yml restart server` is enough. An invalid file stops the server at start-up with a message naming the rule and the problem (`docker compose -f deploy/docker-compose.yml logs server`). `curl localhost:8080/api/alert-rules` shows the rules the server loaded.

## Architecture decisions

The design docs give the full reasoning: [high-level design](docs/design/01-high-level-design.md), [edge layer](docs/design/02-edge-layer.md), [central server](docs/design/03-central-server.md), [data layer](docs/design/04-data-layer.md) and [web dashboard](docs/design/05-web-dashboard.md). This section gives each main choice as built, and the alternative it was weighed against.

### Overview

```mermaid
flowchart TB
  subgraph sim["simulator container: one process, 1,000 virtual drones"]
    direction LR
    mockgen["C mock kernel<br/>mockgen, one per drone"] -- "128-byte records<br/>Unix socket" --> decoder
    subgraph agent["Go agent, one per drone"]
      decoder["decoder"] --> rings["priority rings<br/>high, low, telemetry"]
      model["drone model<br/>telemetry, 1 Hz"] --> rings
      rings --> shipper["shipper<br/>batch, gzip, retry"]
      poller["command poller<br/>and report outbox"]
    end
  end

  subgraph server["server container: one Go process"]
    ingest["ingest<br/>POST /v1/ingest"] --> shards["32 shard workers<br/>dedup, ordering, presence, alerts"]
    shards --> writer["database writers<br/>COPY batches"]
    shards --> broker["WebSocket broker<br/>/ws"]
    cmds["command service<br/>long-poll, sweeper"] --> broker
    api["REST API<br/>/api"] -. "reads views" .-> shards
  end

  pg[("PostgreSQL 16<br/>hourly partitions, rollup")]
  web["web container<br/>Next.js dashboard"]

  shipper -- "HTTP + gzip JSON" --> ingest
  cmds -- "commands, HTTP long-poll" --> poller
  poller -- "command reports" --> cmds
  writer --> pg
  cmds --> pg
  api --> pg
  broker -- "live streams" --> web
  web -- "snapshots, ack, send command" --> api
```

Data flows from the drones to the server, then on to storage and the dashboard. Commands are the one path back to the drones, and they also go through the server. The server is the single source of truth: drones report facts, the server decides what they mean (status, alerts, command state), and the dashboard only shows the result.

### Protocols

| Link | Chose | Over | Why |
| --- | --- | --- | --- |
| Kernel → agent | A Unix stream socket carrying fixed 128-byte records, decoded in pure Go | Length-prefixed frames, a `SOCK_SEQPACKET` or datagram socket, or reading the struct through cgo | A fixed size needs no framing, and `io.ReadFull` never yields half a record. A packet socket frames each record for free, but a kernel exposing a log would most likely offer a stream, and a packet socket drops silently when its buffer fills, which is the loss the rings are meant to count. A cgo call costs far more than a Go call and complicates cross-compiling the image. The layout is generated from the header instead (below), which gives the same safety at build time |
| Agent → server, data | HTTP/1.1 `POST /v1/ingest` with gzip JSON batches; `202` on enqueue; `429`/`503` with `Retry-After` to slow down | gRPC with protobuf, MQTT, or a WebSocket per drone | Easy to inspect with `curl` and to test with `httptest`. gzip removes most of the size cost (repetitive logs shrink 5–10×). Each request stands alone, so a retry is simply the same bytes again. gRPC is the scaling path (see [Scaling](docs/design/01-high-level-design.md#scaling-beyond-10000-drones)) |
| Acknowledgement point | `202` once the batch is on its shard's queue | `202` only after the database commit | It keeps agent latency independent of the database. The cost: a crash loses what the writer still holds, normally under a second, but up to `DB_QUEUE_ROWS` rows (about 50 s at 1,000 drones) while the database lags; `/readyz` reports that lag past `DB_WRITE_LAG_MAX` |
| Server → agent, commands | HTTP long-poll `GET /v1/agents/{id}/commands?wait=25s`, and results posted back | A bidirectional gRPC stream or WebSocket, MQTT, or short polling | Survives flaky networks with no connection state to rebuild. 1,000 parked requests are cheap in Go, and a new command wakes its drone's poll at once through an in-memory signal |
| Command reports | Two routes: posted directly, and repeated in every data batch until either route is confirmed | The direct post only | A report gets through whenever anything gets through. The second route costs a few dozen bytes on a request that is sent anyway, and guarded updates make repeats harmless |
| Server → dashboard, live | One WebSocket per tab, carrying every subscription (`fleet`, `alerts`, `commands`, `logs`, `telemetry`), filtered on the server | Server-Sent Events, or polling | One connection for several streams, with subscribe and unsubscribe messages on the same socket. The server filters before sending, so a tab watching one drone's ERROR logs is not sent the fleet's |
| Server → dashboard, snapshots | REST under `/api`, described by an OpenAPI spec; the web's types are generated from it | Snapshots over the WebSocket | Plain cacheable requests that TanStack Query manages, and a contract that the server's tests check every response against. A renamed field fails the web build, not the demo |

### Database design

PostgreSQL 16 holds everything, with no extensions. Live state lives in the server's memory; the database is durable history and the backstop for every idempotency rule.

| Table | One row per | Key and indexes | Kept |
| --- | --- | --- | --- |
| `drones` | drone | `drone_id`; GiST on `location` | always |
| `telemetry` | frame | `(drone_id, boot_id, seq, timestamp)`; `(drone_id, timestamp DESC)`; hourly partitions | 6 h |
| `logs` | log line, INFO and above | `(drone_id, boot_id, seq, timestamp)`; by drone and time, by time, and WARN and up by time; hourly partitions | 2 h |
| `telemetry_1m` | drone per minute: average, minimum, maximum of each metric | `(drone_id, bucket)` | 7 days |
| `rollup_dirty` | drone minute that got a frame after the rollup passed it | `(drone_id, bucket)` | until the next pass |
| `alerts` | alert incident | `alert_id`; partial unique `(drone_id, rule)` while Active or Acknowledged | 30 days after resolved |
| `commands` | command | `command_id`; unique `(drone_id, idempotency_key)`; partial indexes on open commands | 30 days after finished |
| `seed_info` | the seed (one row) | where the seeded history starts | always |

| Choice | Over | Why |
| --- | --- | --- |
| Plain PostgreSQL for state, time series and logs | TimescaleDB, ClickHouse for logs, Redis for live state | One store to run, seed and test. It has the constraints and conditional updates idempotency needs, and `COPY` for fast batch writes. The others are the scaling path |
| Unique keys `(drone_id, boot_id, seq, timestamp)` with `ON CONFLICT DO NOTHING` | Trusting the server's in-memory dedup alone | Memory forgets on a restart; the key catches every repeat that slips past it. `timestamp` is in the key because a partitioned table's unique key must include the partition column, and a resent frame carries the same timestamp |
| `COPY` into an unlogged staging table, then `INSERT … SELECT … ON CONFLICT DO NOTHING`, in one transaction | Plain `COPY`, or row-by-row inserts | `COPY` is the fastest way in but cannot skip conflicts. Staging keeps both the speed and the dedup |
| Hourly range partitions, made ahead and dropped at retention, with no `DEFAULT` partition | `DELETE` by age, or TimescaleDB | Dropping a partition is instant and leaves no bloat. Ingest refuses timestamps outside the window, and the writer drops and counts any row with no partition, so nothing piles up unseen |
| A per-minute rollup recomputed over a sliding window, plus `rollup_dirty` marks for very late frames | Querying raw rows for long charts, or a continuous aggregate | Charts longer than 6 h still work after raw partitions are gone, and late frames are folded in. Every chart is bucketed with `date_bin` to at most 500 points |
| The built-in `point` type with a GiST index for "drones in this area" | PostGIS | No extension to install. `point` measures flat x/y distance, which is fine for rectangles at city scale |
| No foreign key from `telemetry` and `logs` to `drones` | Foreign keys | A check on every hot-path row would slow writes. The server creates a drone's row from the first batch it sees, since every batch carries `firmware_ver` and `home_location` |
| DEBUG logs live-only | Storing them | DEBUG is useful in the live tail and would roughly double the stored log volume |

Migrations are plain SQL in [internal/store/migrations](internal/store/migrations), built into the server and applied with `golang-migrate` on every start.

### Concurrency

| Where | Chose | Over | Why |
| --- | --- | --- | --- |
| Server state | 32 shard workers. Each drone belongs to exactly one, picked by `fnv32a(drone_id)`, and only that goroutine changes the drone's state. Each worker reads a bounded inbox of 256 batches, and a full inbox answers `429` | A shared map behind a lock, or one goroutine per drone | Ordering, dedup, presence and alerts per drone need no locks, and acknowledging an alert goes through the same worker as a message, so it cannot race with telemetry. 32 queues are easy to bound and watch. The model maps one-to-one onto partitions of a message log when scaling out |
| Reads of server state | Each worker publishes an immutable `DroneView` per drone behind an `atomic.Pointer`, and a snapshot of its open alerts | Reading under a lock, or asking the worker | REST handlers and the broker never touch live state or wait on a worker. Fleet counts and the alert feed need no SQL |
| Worker outputs | Non-blocking: rows go to bounded writer queues, and events go to the broker with a `select … default` | Writing inline | A slow database or a slow browser never stalls ingestion |
| Database writes | One goroutine per table (telemetry, logs) flushing every 200 ms or 5,000 rows; past `DB_QUEUE_ROWS`, INFO rows are shed first, then ingest answers `503`. Drone rows and alerts go through their own writers, which merge changes per drone or alert | A write per batch | Few large writes instead of many small ones. The queue bounds memory, and shedding is counted |
| Agent rings | Three fixed rings per drone: high (ERROR, CRITICAL, UNKNOWN), low (DEBUG, INFO, WARN) and telemetry, each behind a mutex held for nanoseconds. The shipper peeks a batch and removes it only after `202` | A lock-free single-producer ring | Overwrite-oldest means the producer must move the consumer's tail, which breaks the lock-free design. No two drones share a ring, so the lock is never contended. Peek and commit means a failed send loses nothing |
| WebSocket broker | Per-client send buffer of 1,024 messages, and a non-blocking publish. On a full buffer, `logs` and `telemetry` skip and report `skipped` with a count; `fleet`, `alerts` and `commands` send `resync`, and the client reloads over REST. Each connection's writer goroutine numbers what it actually sends | Blocking on a slow client, or dropping silently | A slow tab only hurts itself. Every drop is reported, so a gap in `seq` would mean an unreported loss, which the client treats as a reason to reload |
| Dashboard log view | A 5,000-line ring outside React, one render per animation frame, and virtualised 24 px rows | Appending to React state per message | Its cost is fixed however fast logs arrive: memory at 5,000 lines, DOM at the visible rows, renders at 60 a second |
| Dashboard state | REST snapshot plus WebSocket events, merged by a per-entity `version` | Trusting arrival order | A snapshot that arrives after a newer event, or a repeated event, can never roll the view back |

### The kernel interface

We wrote the kernel header and the mock generator ourselves, as the team asked on Dec 8: no `kernel_log.h` was provided. The header is [kernel/kernel_log.h](kernel/kernel_log.h), and the generator is [kernel/mockgen.c](kernel/mockgen.c) with its templates in [kernel/gen.c](kernel/gen.c).

**The record.** `struct kernel_log` is exactly 128 bytes:

| Offset | Size | Field | C type | Meaning | Agent's JSON |
| --- | --- | --- | --- | --- | --- |
| 0 | 8 | `timestamp` | `uint64_t` | nanoseconds since the Unix epoch | `timestamp`, RFC 3339 with milliseconds, UTC |
| 8 | 1 | `log_level` | `uint8_t` (`enum kernel_log_level`) | see below | `level` |
| 9 | 3 | (padding) | | inserted by the compiler; contents undefined, never read | |
| 12 | 4 | `error_code` | `int32_t` | a positive Linux errno value, 0 for none | `error_code` |
| 16 | 4 | `flow_id` | `uint32_t` | groups the events of one operation | `flow_id` |
| 20 | 108 | `message` | `char[108]` | text, NUL-padded; not NUL-terminated when it fills the array | `message` |

- **Byte order.** Little-endian. The header refuses to compile on a big-endian target (`#error`), and `_Static_assert`s pin the size and every offset.
- **Size.** 128 bytes, over a 108-byte message: a power of two that holds the brief's five fields and a line of text, with the padding where the compiler puts it. A shorter message would cut common kernel lines; a longer record would carry mostly NULs.
- **Framing.** Records are written back to back on a Unix domain stream socket, with no length prefix or delimiter: one record is one frame. The generator creates and listens on the socket, as a kernel exposing its log would, and the agent connects to it. A `SOCK_SEQPACKET` or datagram socket would frame each record by itself, but a stream is what a kernel log interface is most likely to offer, and a packet socket drops silently when its buffer is full, where a stream blocks the generator and loses nothing (see [kernel/README.md](kernel/README.md#implementation-notes)).
- **Control channel.** The generator takes single characters on stdin to start error episodes and log storms. Stdin is a pipe the simulator already owns as the parent process; a signal could not carry a mode, and a control socket would be a second path to manage per drone.
- **`message`.** The agent cuts it at the first NUL. If no NUL is present, all 108 bytes are the text. Each run of invalid UTF-8 becomes one U+FFFD, as Go's `strings.ToValidUTF8` does, so the JSON is always valid.
- **Levels.** `DEBUG = 0`, `INFO = 1`, `WARN = 2`, `ERROR = 3`, `CRITICAL = 4`. Any other value decodes as `UNKNOWN`, is counted, and goes to the high-priority ring: an unexpected value is more likely a problem than noise.
- **Short reads.** The agent reads with `io.ReadFull` into a reused buffer, so a record is decoded only once all 128 bytes have arrived. A stream that ends inside a record discards the partial bytes and counts as a disconnect.
- **Disconnects and reconnects.** When a connection that delivered records ends, the agent logs a WARN agent event and reconnects with backoff, from `KERNEL_RECONNECT_MIN` (100 ms) doubling to `KERNEL_RECONNECT_MAX` (5 s). A failed dial, or a connection that closes before any record, is retried with the same backoff but logged at debug, with one WARN once the backoff reaches its maximum, so a source that accepts and drops connections cannot flood the logs. Once records flow again, an INFO event says how long the kernel was gone. The generator writes only while an agent is connected and waits for the next connection, and every connection starts on a record boundary. The simulator restarts a generator that exits, after `GENERATOR_RESTART_DELAY`. Telemetry and shipping carry on meanwhile.

**What a different header or generator would touch.**

- **A different header** (other field order, integer sizes or message length): replace `kernel/kernel_log.h` and run `go generate ./agent/kernelabi`. That rewrites [agent/kernelabi/layout_gen.go](agent/kernelabi/layout_gen.go) from the header through cgo, and the decoder reads offsets and sizes only from that file, so no decoder code changes. A cgo test fails while the generated file is stale, and [tests/kernel/header_change_test.go](tests/kernel/header_change_test.go) proves the round trip with a reordered header. Also regenerate the golden records (`make -C kernel golden`). The level values are generated too, but the C generator indexes its message tables by them, so changing them means changing `kernel/gen.c` as well. If the header adds a field the JSON should carry, the decoder and the contract gain that one field.
- **A different generator:** change `KERNEL_GEN_CMD`, a command template in which `{socket}` becomes the drone's socket path and `{rate}` the event rate. Any program that listens on the socket and writes `struct kernel_log` records works, with no code change. The control channel on stdin (error episodes, log storms) is our own extra: a generator without it still works, but the anomalous scenario's error bursts and the log-storm drill need it.

## Resilience strategy

Four rules carry the whole design. Each failure below is handled by one of them, and each row links to the tests that prove it.

1. **At-least-once delivery with idempotent receivers.** Every sender retries freely, and every receiver makes a repeat harmless: the server deduplicates batches and items, the database's unique keys catch anything that slips through, the agent runs a command once, and command transitions are guarded updates.
2. **Order comes from sequence numbers, not clocks.** Every item carries `(drone_id, boot_id, seq)`. Within a boot, `seq` decides what is newer; device timestamps are used only across boots. Only the newest frame moves live state and alerts; older frames are stored as history.
3. **Presence comes from the server's clock.** A drone is Offline after `OFFLINE_AFTER` without a batch, by the server's receive time, so a drone with a wrong clock is still judged correctly.
4. **Every hop is bounded, and says what happens when it is full.** Nothing waits on a slower neighbour: a full buffer drops the least important data and counts it, or answers "slow down", and the sender keeps its data until the receiver catches up.

The drills in [tests/e2e/](tests/e2e/) show the same behaviour on the whole stack; [tests/e2e/README.md](tests/e2e/README.md) gives each drill's exact checks.

### Data: duplicates, order and staleness

Every telemetry frame is one of four kinds, decided by the drone's shard worker:

| Kind | Test | What happens |
| --- | --- | --- |
| Duplicate | Same `(boot_id, seq)` seen before | Dropped and counted; never stored or streamed twice |
| History | Older than the drone's latest frame: a lower `seq` in the same boot, a frame of a boot the drone has left, or an older timestamp from another boot | Stored and charted; never changes live state or alerts |
| Current but stale | Newest, but older than `STALE_AFTER` (30 s) on arrival, typically a backlog after a reconnect | Becomes the latest state; skips the alert engine, so an episode that ended minutes ago pages no one |
| Current | Newest and fresh | Becomes the latest state and is checked against the alert rules |

Duplicates are caught at three layers, cheapest first: a repeated batch (same `boot_id` and `batch_seq`) is answered `202` and skipped whole; a per-drone memory of the last `DEDUP_KEYS` keys per stream catches repeated items inside reshuffled batches; and the unique key `(drone_id, boot_id, seq, timestamp)` with `ON CONFLICT DO NOTHING` catches anything after a restart. Logs are never reordered: they are deduplicated the same way, stored and streamed in arrival order, and marked `late` when older than `STALE_AFTER`.

### Failure modes

Every row of the high-level design's [failure-modes table](docs/design/01-high-level-design.md#failure-modes), plus the restarts and kernel failures the brief also names.

| Failure | Detected by | Response | Operator sees | Proved by |
| --- | --- | --- | --- | --- |
| Duplicate telemetry or log | Batch key, item key memory, unique index | Ignored and counted (`ingest_items_total{result="duplicate"}`) | Nothing | [shard_test.go](internal/shard/shard_test.go) `TestWorkersStoreDedupAndPublish`; [writer_integration_test.go](internal/store/writer_integration_test.go) `TestWriterStoresARepeatedBatchOnce`; [shuffle_test.go](internal/shard/shuffle_test.go) `TestShuffledDeliveryMatchesInOrderDelivery`; drills `ingest.sh` and `flaky.sh` (no key stored twice) |
| Out-of-order frame | `seq` lower than the latest, or a boot already left | Stored as history; live state and alerts unchanged; the rollup folds it into its minute | Nothing; the chart puts it at its timestamp | [shuffle_test.go](internal/shard/shuffle_test.go): a shuffled, partly duplicated delivery ends in the same state and rows as in-order delivery, with at most one open alert per rule, over 1,000 random cases; `TestABreachSeenOnlyThroughLateFramesOpensNoAlert`; [rollup_integration_test.go](internal/store/rollup_integration_test.go) `TestRollupFoldsInLateFrames`; [TelemetryChart.test.tsx](web/components/inspector/TelemetryChart.test.tsx) "a late frame lands at its timestamp" |
| Stale frame | Older than `STALE_AFTER` on arrival | Updates the latest state, skips alerts | The Inspector dims the value, with its age | [shard_test.go](internal/shard/shard_test.go) `TestStaleFramesAreAppliedAndCounted`; [alerts_test.go](internal/shard/alerts_test.go) `TestStaleFramesMoveNoAlert`; [DroneView.test.tsx](web/components/inspector/DroneView.test.tsx) "a value from a stale frame is dimmed" |
| Drone silent past `OFFLINE_AFTER` | Each shard's presence sweep, every `PRESENCE_SWEEP_INTERVAL` | Offline; a fleet delta goes out; open alerts stay open | Offline pill and count | [presence_test.go](internal/shard/presence_test.go) `TestPresenceOfflineThenOnlineFromBacklog`; drill `presence.sh`; [presence.drill.spec.ts](web/e2e/presence.drill.spec.ts) |
| Drone reconnects with a backlog | Its first accepted batch | Online at once, even if the batch is all backlog; the backlog is classified as usual and stored | Online again; history fills in | [presence_test.go](internal/shard/presence_test.go) `TestPresenceOfflineThenOnlineFromBacklog`, `TestPresenceARepeatedBatchBringsADroneBack`; [rollup_integration_test.go](internal/store/rollup_integration_test.go) `TestRollupFoldsInABacklogTenMinutesLate`; drill `flaky.sh` |
| Agent restarts | A new `boot_id` with a newer timestamp | New sequence accepted from 0; the old boot's late frames become history; one WARN "drone restarted" log (`seq = -1`) says buffered data may be lost | One restart marker in the drone's logs | [agent_test.go](agent/agent_test.go) `TestARestartedAgentGetsANewBootIDAndNumbersFromZero`; [shard_test.go](internal/shard/shard_test.go) `TestARebootKeepsTheNewBootCurrent`, `TestARestartIsMarkedOnce`; drill `control.sh` (exactly one marker) |
| Drone clock wrong, for example reset to 1970 | Timestamp more than `CLOCK_SKEW_MAX` ahead of the server, or older than `TELEMETRY_RETENTION` | Dropped and counted by reason (`future`, `too_old`) | One CRITICAL "clock skew" log per drone per `CLOCK_SKEW_LOG_INTERVAL` | [clockskew_test.go](internal/ingest/clockskew_test.go) `TestItemsOutsideTheServersClockWindowAreDropped`; [shard_test.go](internal/shard/shard_test.go) `TestClockSkewIsLoggedOncePerIntervalPerDrone`; [rows_integration_test.go](cmd/server/rows_integration_test.go) `TestRebootWithAResetClockIsLoggedNotStored` |
| Server down or answering `5xx` | A failed request on the agent | Exponential backoff with full jitter (250 ms to 30 s), resending the same bytes; rings keep ERROR and CRITICAL first | A gap that fills in when the server returns | [retry_test.go](agent/retry_test.go) `TestRetriesResendTheSameBatch`, `TestItemsBufferWhileABatchIsRetried`, `TestBackoffIsFullJitterUpToTheMaximum`; drill `backpressure.sh` (a 60 s server outage: every ERROR and CRITICAL arrives) |
| Server overloaded | A full shard inbox | `429` with `Retry-After: 1`; the agent waits at least that long | Slightly higher latency | [shard_test.go](internal/shard/shard_test.go) `TestAFullInboxIsBusy`; [status_test.go](internal/ingest/status_test.go) `TestIngestStatusCodes`; [retry_test.go](agent/retry_test.go) `TestRetryAfterIsCappedAtTheMaximumBackoff` |
| Malformed or hostile batch | Validation, body limits | Bad items dropped and counted; a bad envelope gets `400`, an oversized body `413`, and the agent drops that batch with a CRITICAL agent log instead of resending it forever; a gzip bomb stops at 16 MB | Nothing, or the agent's CRITICAL log | [ingest_test.go](internal/ingest/ingest_test.go) `TestGzipBombIsRejectedWithoutMemoryGrowth`, `TestRejectedRequests`; [status_test.go](internal/ingest/status_test.go) `TestIngestDropsAndCountsInvalidItems`; [retry_test.go](agent/retry_test.go) `TestARejectedBatchIsDroppedAndReported`; [record_fuzz_test.go](agent/record_fuzz_test.go) (random bytes never crash the decoder) |
| Command never collected | The timeout sweeper, every `COMMAND_SWEEP_INTERVAL` | Timed Out at its `expires_at` (`COMMAND_TIMEOUT`, 30 s); final | Timed Out in the command panel | [report_test.go](internal/commands/report_test.go) `TestSweeper`; [commands_integration_test.go](internal/store/commands_integration_test.go) `TestCommandsSweepAndLateResults`; drill `commands.sh` (Timed Out to a dead drone, for good) |
| Result arrives after the timeout | The guarded update matches no row | Nothing changes; the result is kept in `late_result`, counted and published once | Stays Timed Out, with "reported completed 0.4 s after the deadline" | [report_test.go](internal/commands/report_test.go) `TestALateResultAfterTimedOutChangesNothing`, `TestReportsAroundTheDeadline` |
| Command delivered twice | The agent's recent-ID set (`COMMAND_DEDUP_IDS`, `COMMAND_DEDUP_TTL`) | Runs once; the stored result is sent again. A command past its `expires_at` is refused (`failed: expired`) | Nothing | [commands_test.go](agent/commands_test.go) `TestACommandDeliveredThreeTimesRunsOnce`, `TestAnExpiredCommandIsRefused` |
| Command reports lost | The report outbox: unconfirmed reports ride in every data batch | Applied once, whichever route arrives first | The command still moves to Completed | [commands_test.go](agent/commands_test.go) `TestReportsRideInBatchesWhenDirectPostsFail`; [reports_test.go](internal/ingest/reports_test.go) `TestBatchReportsAreAppliedBeforeTheBatchIsTaken`; [commands_integration_test.go](cmd/server/commands_integration_test.go) `TestCommandsFinishWhenEveryDirectReportIsLost` |
| Slow dashboard tab | That client's full send buffer | Logs and telemetry skipped for that client only, reported as `skipped` with a count; state streams get `resync` and reload | A "N lines skipped" divider; the views reload | [broker_test.go](internal/stream/broker_test.go) `TestASlowClientGetsResyncWhileAFastOneGetsEverything`, `TestSkippedMarkersLandWhereTheDropHappened`, `TestFloodedClientIsToldAboutEveryDrop`; [logstorm.drill.spec.ts](web/e2e/logstorm.drill.spec.ts) |
| Dashboard socket drops | Close event, or no message for `NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS` (the server sends a heartbeat every 15 s) | Reconnects with jittered backoff, resubscribes, reloads snapshots and backfills logs; a `seq` gap also reloads | "Reconnecting" badge, then a divider in the log view | [socket.test.ts](web/lib/socket.test.ts) "reconnects with backoff, subscribes again and tells views to reload", "a seq gap tells every subscription to reload"; [broker_test.go](internal/stream/broker_test.go) `TestPingsDisconnectAClientThatStopsAnswering` |
| Database unavailable | Failing flushes; `/readyz` pings it every `HEALTH_CHECK_INTERVAL` | Live state carries on in memory; the writer keeps its rows and retries; `/readyz` reports degraded; once the queue is full (about 50 s at 1,000 drones), ingest answers `503` and agents keep their data, within their rings: `RING_TELEMETRY` frames (600, 10 min at 1 Hz) and `RING_LOW` logs (10,000), after which the oldest is overwritten and counted | "Live data may be delayed" banner; Compose shows the server unhealthy | [writer_test.go](internal/store/writer_test.go) `TestWriterKeepsRowsWhileTheDatabaseIsUnreachable`; [writer_integration_test.go](internal/store/writer_integration_test.go) `TestWriterRetriesAFailedFlushKeepingItsRows`; [main_test.go](cmd/server/main_test.go) `TestReadyChecks`; [db-outage.drill.spec.ts](web/e2e/db-outage.drill.spec.ts) (a 30 s outage, then recovery with no manual step) |
| Server restarts or crashes (`kill -9`) | Start-up | Reloads every drone's latest state, the boots it has left and its open alerts, and marks every drone `UNKNOWN` until it reports or `OFFLINE_AFTER` passes. Pending commands live in the database; the partial unique index keeps a still-breaching alert from opening twice. `/readyz` stays not ready until the shards hold it all | Drones Unknown for a few seconds, then Online | [recovery_integration_test.go](cmd/server/recovery_integration_test.go) `TestCrashRecovery`; [rows_integration_test.go](cmd/server/rows_integration_test.go) `TestPresenceAcrossARestart`, `TestABreachAcrossARestartIsOneAlert`, `TestOpenAlertsAreServedOnceReady`; [presence_test.go](internal/shard/presence_test.go) `TestPresenceRestartStartsUnknown` |
| Server stops (`SIGTERM`) | The signal | Ingest answers `503`, the shards drain their inboxes, the writer flushes and sockets close with 1001, within `SHUTDOWN_TIMEOUT` | A short gap; agents resend | [rows_integration_test.go](cmd/server/rows_integration_test.go) `TestSIGTERMUnderLoadLosesNoAcceptedBatch`; [shard_test.go](internal/shard/shard_test.go) `TestCloseDrainsTheInboxesThenRefuses` |
| Kernel socket closes, or the generator crashes | Read error, end of stream, or a record cut short | The agent logs a WARN (once per outage: at the disconnect, or once the backoff reaches its maximum if the kernel never answered) and reconnects (100 ms doubling to 5 s); a partial record is discarded; the simulator restarts an exited generator; telemetry keeps flowing | A WARN line, then logs resume | [agent_test.go](agent/agent_test.go) `TestAgentReconnectsWhenTheKernelSocketCloses`, `TestAgentDropsAPartialRecordAndReconnects`; [drone_test.go](simulator/drone_test.go) `TestDroneShipsGeneratorLogsAndRestartsTheGenerator`; [kernel-restart.drill.spec.ts](web/e2e/kernel-restart.drill.spec.ts) (logs resume within 5 s) |

### Commands: timeouts, late results and the two routes for reports

A command is Pending until the agent confirms receipt, then Delivered until it reports a result, and Timed Out if neither comes before its deadline. Completed, Failed and Timed Out are final. The database's `now()` sets every command time and decides every deadline, so the report handlers and the sweeper always agree on whether it has passed.

- **Delivery does not change state.** Handing a command out in a long-poll answer leaves it Pending, because on a flaky link that answer can be lost. Only the agent's `received` report moves it to Delivered.
- **Guarded updates.** Every transition is an `UPDATE … WHERE status IN (…) AND expires_at > now()`. A repeat matches no row and is counted as a repeat. A report after the deadline, or after the command ended another way, is a late result: stored in `late_result` with the time it came, counted in `command_late_results_total` and published once, so the panel can say how late it was. A report on one of the drone's commands always gets `200`, so the agent stops resending; a report on a command the drone does not have gets `404`, which the agent drops too.
- **Two routes for reports.** The agent posts each report directly, and also keeps it in an outbox whose unconfirmed reports ride in every data batch (`command_reports`) until either route is confirmed. Data batches leave every second and are retried until accepted, so a report gets through whenever anything gets through. If the database fails while a batch's reports are being applied, the server says how many it applied, and the agent keeps the rest for the next batch.
- **Exactly once on the drone.** The agent remembers recent command IDs and resends the stored result for a repeat. It refuses a command past its `expires_at`, so a command the operator saw time out never runs later by surprise.
- **Idempotent sends.** `POST /api/drones/{id}/commands` honours an `Idempotency-Key` header, which the dashboard sets per click, so a double click or a retried request returns the first command.

Proved by [command_test.go](internal/commands/command_test.go) (every allowed and refused transition), [report_test.go](internal/commands/report_test.go), [commands_integration_test.go](internal/store/commands_integration_test.go), [commands_test.go](internal/api/commands_test.go) `TestSendCommandWithARepeatedIdempotencyKey`, [CommandPanel.test.tsx](web/components/inspector/CommandPanel.test.tsx), and drill `commands.sh`: Return to Base reaches Completed, Failed when the drone is charging, and Timed Out when it is dead.

### Backpressure at every hop

| Hop | Bound | When full | Proved by |
| --- | --- | --- | --- |
| Kernel reader → rings | The reader only decodes and enqueues; it never waits on the network | Ring rules below apply | [retry_test.go](agent/retry_test.go) `TestItemsBufferWhileABatchIsRetried`, `TestStoppingDuringABackoffLeavesTheItemsBuffered` (items keep entering the rings while a send is stuck) |
| Agent low ring (DEBUG, INFO, WARN) | `RING_LOW` (10,000) | DEBUG refused above `RING_LOW_DEBUG_PCT` (80%); at 100% the oldest is overwritten; every drop counted per level and reported in each batch | [buffers_test.go](agent/buffers_test.go) `TestLowRingRefusesDebugAboveItsThreshold`, `TestBuffersFollowTheDropRules` |
| Agent high ring (ERROR, CRITICAL, UNKNOWN) | `RING_HIGH` (50,000) | Never drops while there is room; only then is the oldest overwritten, with a CRITICAL agent log in a reserved slot that goes first in the next batch | [buffers_test.go](agent/buffers_test.go) `TestNoImportantLogIsDroppedWhileThereIsRoom` (a property test); [retry_test.go](agent/retry_test.go) `TestTheOverwriteReportSurvivesAFullRing` |
| Agent telemetry ring | `RING_TELEMETRY` (600, 10 min at 1 Hz) | Oldest frame overwritten; the newest state always survives | [buffers_test.go](agent/buffers_test.go) `TestTelemetryRingKeepsTheNewestFrames` |
| Agent → server | One request in flight per drone; batches of at most 500 items or 256 KB; high-priority logs first, then telemetry, then low | `429`/`503`/network error: backoff with full jitter, honouring `Retry-After`; items stay in the rings until a `202` | [shipper_test.go](agent/shipper_test.go) `TestTakeFillsInPriorityOrderWithinTheLimits`; [retry_test.go](agent/retry_test.go) |
| Ingest body | 1 MB as sent, 16 MB unpacked | `413` | [ingest_test.go](internal/ingest/ingest_test.go) `TestGzipBombIsRejectedWithoutMemoryGrowth` |
| Shard inbox | `SHARD_INBOX` (256 batches) per shard | `429` with `Retry-After: 1` | [shard_test.go](internal/shard/shard_test.go) `TestAFullInboxIsBusy` |
| Database writer | `DB_QUEUE_ROWS` (50,000) per table | INFO log rows shed first and counted; then ingest answers `503`; rows still arriving from batches already queued are shed and counted (`db_rows_shed_total`) | [writer_test.go](internal/store/writer_test.go) `TestWriterShedsInfoRowsFirst`, `TestWriterShedsNewTelemetryWhenFull`; [status_test.go](internal/ingest/status_test.go) `TestIngestStatusCodes` |
| Broker → each dashboard socket | `WS_CLIENT_BUFFER` (1,024 messages); at most `WS_LOG_RATE` (200) log lines a second per subscription | `skipped` with a count for logs and telemetry, `resync` for state streams; never blocks the broker | [broker_test.go](internal/stream/broker_test.go) `TestFloodedClientIsToldAboutEveryDrop`, `TestLogsAreCappedPerSubscriptionAndSecond` |
| Browser log view | `NEXT_PUBLIC_LOG_BUFFER_LINES` (5,000) in a ring; one render per animation frame; only visible rows in the DOM | Oldest line overwritten | [LogTail.test.tsx](web/components/logs/LogTail.test.tsx) "50,000 lines: the DOM never holds more than about 60 rows"; [logstorm.drill.spec.ts](web/e2e/logstorm.drill.spec.ts) (the page's memory returns to its baseline after a 2-minute storm) |

The `backpressure.sh` drill runs the chain end to end: a log storm on one drone, renewed through a 60 s server outage, after which DEBUG has been shed and counted, every ERROR and CRITICAL has arrived, and the simulator's memory stayed flat.

## Containers

The whole system runs as four containers from [deploy/docker-compose.yml](deploy/docker-compose.yml), started with one command:

```sh
make demo                                              # afresh, seeded, with a guided tour
make light-demo                                        # the same with 200 drones and 5 C generators
make up                                                # keep the data; returns once every service is healthy
docker compose -f deploy/docker-compose.yml up --build # the same without make; Compose reads deploy/.env by itself
```

| Service | Image | Published | Health check | Starts after |
| --- | --- | --- | --- | --- |
| `postgres` | `postgres:16`, data in the `pgdata` volume | `5432` (`POSTGRES_PORT`) | `pg_isready` over TCP | — |
| `server` | Go, multi-stage build to Alpine, non-root, about 35 MB ([server.Dockerfile](deploy/docker/server.Dockerfile)) | `8080` | `/readyz`, so a degraded server shows as unhealthy | `postgres` healthy |
| `simulator` | Go plus the C `mockgen`, both built in the image, non-root, about 26 MB ([simulator.Dockerfile](deploy/docker/simulator.Dockerfile)) | `127.0.0.1:9090`, the control API, from this machine only | a ready file, written once every agent has reached its kernel generator | `server` healthy |
| `web` | Next.js standalone build on Node 26 Alpine, non-root, about 300 MB ([web.Dockerfile](deploy/docker/web.Dockerfile)) | `3000` | `GET /` | `server` healthy |

- **Start-up order.** Health checks order it, so the dashboard is usable once `make up` returns. The server migrates the schema, makes the partitions, loads the seed into an empty database and restores the shards before `/readyz` turns ready. Only then do the simulator and the web start.
- **Settings.** Every setting Compose passes comes from [deploy/.env](deploy/.env) (and `deploy/.env.local`), and the Compose file repeats each default after `:-`, so the file also works on its own. A few settings are fixed in the Compose file (`SERVER_URL`, `CONTROL_ADDR`, `READY_FILE`), and the ones marked "not in Compose" under [Configuration](#configuration) matter only when running without Docker.
- **The simulator** runs with `init: true`, which reaps generator processes that exit, and an open-file limit of 65,536: each C drone holds a socket, its generator's pipes and its HTTP connections. The fleet staggers drone starts over the first telemetry interval.
- **Shutdown.** `stop_grace_period` (15 s) is longer than the server's `SHUTDOWN_TIMEOUT` (10 s), so a graceful stop is never cut short. Every service restarts `unless-stopped`.
- **Not exposed.** The Go profiler (`PPROF_ADDR`, `:6060`) is not published at all, and the simulator's control API, which can kill drones, is published on localhost only.

### One C generator per drone

By default (`C_KERNEL_DRONES=all`) each of the 1,000 drones runs its own `mockgen` process, so every kernel log line crosses the C-to-Go bridge for real. [tests/load/RESULTS.md](tests/load/RESULTS.md) records what that costs (E5.8). It was measured with `KERNEL_LOG_RATE=5/s`, five times the default, on a Docker VM with 10 CPUs and 7.8 GiB:

| Measure | Simulator container |
| --- | --- |
| CPU | 66–90% of one core |
| Memory (cgroup) | 247–297 MiB |
| Processes | 1,002: the simulator, 1,000 generators and the init process |
| Each generator | about 0.57 MiB resident, mostly the shared binary and libc |

That fits a laptop, so the edge design's fallback, one C process feeding every drone through one socket, was not needed. For a lighter run, set `C_KERNEL_DRONES` to a number, for example `5` (what `make light-demo` passes): the first five drones run `mockgen`, and the rest use the Go emitter in [simulator/kernelgen](simulator/kernelgen). It writes byte-identical records into an in-memory pipe, which the same decoder reads; a test compares it with the C generator's golden records. At `0` no generator process runs, and only the tests exercise the C bridge.

## Trade-offs

**What was prioritised.** In the team's order: the end-to-end slice with backpressure first, then resilience and state integrity (duplicates, ordering, restarts, timeouts), then one-command reproducibility with realistic seed data and automated tests. Visual polish and scale beyond 1,000 drones came last: the UI uses a standard component kit (shadcn/ui), and 10,000+ drones is the design below, not a build.

**What was left out, on purpose.**

| Left out | Why | What it would take |
| --- | --- | --- |
| Authentication and roles | One trusted operator is assumed; drones are trusted too | Operator login (OIDC) in front of `/api` and `/ws`; a per-drone credential (mTLS or a signed token) on `/v1`, checked before a drone ID is accepted |
| High availability of the server | One instance is enough at this scale, and in-memory shards keep it simple | The scaling path below: stateless ingest and partition-owned workers |
| Disk spooling on drones | The simulator keeps the agent's buffers in memory, so a killed drone loses what it had not sent | Spool the high-priority ring to disk on a real drone |
| Stored DEBUG logs | They are useful in the live tail, and would roughly double the stored log volume | A setting, or a log store with retention by severity |
| A map view and long-term analytics | Not needed for the brief's journeys. The map was planned: its data source, the area search `GET /api/drones?bbox=…` ([internal/store/area.go](internal/store/area.go)), is built and tested, but there was no time left to build the view, so no UI uses that endpoint | A map component over the area search; a time-series store for analytics |

**Choices and their costs.**

| Chose | Cost |
| --- | --- |
| `202` once a batch is queued with its shard, not once it is committed | A server crash loses the accepted rows the writer still holds: normally under a second, but up to `DB_QUEUE_ROWS` (50,000 rows, about 50 s at 1,000 drones) while the database lags. `/readyz` reports degraded once the oldest row has waited `DB_WRITE_LAG_MAX` |
| Only fresh, newest frames move alerts | A breach seen only through late frames, after a newer frame had already arrived, opens no alert. It is still stored and charted |
| Backpressure from the database writer to ingest | During a database outage the writer queue (`DB_QUEUE_ROWS`, 50,000 rows) fills in about 50 s at 1,000 drones. Ingest then answers `503` before the shards see the batches, so drones turn Offline although they are sending. Their data stays on the drones and arrives when the database returns, as long as the rings hold it: telemetry for `RING_TELEMETRY` frames (10 min at 1 Hz), low-priority logs for `RING_LOW` entries; past that the oldest is overwritten and counted |
| `/readyz` drives the Compose health check | A degraded server (database down, writes lagging, a stalled shard) shows as unhealthy after the check's retries. Nothing restarts it, because live state carries on in memory |
| Item dedup memory of `DEDUP_KEYS` (2,048) keys per stream per drone, for every drone ID ever seen | About 260 KB per drone once full: 4,096 keys, each a 16-byte slot (the boot ID hashed to 64 bits plus the `seq`) in an LRU node with its map entry, about 64 bytes in all ([internal/fleet/keys.go](internal/fleet/keys.go)). Filling takes about 34 minutes at 1 Hz. The server's memory grows for its first 35 minutes, then holds at about 770 MB for 1,000 drones. The load test waits for that before measuring. Drones are never evicted, which is fine for a trusted fleet and not for untrusted IDs |
| One request in flight per drone | Throughput per drone is one batch per round trip, which is plenty at 1 Hz |
| Agent reconnect to the kernel socket without jitter | A fleet-wide kernel restart makes agents redial in step; harmless with one local socket each |

**The clock assumption.** Drone clocks are assumed to be roughly right (within seconds) and to keep running across a reboot. Ordering never depends on them within a boot: `seq` does. They matter only to order frames across boots, to decide staleness, and to place rows in partitions. The server guards that assumption. Items more than `CLOCK_SKEW_MAX` (5 min) ahead of the server's clock, or older than `TELEMETRY_RETENTION` (6 h), are dropped and counted by reason (`ingest_clock_skew_items_total{reason="future"|"too_old"}`). The server then writes a CRITICAL log for that drone naming the reason, at most once per drone per `CLOCK_SKEW_LOG_INTERVAL` (1 h). A drone whose clock was reset, say to 1970 by a reboot, is therefore a visible error, not a drone whose state silently stops changing.

**Testing gaps.** The screenshot baselines are macOS-only, because fonts render differently on Linux, so CI runs only the browser smoke test; the other browser tests run locally under `make e2e`. The nightly drills use 300 drones, because a hosted runner cannot carry 1,000; the full fleet runs locally in `make e2e` and `make load`. [docs/TESTING.md](docs/TESTING.md#coverage) lists every remaining gap.

## Load test results

`make load` ran the default 1,000-drone fleet for 10 minutes, once the server had been up 50 minutes, on an Apple M5 laptop (10 CPUs; Docker VM with 7.8 GiB). A WebSocket client timed the live frames of 60 drones from their timestamp to their arrival, and the server's `/metrics` was read every 10 s. Full report: [tests/load/RESULTS.md](tests/load/RESULTS.md).

| Measure | Result | Target |
| --- | --- | --- |
| Frame to dashboard, p50 / p95 / p99 / max | 491 ms / **960 ms** / 996 ms / 1,163 ms (35,990 frames) | p95 under 2 s |
| Server heap, fitted growth over the run | −4.1% (346–664 MB, GC sawtooth) | at most 10% |
| Server resident memory, fitted growth | −0.1% (about 770 MB throughout) | at most 10% |
| Goroutines, fitted growth | −8.5% (2,149–2,524) | at most 5% |
| Batches accepted / turned away (`429`, `503`) | 597,383 / 0 | |
| Duplicate frames and log lines received (`ingest_items_total{result="duplicate"}`; the `ingest.sh` and `flaky.sh` drills check that none is stored) | 0 | 0 |
| Logs dropped by agents, rows shed by the writer, frames skipped to the client | 0 | |

Most of the latency is the agent's batching: a frame waits up to `BATCH_MAX_WAIT` (1 s) for its batch, which fits a median near half a second. Ingest accepted about 1,000 frames and 1,000 log lines a second, at the default `KERNEL_LOG_RATE` of one kernel event per drone per second.

## Scaling past 10,000 drones

At 10,000 drones and 1 Hz the server takes about 10,000 frames a second, and at an assumed 5 log events per drone per second, 50,000 log lines a second: ten to fifty times this build's load. The single-owner shard model is what carries over. Every drone already has exactly one owner, so growing means spreading shards over machines, not redesigning the rules.

**Step 1: the same build, one bigger machine.** Probably enough for about 10,000 drones, but not measured. At 1,000 drones with 5 log events per drone per second, the server used 23–38% of one core and PostgreSQL 21–33% ([tests/load/RESULTS.md](tests/load/RESULTS.md)), so ten times the load is within a large machine's CPU. Two single-threaded parts would be the first to give: the database writer has one goroutine per table, so 50,000 log rows a second go through one `COPY` pipeline, and the fleet stream's `drones` event lists every changed drone each `FLEET_DELTA_INTERVAL`, which at 10,000 drones is a large message per client four times a second. Both have fixes below (partitioned writers, server-side aggregation) that step 2 brings forward if step 1 shows them first.

- **Dedup memory.** At about 260 KB per drone, `DEDUP_KEYS=2048` would need about 2.6 GB at 10,000 drones. A repeated batch is caught whole by its `batch_seq`, and the database's unique key catches the rest, so the item memory only has to cover a few reshuffled batches. A smaller `DEDUP_KEYS` (a few hundred keys) cuts it by an order of magnitude; the keys are already packed into 16 bytes, so the rest of the cost is the LRU node and map entry per key. Shards should also forget drones silent for longer than the retention window.
- **More shards.** At the default 32 shards each would handle about 300 frames a second, ten times today's; raise `SHARD_COUNT` with the cores.
- **The database.** TimescaleDB hypertables with compression in place of hand-made partitions and rollup, and PgBouncer with a read replica, so chart and backfill reads stop competing with ingest.
- **The simulator.** Several simulators side by side with `DRONE_ID_OFFSET`. At 10,000 generator processes, use the single-process C generator the edge design describes, or the Go emitter.

**Step 2: scale out.**

| Concern | This build (1,000 drones) | 10,000+ drones |
| --- | --- | --- |
| Ingest | One server process | Stateless ingest replicas behind a load balancer |
| Ordering and ownership | In-process shards keyed by `drone_id` | A durable log (Kafka, Redpanda or NATS JetStream) partitioned by `drone_id`, with one worker per partition: the same single-owner rule, and a crash replays from the log instead of losing the last second |
| Telemetry storage | PostgreSQL, hourly partitions, per-minute rollup | TimescaleDB with compression and continuous aggregates, or ClickHouse |
| Log storage | PostgreSQL, 2 h retention | ClickHouse or OpenSearch, with retention by severity and full-text search |
| Live fan-out | A broker inside the server | A WebSocket gateway tier subscribing to per-drone topics |
| Agent link | HTTP + gzip JSON, long-poll for commands | gRPC bidirectional streams with protobuf: fewer bytes and less CPU per frame |
| Dashboard | A table of every drone, paged in the browser, loaded from the API in pages | Server-side aggregation and search; the browser never holds 10,000 rows |

The schema carries over unchanged, and so do the contracts: every message has a version number (`"v": 1`), so drones, servers and dashboards can be upgraded one at a time.

## Components

Each component folder has a README with its job, design doc, commands, settings, tests, coverage and how it differs from the design:

- [kernel/](kernel/README.md): the C kernel header and the `mockgen` mock kernel that writes 128-byte log records to a Unix socket.
- [agent/](agent/README.md): the Go edge agent on each drone: decoder, priority rings, batching shipper, command poller.
- [simulator/](simulator/README.md): the fleet of 1,000 virtual drones, their flight model, scenarios, chaos layer and control API.
- [internal/](internal/README.md): the central server's packages (ingest, shards, alerts, commands, WebSocket, REST, storage, seed) and the shared ones.
- [cmd/](cmd/README.md): the two entry points, the server and the simulator.
- [web/](web/README.md): the Next.js dashboard: Fleet Dashboard, live log view and Drone Inspector.
- [deploy/](deploy/README.md): Docker Compose, the shared settings, alert rules and Dockerfiles.
- [tests/](tests/README.md): end-to-end drills, the load test and the mock-kernel process tests.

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

Outside Docker every setting keeps its default from the code unless you export it; [Configuration](#configuration) lists them all.

## Work on the mock kernel

The C mock kernel in `kernel/` stands in for a drone's kernel: `kernel_log.h` defines the 128-byte record, and `mockgen` creates a Unix socket and writes records to the agent connected to it. If the socket closes, the agent logs a WARN line and reconnects with backoff (100 ms doubling to 5 s; `KERNEL_RECONNECT_MIN`, `KERNEL_RECONNECT_MAX`), and the simulator restarts a generator that exited.

```sh
make -C kernel                              # build kernel/build/<OS>/mockgen
make -C kernel test                         # its C tests
make -C kernel golden                       # regenerate the golden records in kernel/testdata
go generate ./agent/kernelabi               # regenerate the decoder's layout from kernel_log.h
kernel/build/$(uname -s)/mockgen [--rate <events/s>] [--seed <n>] <socket-path>
```

`--rate` is the average number of events per second (default 1) and `--seed` fixes the randomness, so a seed replays the same levels, messages and flows. `mockgen --golden <n> --seed <s> <file>` writes n records to a file without a socket and prints the JSON they must decode to; `kernel/testdata/records.bin` and `records.json` come from it. Single characters on stdin switch the mode: `n` normal, `e` a 5 s error episode (ERROR and CRITICAL only, in one flow), `s` a 10 s log storm (250 times the rate), `q` quit. Closing stdin leaves the mode as it is. To watch the messages, start the generator in one terminal and connect to its socket from another, then type `e` and Enter in the first for an error burst:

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
tests/       end-to-end drills (e2e), the load test (load) and the kernel header-change test (kernel)
scripts/     developer scripts (doctor, demo, e2e-only, coverage)
kernel/      C kernel header, mock log generator and their tests
coverage/    coverage floor (floor.txt); make coverage writes the report here
.github/     CI (every push) and nightly drill workflows
```
