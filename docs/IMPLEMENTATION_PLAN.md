# Implementation Plan — Drone Telemetry System

Dec 7, 2026

This plan turns the five design docs into epics and commit-sized tasks, ordered so that every task leaves a working, tested system. It starts with a local setup, reaches a first end-to-end flow early, and then adds one feature at a time.

## How to use this plan

Work through the tasks top to bottom. Each task is one commit that leaves the system building, tested and runnable.

**Source of truth.** The design docs define *what* to build; this plan defines the *order*. If they disagree, the design docs win. If a design doc is unclear, stop and ask instead of guessing.

- [01-high-level-design.md](design/01-high-level-design.md): contracts, identity and ordering rules, failure modes, deployment
- [02-edge-layer.md](design/02-edge-layer.md): kernel bridge, agent pipeline, simulator, scenarios
- [03-central-server.md](design/03-central-server.md): ingestion, shards, presence, alerts, commands, WebSocket, REST
- [04-data-layer.md](design/04-data-layer.md): schema, write and read paths, retention, seed data
- [05-web-dashboard.md](design/05-web-dashboard.md): Fleet Dashboard, live log view, Drone Inspector

**Rules for the implementing agent**

1. **One task, one commit.** Use Conventional Commits (`feat(agent): …`, `test(server): …`, `chore: …`). Each task suggests the subject line. Every commit message also needs a body: a short, high-level description of what the commit contains (not a file-by-file list). If the work relied on real assumptions, list them under an `Assumptions:` heading at the end of the body. An assumption is something taken as true without proof, or the reasoning behind choosing one path over another, for example "Compose v2 is enough, because no v3-only feature is used". It is not a list of decisions already agreed in discussion. Leave the heading out when there are none.
2. **Keep `main` green.** Before every commit, `make lint test` passes. Tasks tagged **\[E2E\]** also need `make up` and the task's demo check to work.
3. **Tests in the same commit** as the code they cover, of every kind that applies (see Testing strategy). No "tests later" commits.
4. **Tick the checkbox** in the same commit that completes the task; git history links each tick to its commit.
5. **Finish an epic before starting the next.** Each epic ends with an "Epic done when" check; run it before moving on.
6. **No hard-coded limits.** Every number the design docs call a setting (sizes, timeouts, intervals) is an environment variable with the documented default.
7. **Setup changes go in the README immediately.** Any task that changes how to build, run or test the project updates the README in the same commit.
8. **Every drill joins `make e2e`.** A task tagged \[E2E\] adds its script or browser test to the `make e2e` target, so one command runs them all.

**Definition of done for every task**

- The code builds, `make lint test` passes, and the race detector is on for Go tests.
- The behaviour in "Done when" can be shown with a test or a short manual check.
- No secrets, generated binaries or `node_modules` are committed.
- New and changed code is covered by tests of every kind that applies, and `make coverage` stays at or above the floor in `coverage/floor.txt`.

**Assumptions**

- Development happens on macOS with Homebrew. E0.1 has notes for Linux and Windows (WSL2).
- No `kernel_log.h` or mock generator is provided. The team confirmed on Dec 8 that we define both from the fields in the brief's section 2A (`timestamp`, `log_level`, `error_code`, `flow_id`, `message`) and document the struct layout and framing in the README (E14.2). The kernel boundary stays easy to change because the decoder layout is generated from the header (E2.4) and everything after the decoder works on Go structs, not raw bytes.
- The team's priorities (Dec 8): first the end-to-end slice with backpressure, then resilience and state integrity, then one-command reproducibility with realistic seed data and automated tests. Visual polish and scale beyond 1,000 drones are lower priority: the UI is built on a standard component kit for a clean, modern look within a fixed time budget (E6.0, E12.6), and 10,000+ drones is covered in the README (E14.4).

**Repository layout** (created in E0.3; as built)

```text
kernel/      C: kernel_log.h, mockgen (gen.c, mockgen.c), Makefile, C tests, golden records
agent/       Go: decoder, rings, shipper, command poller; kernelabi/ (layout generated from kernel_log.h)
simulator/   Go: fleet, drones, scenarios, chaos layer, control API; model/ (flight model), kernelgen/ (Go emitter)
cmd/         Go: entry points (server, simulator) and their in-process and process tests
internal/    Go: the central server (ingest, shard, fleet, alerts, commands, stream, api, store, seed, obs), shared packages (contract, clock, config) and testutil
web/         Next.js dashboard: app/, components/, lib/, component tests, e2e/ (Playwright)
deploy/      docker-compose.yml, .env, alerts.yaml, docker/ (one Dockerfile per image)
tests/       e2e/ (drills), load/ (load test and RESULTS.md), kernel/ (mockgen and header-change tests)
docs/        IMPLEMENTATION_PLAN.md, TESTING.md, design/ (the five design docs)
scripts/     doctor, demo, e2e-only, coverage merge and floor, parallel runner
coverage/    floor.txt; make coverage writes the merged report here
.github/     CI and nightly workflows
```

## Testing strategy

Every task ships its own tests. The table lists each kind of test, what it checks and how it runs; each task says which kinds it adds.

| Kind | What it checks | Tools | Runs with |
| --- | --- | --- | --- |
| Unit (Go) | Pure logic: decoder, rings, batcher, backoff, frame classification, alert and command state machines, configuration | `go test -race`, table tests, a fake clock | `make test`, every push |
| Unit (C) | Record layout, message templates and control channel of `mockgen` | Small C test runner with AddressSanitizer and UBSan, run in a Linux (gcc) container; `make test-unit` builds it natively, with UBSan only on macOS | `make test`, every push |
| Property and fuzz | Invariants under random input: ring drop accounting, shuffled and duplicated frames, decoder robustness | `pgregory.net/rapid`, Go fuzzing | `make test`; fuzzing for 30 s in CI |
| Component (web) | Hooks, `logBuffer`, `LiveSocket`, views and controls | Vitest, Testing Library, MSW, a fake socket | `make test`, every push |
| Integration | Batch writer, partitions, rollup, seed, alert and command persistence, crash recovery | Testcontainers with PostgreSQL 16 | `make test`, every push |
| Contract | Agent–server JSON, REST responses against the OpenAPI spec, the generated kernel layout | Golden JSON, OpenAPI response validation, CI checks for stale generated files | `make test`, every push |
| End-to-end drills | Whole-stack behaviour: backpressure, presence, alerts, commands, flaky network, seed | Shell scripts and Go test clients against Docker Compose | `make e2e` (short versions); full length nightly |
| Browser | User journeys, memory during a log storm, accessibility, layout at three screen widths | Playwright, axe-core, screenshot comparison | `make e2e` |
| Load | 1,000 drones for 10 minutes: latency, memory, goroutines | `make load` and `/metrics` | Before release (E13.4) |

**Coverage.** `make coverage` merges Go (unit and integration, with `-coverpkg=./...`), C (`gcov`) and web (Vitest V8) coverage into one report. The aim is 100% of hand-written logic; generated code (`layout_gen.go`, `types.ts`) and `main` wiring are excluded. 100% is a goal, not a promise: CI enforces a floor in `coverage/floor.txt` that only goes up, and any gaps left at the end are listed with a reason in `docs/TESTING.md` (E13.6).

## Roadmap

The plan reaches a working end-to-end flow in E1, then deepens one layer at a time. Each epic is a "sprint" that ends with something you can demo.

&#91;embedded content: roadmap · 15 epics in 4 phases\]

Epics run top to bottom within a phase and left to right across phases. Each one depends only on the epics before it.

## E0 · Local environment and repository

**Story.** As the developer, I can clone the repository and run lint, tests and an (empty) stack with one command each.

- [x] **E0.1 Install the toolchain**

  macOS: install Xcode Command Line Tools (`xcode-select --install`, for `clang` and `make`) and Docker Desktop (or OrbStack). Then run `brew install git go node pnpm golangci-lint jq` and, optionally, `brew install libpq websocat` for `psql` and WebSocket debugging. Use the latest stable Go, the current Node.js LTS and Docker Compose v2.

  Linux: `build-essential`, Docker Engine with the Compose plugin, Go from go.dev, Node via `nvm`. Windows: do everything inside WSL2 (Ubuntu), with Docker Desktop's WSL integration on.

  *Done when:* `go version`, `node -v`, `pnpm -v`, `cc --version` and `docker compose version` all print versions. *Commit:* none (local setup).
- [x] **E0.2 Create the repository**

  Create a private GitHub repository. Add a `README.md` stub (title, one-line summary, "Setup" heading), `.gitignore` (Go, Node, C objects, `.env.local`), `.editorconfig`, and `scripts/doctor.sh`, which checks the tool versions from E0.1 and prints what is missing.

  *Done when:* `./scripts/doctor.sh` passes on your machine. *Commit:* `chore: initial repository with doctor script`
- [x] **E0.3 Lay out the monorepo**

  One Go module at the root (`go.mod`) with the `agent/`, `simulator/`, `cmd/` and `internal/` folders from the layout above (server packages live in `internal/`, as in the central-server design). Add `cmd/server/main.go` and `cmd/simulator/main.go`, each starting, logging "ready" with `log/slog`, and exiting cleanly on `SIGTERM`. Add `internal/contract/` for the JSON types shared by agent and server (empty for now).

  *Done when:* `go build ./...` and `go test ./...` pass. *Commit:* `chore: monorepo skeleton with server and simulator entry points`
- [x] **E0.4 Scaffold the web app**

  `pnpm create next-app web` with TypeScript, App Router, Tailwind and ESLint. Add Vitest with Testing Library and one smoke test for the home page.

  *Done when:* `pnpm --dir web lint && pnpm --dir web test && pnpm --dir web build` passes. *Commit:* `chore(web): scaffold Next.js app with Vitest`
- [x] **E0.5 Add the Makefile and linters**

  Targets: `doctor`, `lint` (golangci-lint, `go vet`, web ESLint), `test` (`go test -race ./...` including the Testcontainers integration tests, plus the C and web tests; needs Docker running), `test-unit` (the same without the Docker-based tests, for a fast loop; it builds the C tests natively, with UBSan only on macOS because Apple clang's AddressSanitizer hangs on macOS 27), `up`, `down`, `logs`, `reset` (down and delete volumes), and placeholders for `coverage` (E0.8), `e2e` and `load`. Commit a `.golangci.yml` with a sensible default set.

  *Done when:* `make lint test` passes. *Commit:* `chore: Makefile with lint and test targets`
- [x] **E0.6 Compose with PostgreSQL**

  `deploy/docker-compose.yml` with a `postgres:16` service, a named volume and a `pg_isready` health check. Add `deploy/.env` with the shared defaults: start with `DRONE_COUNT=10` (E5.8 raises it to 1,000) and take the rest from the high-level design's settings table. `make up` runs `docker compose --env-file deploy/.env up --build -d`. When an untracked `deploy/.env.local` exists, `make up` passes it as a second `--env-file`, for per-machine overrides such as `C_KERNEL_DRONES` (E3.4).

  *Done when:* `make up` brings PostgreSQL up healthy, and `make reset` removes it with its data. *Commit:* `chore(deploy): compose file with PostgreSQL`
- [x] **E0.7 Continuous integration**

  GitHub Actions workflow on every push: set up Go and Node, run `make lint test`, and build the Docker images (no push).

  *Done when:* the workflow is green on `main`. *Commit:* `ci: lint, test and image build on push`
- [x] **E0.8 Test harness and coverage reporting**

  Set up every kind of test from the Testing strategy before there is code to test. Go: `internal/testutil` with a fake clock, a Testcontainers PostgreSQL helper (one container per package), a WebSocket test client and golden-file helpers; add `pgregory.net/rapid` for property tests. C: a small test runner in `kernel/tests`, built with AddressSanitizer and UBSan, and with `gcov` for coverage. Web: MSW for API mocks, a fake `LiveSocket`, `vitest-axe`, and Vitest coverage with the V8 provider. Install Playwright with a config that runs against `make up`. `make coverage` merges the Go (`-coverpkg=./...`), C and web reports into `coverage/index.html` plus a one-line total. CI uploads the report and fails if the total drops below `coverage/floor.txt`, which only ever goes up. Start `docs/TESTING.md` with how to run each kind of test.

  *Done when:* `make coverage` produces the merged report, and a deliberate drop below the floor fails CI. *Commit:* `test: shared test harness and coverage reporting`

**Epic done when:** a fresh clone passes `./scripts/doctor.sh`, `make lint test` and `make up`, and CI is green.

## E1 · Walking skeleton: one drone, kernel log to browser

**Story.** As a reviewer, I run `make up`, open the dashboard and see log lines from one simulated drone's kernel arrive within seconds. Every layer exists in its simplest form; later epics deepen each one without changing the shape.

- [x] **E1.1 Shared contract types**

  In `internal/contract/`: `Batch` (with `v`, `drone_id`, `boot_id`, `batch_seq`, `logs`, `telemetry`), `LogEntry` and `TelemetryFrame`, using the field names from the high-level design (`timestamp`, `location: {lat, lon}`). Unit test: the high-level design's example batch round-trips through JSON unchanged.

  *Done when:* tests pass. *Commit:* `feat(contract): v1 batch, log and telemetry types`
- [x] **E1.2 Kernel header and minimal generator**

  `kernel/kernel_log.h` with the fixed 128-byte layout and `_Static_assert`. `kernel/mockgen.c` connects to the Unix socket path given as its first argument and writes one INFO record every 200 ms. `kernel/Makefile` builds it with `-Wall -Werror`.

  *Done when:* `make -C kernel` builds cleanly. *Commit:* `feat(kernel): kernel_log.h and minimal mock generator`
- [x] **E1.3 Agent v0**

  `agent/` listens on the socket, decodes records with `encoding/binary`, adds `drone_id`, and POSTs each log as a one-item JSON batch to `SERVER_URL`. It also sends a telemetry frame with fixed values every second. No batching, gzip or retries yet.

  *Done when:* a unit test decodes a record written by a tiny C test helper. *Commit:* `feat(agent): v0 socket reader and HTTP sender`
- [x] **E1.4 Server v0**

  `POST /v1/ingest` accepts plain JSON, keeps the last 500 logs and each drone's latest frame in memory, and broadcasts every item to all clients on `GET /ws` (no filters yet). Add `/healthz`.

  *Done when:* an `httptest` test posts a batch and a WebSocket test client receives it. *Commit:* `feat(server): v0 ingest endpoint and broadcast WebSocket`
- [x] **E1.5 Simulator v0**

  `cmd/simulator` runs one drone, `drn-0001`. It starts `mockgen` as a child process on that drone's socket and runs the agent. If the child exits, it is restarted. The simulator starts the generator from `KERNEL_GEN_CMD`, a command template with a `{socket}` placeholder, defaulting to our `mockgen`.

  *Done when:* running the server and simulator locally shows logs arriving in the server's output. *Commit:* `feat(simulator): v0 single drone with C generator`
- [x] **E1.6 Web v0**

  The home page connects to `/ws` and shows the last 200 log lines and a card with the latest telemetry values. It is deliberately plain; the real views come in E6 and E7.

  *Done when:* a component test renders lines from a mocked socket. *Commit:* `feat(web): v0 live log list`
- [x] **E1.7 Containerise the whole stack \[E2E\]**

  Multi-stage Dockerfiles: the server; the simulator, with `mockgen` compiled in a build stage; and the web app as a standalone build. Add health checks and `depends_on: condition: service_healthy`. Add `tests/e2e/smoke.sh`, which runs `make up`, checks `/healthz` and waits until a WebSocket client receives a log line, with a 30 s limit. `make e2e` runs it; every later drill joins the same target. Add a first Playwright test that opens the dashboard and sees a log line arrive.

  *Done when:* `make reset && make up && make e2e` passes. *Commit:* `feat(deploy): containerise all services with smoke test`

**Epic done when:** one command starts four containers, and kernel log lines from `drn-0001` appear at `http://localhost:3000`.

## E2 · Kernel bridge: C header, mock generator, Go decoder

**Story.** As a reviewer, I can see that binary C structs are decoded into Go correctly and safely, and that a misbehaving generator never breaks the agent.

- [x] **E2.1 Complete the mock generator**

  Add a realistic level mix (mostly DEBUG/INFO, some WARN, rare ERROR/CRITICAL), message templates, `error_code` and `flow_id` values, and a rate flag. Add the stdin control channel: `n` normal, `e` error episode, `s` log storm (×250 for 10 s), `q` quit. Seed the generator's randomness from a flag. C unit tests in `kernel/tests` cover the templates, the level mix and the control channel. The control channel is our own extra: nothing after the decoder may depend on it, because a different generator might not have it.

  *Done when:* piping `e` into a running generator produces an ERROR/CRITICAL burst. *Commit:* `feat(kernel): level mix, templates and stdin control modes`
- [x] **E2.2 Golden records**

  `mockgen --golden <n> --seed <s>` writes deterministic records to a file. Commit `kernel/testdata/records.bin` together with the expected decoded JSON.

  *Done when:* regenerating the file with the same seed gives identical bytes. *Commit:* `test(kernel): golden record fixtures`
- [x] **E2.3 Production decoder**

  Read records with `io.ReadFull` into a reused buffer and decode little-endian using only the layout constants generated from the header in E2.4 (hand-written until then). Trim `message` at the first NUL and replace invalid UTF-8. Map unknown levels to `UNKNOWN` and count them. Take events from a `sync.Pool`.

  *Done when:* the golden test passes, and a benchmark shows 0 allocations per record. *Commit:* `feat(agent): production kernel record decoder`
- [x] **E2.4 Layout generated from the header**

  `go generate` runs a small cgo program that includes the selected `kernel_log.h`. It writes the record size, every field's offset and size, the message length and the level enum values into `agent/kernelabi/layout_gen.go`. The decoder, and later the Go emitter (E3.4), use only these constants, so a different header needs no hand edits. A cgo test also checks the generated file against the header.

  *Done when:* changing a field in the header and rerunning `go generate` updates the decoder with no code change, and CI fails if the committed file is out of date. *Commit:* `feat(agent): generate kernel layout from kernel_log.h`
- [x] **E2.5 Fuzz the decoder**

  Add a `go test -fuzz` target seeded with the golden records. CI runs it for 30 s.

  *Done when:* the fuzz run finds no panics. *Commit:* `test(agent): fuzz kernel decoder`
- [x] **E2.6 Reader reconnects \[E2E\]**

  When the socket closes, the reader logs a WARN agent event and reconnects with backoff from 100 ms doubling to 5 s. The simulator restarts a dead generator.

  *Done when:* killing `mockgen` inside the running stack shows a WARN line in the browser, and logs resume within 5 s. *Commit:* `feat(agent): reconnecting kernel reader`

**Epic done when:** golden, layout and fuzz tests pass in CI, and the stack survives the generator being killed.

## E3 · Drone model and fleet simulator

**Story.** As a reviewer, I see a fleet of drones flying plausible routes, with battery, temperature, signal and status that change over time, each from its own deterministic model.

- [x] **E3.1 Drone model**

  In `simulator/model`: the state machine IDLE → FLYING → RETURNING → CHARGING → IDLE, a waypoint route within \~5 km of a home base, battery drain and charge, motor temperature that lags throttle, and signal that falls with distance. Seed everything from the `drone_id` and `SIM_SEED`. A nominal drone turns home by itself below 30% battery.

  *Done when:* a test simulates 2 hours of a nominal drone and battery never drops below 20%; the same seed gives the same trace. *Commit:* `feat(simulator): deterministic drone model`
- [x] **E3.2 Telemetry from the model**

  Each tick at `TELEMETRY_INTERVAL` emits a full `TelemetryFrame` (with `location`, `battery_pct`, `signal_dbm`, `motor_temp_c`, `status`), replacing the fixed values from E1.3. State changes are also written as agent-source logs.

  *Done when:* the browser's telemetry card shows values changing every second. *Commit:* `feat(simulator): telemetry and state-change logs from the model`
- [x] **E3.3 Fleet of N drones**

  `DRONE_COUNT` and `DRONE_ID_OFFSET` start that many drones, each its own goroutine group. Starts are staggered over the first interval so the fleet doesn't send in lockstep. All drones share one `http.Client` whose transport allows two idle connections per drone. Keep `DRONE_COUNT=10` in `deploy/.env` until E5.8.

  *Done when:* a test starts 100 drones in-process and sees 100 distinct `drone_id`s. *Commit:* `feat(simulator): run a fleet of N drones`
- [x] **E3.4 Go kernel source and C\_KERNEL\_DRONES**

  Using the generated layout from E2.4, a Go emitter writes byte-identical `kernel_log` records into an in-memory pipe that feeds the same decoder. `C_KERNEL_DRONES` sets how many drones run the real C generator. The default is `all`, so every drone's logs travel C generator → socket → Go agent, the path the team named. A number such as `5` in the untracked `deploy/.env.local` gives the remaining drones the Go emitter, for lighter runs on a laptop; tests that start many drones in-process use the emitter too. The simulator's Compose service gets `init: true` (so exited generators are cleaned up), a raised open-file limit (`ulimits: nofile`) and staggered generator start-up.

  *Done when:* a test shows the Go emitter's bytes decode exactly like the golden C records, and a unit test covers `all`, numbers and invalid values. *Commit:* `feat(simulator): Go kernel source and C_KERNEL_DRONES`
- [x] **E3.5 Control API v1**

  On `CONTROL_ADDR` (`:9090`): `GET /control/drones` lists each drone's state and counters; `POST /control/drones/{id}/kill` and `/revive` stop and restart a drone, and a revived drone gets a new `boot_id`. Scenario switching is added in E8 and E11.

  *Done when:* killing a drone stops its traffic and reviving it resumes with a new `boot_id`. *Commit:* `feat(simulator): control API for listing, kill and revive`

**Epic done when:** `make up` runs 10 drones whose telemetry visibly changes in the browser, and the control API can kill and revive them.

## E4 · Reliable edge shipping: rings, batching, retries

**Story.** As a reviewer, I can stop the server or flood a drone with logs, and I see that the agent keeps every ERROR and CRITICAL line, drops only low-priority logs, and catches up afterwards.

- [x] **E4.1 Enrichment and numbering**

  The agent picks a `boot_id` at start and numbers logs and telemetry with separate `seq` counters. It enriches each log with `drone_id`, `location` (from the model), `firmware_ver` and `source`.

  *Done when:* a test shows `seq` strictly increasing per stream and a new `boot_id` after a restart. *Commit:* `feat(agent): enrichment, boot_id and sequence numbers`
- [x] **E4.2 Priority rings**

  Three fixed rings per drone, each behind a mutex: high (ERROR/CRITICAL/UNKNOWN, 50,000), low (DEBUG/INFO/WARN, 10,000) and telemetry (600). The low ring refuses DEBUG above 80% full; full rings overwrite their oldest entry; every drop is counted per level. Reading is peek-then-commit.

  *Done when:* property tests show no ERROR/CRITICAL is dropped while there is room and the drop counts add up; `go test -race` is clean. *Commit:* `feat(agent): priority ring buffers with drop accounting`
- [x] **E4.3 Batcher**

  Flush at 500 items, 256 KB or 1 s, whichever comes first, filled high-priority first, then telemetry, then low. Each batch gets a `batch_seq` and the `dropped` counters; frames carry `logs_dropped`.

  *Done when:* tests cover each flush trigger and the fill order. *Commit:* `feat(agent): batcher with priority fill order`
- [x] **E4.4 Gzip on both sides**

  The agent gzips batches with pooled writers at `BestSpeed`. The server accepts `Content-Encoding: gzip`, rejects bodies over 1 MB compressed (`413`) and stops decompressing past 16 MB.

  *Done when:* a gzip-bomb test is rejected without memory growth. *Commit:* `feat: gzip batches with server-side size limits`
- [x] **E4.5 Retries and backoff**

  One request in flight per drone, 10 s timeout, exponential backoff with full jitter (250 ms up to 30 s), and `Retry-After` honoured. Items are committed only on `2xx`. A malformed-batch `4xx` is dropped and logged as CRITICAL. A retry resends identical bytes and `batch_seq`.

  *Done when:* `httptest` tests cover `202`, `429` with `Retry-After`, `503`, timeouts and `400`. *Commit:* `feat(agent): retries with backoff and jitter`
- [x] **E4.6 Log storm and outage drill \[E2E\]**

  Add `POST /control/drones/{id}/burst`, which sends `s` to the C generator or switches the Go source to storm mode. Add `tests/e2e/backpressure.sh`: storm one drone (by default every drone runs the C generator, so this covers the C → agent path under burst) and check that DEBUG drops are counted while every ERROR arrives; stop the server for 60 s, start it again, and check the backlog arrives.

  *Done when:* the script passes. *Commit:* `test(e2e): log storm and server outage drill`

**Epic done when:** the backpressure drill passes and memory stays flat during a 60 s server outage.

## E5 · Durable ingestion: database, ingest API, shards, dedup

**Story.** As a reviewer, I can send the server duplicated, reordered and restarted streams from 1,000 drones, and the database ends up with exactly one copy of each item and a correct latest state per drone.

- [x] **E5.1 Schema and migrations**

  Plain SQL migrations under `internal/store/migrations`, applied at startup with `golang-migrate`. They contain the [data layer design's schema](design/04-data-layer.md#schema): tables, `point` locations, the GiST index, unique keys, partial indexes, and hourly partitioning for `telemetry` and `logs`.

  *Done when:* a Testcontainers test migrates an empty database up and back down. *Commit:* `feat(store): schema migrations`
- [x] **E5.2 Batch writer**

  `pgx` pool (20 connections). Telemetry and log rows are written every 200 ms or 5,000 rows: `COPY` into an unlogged staging table, then `INSERT … SELECT … ON CONFLICT DO NOTHING` in one transaction. The queue is bounded; under pressure INFO rows are shed first and counted. DEBUG is never stored.

  *Done when:* an integration test writes the same batch twice and finds one copy of each row. *Commit:* `feat(store): batched idempotent writer`
- [x] **E5.3 Partition upkeep**

  A goroutine every 5 minutes creates the next 3 hourly partitions and drops those older than `TELEMETRY_RETENTION` (6 h) and `LOG_RETENTION` (2 h).

  *Done when:* a test with a fake clock sees partitions created and dropped on schedule. *Commit:* `feat(store): hourly partition upkeep and retention`
- [x] **E5.4 Ingest API v1**

  Full validation (`v`, `drone_id`, `seq`, levels, value ranges including `location.lat`/`location.lon`). The answers: `400` for a bad envelope, invalid items dropped and counted, `413` for oversize, `429` + `Retry-After: 1` when the shard inbox is full, `503` while shutting down or when database writes are backed up, and `202` otherwise.

  *Done when:* a table-driven test covers each status. *Commit:* `feat(ingest): validation and status codes`
- [x] **E5.5 Shard workers**

  `SHARD_COUNT` workers (default 32), picked by `fnv32a(drone_id)`, each owning its drones' state and reading a bounded inbox (256 batches). They do batch dedup on `(boot_id, batch_seq)`, item dedup with an LRU of 2,048 keys, and frame classification (Duplicate / HistoryOnly / CurrentButStale / Current, plus `oldBoots`). Each publishes an immutable `DroneView` through an `atomic.Pointer`.

  *Done when:* unit tests cover each classification, including a reboot and a late frame from an old boot. *Commit:* `feat(shard): single-owner workers with dedup and ordering`
- [x] **E5.6 Shuffle property test**

  Generate a frame sequence; shuffle it, duplicate part of it and split it across a reboot. Check that the final drone state and the stored rows equal those from clean, in-order delivery. Run 1,000 random cases.

  *Done when:* the test passes under `-race`. *Commit:* `test(shard): shuffle and duplicate property test`
- [x] **E5.7 Drone rows and shutdown**

  Create a drone's row on first sight. Write its latest frame and `location` at most every 5 s. On `SIGTERM`: answer `503`, drain the inboxes, flush the writer and close WebSockets with code 1001, all within 10 s.

  *Done when:* a test sends `SIGTERM` mid-load and finds no accepted batch lost. *Commit:* `feat(server): drone rows and graceful shutdown`
- [x] **E5.8 Scale to 1,000 drones \[E2E\]**

  Set `DRONE_COUNT=1000` in `deploy/.env`. Add `tests/e2e/ingest.sh`, which waits until the database holds telemetry from 1,000 distinct drones and checks that no key appears twice. With every drone on the C generator, record the simulator's memory, CPU and process count in `tests/load/RESULTS.md`. If 1,000 generator processes are too heavy for a laptop, switch to the [edge layer design's one-process alternative](design/02-edge-layer.md#process-model) rather than lowering the default.

  *Done when:* the script passes on a laptop. *Commit:* `feat(deploy): run the full 1,000-drone fleet`

**Epic done when:** 1,000 drones write to PostgreSQL with no duplicates, the shuffle test passes, and a graceful server restart loses no accepted data.

## E6 · Live fleet view: presence, broker, Fleet Dashboard

**Story.** As an operator, I open the Fleet Dashboard and see live counts and a filterable list of 1,000 drones. A drone that goes silent turns Offline by itself, and comes back Online when it reports again.

- [x] **E6.0 UI foundation and app shell**

  Add shadcn/ui (Tailwind with Radix components), `lucide-react` icons and the Geist font. Define design tokens as CSS variables, including the four status colours (Nominal, Warning, Critical, Offline), with a dark theme by default and a light toggle. Build the app shell: a top bar with the product name, drone ID search, the `ConnectionBadge` (today's `LiveBadge`) and the theme toggle. Layouts are responsive from the start, from phone to desktop widths. Use `sonner` for toasts. Stick to standard kit components: no custom chart library or elaborate CSS.

  *Done when:* component tests cover the shell and the theme toggle, and an axe check finds no accessibility violations. *Commit:* `feat(web): UI foundation, design tokens and app shell`
- [x] **E6.1 Presence**

  Each shard sweeps its drones every 1 s and marks a drone Offline after `OFFLINE_AFTER` (10 s) of silence, judged by server receive time. Any accepted batch makes it Online. Every flip is stored and published. At server start, drones load as `UNKNOWN` from the database.

  *Done when:* tests with a fake clock cover Offline, Online-from-backlog and restart-to-UNKNOWN. *Commit:* `feat(shard): presence sweeper and offline detection`
- [x] **E6.2 WebSocket broker v2**

  Replace the v0 broadcast with `github.com/coder/websocket`. Add the subscribe/unsubscribe protocol with filters, a per-connection `seq`, a 1,024-message buffer per client with non-blocking sends, a ping every 15 s with a close after two misses, and `resync` for state streams when a client falls behind.

  *Done when:* tests show a client that never reads gets `resync` while a fast client on the same stream receives everything. *Commit:* `feat(stream): subscription broker with per-client buffers`
- [x] **E6.3 Fleet stream**

  Drone deltas (status, battery, open-alert count) coalesced every 250 ms to the newest change per drone, plus a `summary` message with the counts every 1 s.

  *Done when:* a test sends 1,000 changes in 250 ms and sees at most one delta per drone. *Commit:* `feat(stream): coalesced fleet deltas and summary`
- [x] **E6.4 Dashboard REST v1**

  `GET /api/fleet/summary`, `GET /api/drones` (with `status`, `q`, `has_alert`, `bbox`, cursor pagination), `GET /api/drones/{id}`, and errors as `application/problem+json`. Handler tests validate every response against the OpenAPI spec, published at `/api/openapi.json`. `bbox` reads `drones.location` through the GiST index.

  *Done when:* handler tests cover each filter, including an area search. *Commit:* `feat(api): fleet and drone endpoints with OpenAPI spec`
- [x] **E6.5 Web data layer**

  TanStack Query for REST; `openapi-typescript` generates `types.ts` at build time. Add `LiveSocket` with `useLiveStream`: reconnect with backoff (0.5 s to 10 s), re-subscribe, refetch on a `seq` gap or `resync`, reference-counted subscriptions, and a `ConnectionBadge` (today's `LiveBadge`). Views use snapshot-then-stream with version checks.

  *Done when:* tests cover reconnect, gap refetch, a late snapshot not overwriting a newer event, and older state events still queued behind a `resync` (the broker sends it ahead of the queue) not overwriting the reloaded snapshot. *Commit:* `feat(web): typed REST client and LiveSocket`
- [x] **E6.6 Fleet Dashboard: tiles and drone list**

  `SummaryTiles` (Total, Online, Offline, Active alerts). A virtualised `DroneTable` with status pill, battery bar, temperature and last seen; status chips, ID search and a "has alert" filter, all kept in the URL; deltas applied once per animation frame. A row click opens `/drones/[id]` (a placeholder until E10).

  The Fleet Dashboard replaces the v0 home page and its every-drone telemetry card, so the broker now enforces one drone per `telemetry` subscription: a subscribe without `filter.drone_id` gets an error on the socket (closed with 1008 and the reason, like other unusable messages). The browser test of `drn-0001`'s 1 s rhythm opens its own socket and subscribes with `drone_id`.

  *Done when:* component tests pass, 1,000 rows scroll smoothly, and a test shows a `telemetry` subscribe without `drone_id` refused. *Commit:* `feat(web): Fleet Dashboard tiles and drone list`
- [x] **E6.7 Offline drill \[E2E\]**

  `tests/e2e/presence.sh` kills a drone through the control API and checks the API reports it Offline within 11 s, then revives it and checks it is Online.

  *Done when:* the script passes, and the same is visible in the browser. *Commit:* `test(e2e): offline and back online drill`

**Epic done when:** the Fleet Dashboard shows 1,000 live drones with correct counts, and killed drones go Offline and come back.

## E7 · Live log view

**Story.** As an operator, I tail logs from the whole fleet or one drone, filter by severity, source and device, and pause or scroll back. The page stays fast during a log storm.

- [x] **E7.1 Logs stream on the server**

  The `logs` stream filters on `drone_id`, minimum level and `source` before sending. Each subscription is capped at 200 lines per second; anything over is counted and reported as `skipped`. Lines older than `STALE_AFTER` carry `late: true`.

  *Done when:* tests cover each filter, the rate cap and `skipped` counts. *Commit:* `feat(stream): filtered, rate-capped logs stream`
- [x] **E7.2 Log backfill endpoint**

  `GET /api/logs?drone_id=&severity=&source=&before=&limit=` returns stored lines (INFO and up), newest first, using the indexes from the [data layer design](design/04-data-layer.md#read-paths-and-indexes).

  *Done when:* an integration test pages through results with `before`. *Commit:* `feat(api): log backfill endpoint`
- [x] **E7.3 Log view core**

  `logBuffer`: a 5,000-line ring held outside React. A `requestAnimationFrame` loop bumps one version number when the buffer changed. TanStack Virtual renders memoised 24 px rows, and a side panel shows all fields of a clicked line. Replace the v0 list from E1.6.

  *Done when:* a test feeds 50,000 lines and the DOM never holds more than about 60 rows, while the buffer never exceeds 5,000. *Commit:* `feat(web): virtualised live log view with ring buffer`
- [x] **E7.4 Log view controls**

  Pause/Resume with a second ring and a "N new lines" counter; auto-scroll at the bottom with a "Jump to latest" button; severity as a minimum level (All, Info, Warn, Critical); a source filter; and device search (a drone ID becomes a server filter, other text filters the buffer after 250 ms). A filter change resubscribes, clears the buffer and backfills 200 lines. Show `skipped` dividers and `late` tags. Pause the subscription while the tab is hidden.

  *Done when:* component tests cover each control. *Commit:* `feat(web): log view controls and filters`
- [x] **E7.5 Log storm and memory check in the browser \[E2E\]**

  A Playwright test opens the dashboard, triggers a burst through the control API and keeps the stream running for 5 minutes (2 in `make e2e`). It checks that the page stays responsive, `skipped` dividers appear, the DOM holds a bounded number of rows, and the JavaScript heap, measured after a forced garbage collection, returns to within 20% of its starting size. Record the measured numbers in `tests/e2e/README.md`.

  *Done when:* the test passes in `make e2e`. *Commit:* `test(e2e): log storm and memory check in the browser`

**Epic done when:** the live log view handles a storm with flat memory, and every filter and control works against the running stack.

## E8 · Alerts end to end

**Story.** As an operator, when a drone overheats, has a low battery or a weak signal, I see one alert for that problem. It keeps updating while the problem lasts; I can acknowledge it in one click; and it resolves by itself once the drone recovers.

- [x] **E8.1 Alert rules**

  Load and validate `deploy/alerts.yaml` (metric, breach, clear, optional `for`, severity) with the three rules from the server design. Expose them at `GET /api/alert-rules`.

  *Done when:* invalid rule files fail at startup with a clear message. *Commit:* `feat(alerts): rule configuration and endpoint`
- [x] **E8.2 Alert state machine**

  A pure package: open on breach (after `for`, if set), update the latest and peak values while breaching, acknowledge, and resolve at the clear threshold. It is driven only by `Current` frames.

  *Done when:* table tests cover every transition, hysteresis, stale frames and re-opening after a resolve. *Commit:* `feat(alerts): alert state machine`
- [x] **E8.3 Engine in the shards**

  Run the state machine in each shard worker. Persist with `INSERT … ON CONFLICT DO NOTHING` on `alerts_one_open` and guarded updates. Publish state changes immediately and value updates at most every 5 s per alert. Reload open alerts on restart.

  The shard also keeps each drone's open-alert count and worst open-alert severity (critical > warning > none) in its `DroneView`, and both go out in the fleet deltas and `GET /api/drones`. `GET /api/drones` sorts server-side by worst severity, then open-alert count (most first), then `drone_id`. Its cursor carries all three keys: it is a position in that order, so the drone it was taken from changing between pages neither skips nor repeats a drone. Another drone whose alerts change between pages can still cross the position; the dashboard corrects that by de-duplicating by `drone_id` (newer version wins), by the fleet deltas (a delta carries every field the list shows), and by reloading the list if its drone count and the summary's total differ for `NEXT_PUBLIC_FLEET_RECONCILE_MS`. The Fleet Dashboard sorts the same way. The fleet summary's `active_alerts` becomes `open_alerts` (Active and Acknowledged) and `unacknowledged_alerts` (Active), and the tile shows open alerts with "N unacknowledged" under it.

  *Done when:* an integration test feeds a breach across a server restart and finds a single alert; handler tests show the severity order, and that a cursor neither skips nor repeats a drone when the drone it was taken from changes severity between pages; and web tests show a drone missed by paging arriving whole with its delta, and the reload when the drone count and the summary's total disagree. *Commit:* `feat(shard): alert engine with persistence`
- [x] **E8.4 Alert API**

  `GET /api/alerts?status=` and `POST /api/alerts/{id}/ack`. Acknowledging goes through the drone's shard worker as a message; it answers `200` even if already acknowledged, and `409` if resolved.

  *Done when:* handler tests cover both answers. *Commit:* `feat(api): alert list and acknowledge`
- [x] **E8.5 Anomalous scenario**

  Every 2–4 min a breach episode: overheating to about 95 °C (climbing for 30 s, holding for 60 s, then cooling), a battery sag or a weak signal. Each episode also sends `e` to the drone's kernel source. Add scenario selection: the `--scenario` flag, `FLEET_MIX`, and `POST /control/drones/{id}/scenario`.

  *Done when:* a simulator test shows each episode crossing and then clearing its rule's thresholds. *Commit:* `feat(simulator): anomalous scenario and scenario control`
- [x] **E8.6 Alert feed in the dashboard**

  The `alerts` stream feeds an alert feed sorted by severity, then newest. Each card shows drone, rule, current and peak value and time open. Acknowledge is one click and optimistic, rolled back with a toast on failure. Resolved cards fade out after 5 s. Tiles and drone rows show alert counts.

  *Done when:* component tests cover acknowledge, rollback and fade-out. *Commit:* `feat(web): alert feed with one-click acknowledge`
- [x] **E8.7 Alert drill \[E2E\]**

  `tests/e2e/alerts.sh`: switch a drone to anomalous; check one Active alert whose breach count grows; acknowledge it; check it resolves after recovery. Reboot the drone during a breach and check there is still only one alert.

  *Done when:* the script passes. *Commit:* `test(e2e): alert lifecycle drill`

**Epic done when:** anomalous drones produce single, updating alerts that operators can acknowledge, and the alerts resolve by themselves.

## E9 · Commands end to end

**Story.** As an operator, I send Return to Base or Set Reporting Interval to a drone and watch it go from Pending to Delivered to Completed, or Failed or Timed Out, without the page ever waiting on the drone.

- [x] **E9.1 Command model and create API**

  A pure state-machine package for the five states. `POST /api/drones/{id}/commands` validates the type and parameters (interval 200–60,000 ms), honours `Idempotency-Key`, sets `expires_at = now + COMMAND_TIMEOUT` and answers `202`. Add `GET /api/commands/{id}` and `GET /api/drones/{id}/commands?limit=20`.

  *Done when:* tests cover validation and a repeated `Idempotency-Key`. *Commit:* `feat(commands): command model and create API`
- [x] **E9.2 Long-poll delivery**

  `GET /v1/agents/{id}/commands?wait=25s` returns the drone's unexpired `PENDING` commands, oldest first, or an empty list after 25 s. A new command wakes a waiting poll through a per-drone signal channel. Handing out a command does not change its state.

  *Done when:* a test shows a waiting poll returning within 100 ms of a new command. *Commit:* `feat(commands): long-poll delivery`
- [x] **E9.3 Reports and the timeout sweeper**

  `POST /v1/agents/{id}/commands/{cid}/result` with guarded updates: `received` moves Pending to Delivered; `completed` or `failed` is accepted from Pending or Delivered. A report that matches zero rows goes to `late_result` and is counted. A 1 s sweeper moves expired commands to Timed Out. Every transition is published on the `commands` stream.

  *Done when:* tests show a late result after Timed Out changes nothing. *Commit:* `feat(commands): reports, guarded transitions and sweeper`
- [x] **E9.4 Agent command poller**

  A long-poll loop per drone. A recent-ID set (1,000 IDs, 10 minutes) prevents running a command twice. Commands past `expires_at` are refused. Return to Base switches the model to RETURNING; Set Reporting Interval changes the ticker. The agent reports `received`, then `completed` or `failed`, retrying with backoff.

  *Done when:* a test delivers the same command three times and sees it run once with the same result three times. *Commit:* `feat(agent): command poller with dedup and expiry`
- [x] **E9.5 Second route for reports**

  An outbox of unconfirmed reports rides in every batch as `command_reports` until either route is confirmed. The ingest handler passes them to the command service, which applies the same guarded updates.

  *Done when:* a test drops every direct report post and the commands still reach their final states. *Commit:* `feat: command reports also travel in ingest batches`
- [x] **E9.6 Command panel**

  On `/drones/[id]` (still a simple page until E10): Return to Base and Set Reporting Interval with inline validation. A row appears at once as "Sending", then follows each state with timers and reasons. A UUID `Idempotency-Key` is reused on retry and for double clicks within 500 ms. Show a warning for Offline drones and the last 20 commands.

  *Done when:* component tests cover every state and the retry path. *Commit:* `feat(web): command panel with live status`
- [x] **E9.7 Command drill \[E2E\]**

  `tests/e2e/commands.sh`: Return to Base reaches Completed and the drone's telemetry shows RETURNING; Return to Base sent through the API to a drone that is CHARGING (picked from `GET /control/drones`, which lists each drone's `flight_status`, `battery_pct` and distance from home; when none is charging, which is so for about half an hour after a fleet starts, the drill makes one through the API by sending an idle drone, or the one nearest home, back to charge) reaches Failed with the reason "already charging at base", and the drone keeps charging; a command to a killed drone reaches Timed Out; and reviving the drone afterwards doesn't change that. The API refuses an out-of-range interval (400), so the agent's own range check, kept as defence in depth, is shown by an agent unit test: a Set Reporting Interval outside 200–60,000 ms reports failed with a reason and leaves the ticker as it was. Drills never write to the database directly.

  *Done when:* the script passes. *Commit:* `test(e2e): command lifecycle drill`

**Epic done when:** every command reaches exactly one final state, visible live in the browser, including under lost reports.

## E10 · Drone Inspector and history

**Story.** As an operator, I open one drone and see where it is and how it is doing now, how its metrics moved over the last minutes or hours, its alerts, its logs and its commands, all on one page.

- [x] **E10.1 Per-minute rollup**

  A job every 60 s recomputes the last 3 minutes of `telemetry_1m` (averages, minimums, maximums) with `ON CONFLICT DO UPDATE`, so late frames are folded in. Rollups older than `ROLLUP_RETENTION` (7 days) are deleted.

  *Done when:* an integration test with late frames gets the correct averages. *Commit:* `feat(store): per-minute telemetry rollup`
- [x] **E10.2 Telemetry history API**

  `GET /api/drones/{id}/telemetry?metric=&from=&to=&bucket=`, bucketed with `date_bin` to at most 500 points. Ranges up to 6 h read raw telemetry; longer ranges read `telemetry_1m`.

  *Done when:* tests cover both sources and the 500-point cap. *Commit:* `feat(api): bucketed telemetry history`
- [x] **E10.3 Per-drone telemetry stream**

  A `telemetry` stream that sends every accepted frame of one subscribed drone, late ones included, as the server design says. Each event carries `class: "current" | "stale" | "history"`, from the shard's classification; duplicates are never streamed. Today the shards publish only current and stale frames; publish history frames too, and make the v0 home page's telemetry card ignore `history` frames until the Inspector replaces it.

  *Done when:* a test subscribes to one drone and receives only that drone's frames, each with its class: a late frame arrives as `history`, a backlog frame as `stale`, and a duplicate not at all. *Commit:* `feat(stream): per-drone telemetry stream`
- [x] **E10.4 Inspector header, cards and alerts**

  A header with drone ID, status pill, last seen, firmware, current location and boot ID. Metric cards for battery, motor temperature, signal, flight status and location, each turning amber or red while its rule is breached. Cards and header update only from `current` and `stale` frames of the `telemetry` stream (E10.3); a `stale` value is shown dimmed, with its age. Below them, the drone's open alerts with Acknowledge.

  *Done when:* component tests cover a breached card, an Offline header, a dimmed stale value with its age, and a `history` frame that never changes a card. *Commit:* `feat(web): Drone Inspector header, cards and alerts`
- [x] **E10.5 Telemetry chart**

  Recharts, styled through shadcn/ui's chart components, with tabs for temperature, battery and signal, and ranges of 15 min, 1 h, 6 h and 24 h. Dashed lines mark each threshold from `/api/alert-rules`. For the 15 min and 1 h ranges, live frames of every class (`current`, `stale` and `history`) are inserted at their timestamp, deduplicated by `(boot_id, seq)`, so a late backlog fills gaps instead of being appended at the end. Offline periods show as gaps in the line.

  *Done when:* component tests cover the threshold lines, a gap, and an out-of-order frame landing in the right place. *Commit:* `feat(web): telemetry history chart`
- [x] **E10.6 Assemble the Inspector \[E2E\]**

  Lay out header, cards, alerts, chart, command panel (from E9.6) and the live log view locked to this drone. Handle unknown IDs with a not-found page.

  *Done when:* opening an anomalous drone in the running stack shows a climbing temperature line crossing the dashed threshold, and its alert next to it. *Commit:* `feat(web): complete Drone Inspector`

**Epic done when:** every element of View 2 in the brief works against the running stack, with history from both raw and rolled-up data.

## E11 · Resilience: flaky network, restarts, outages

**Story.** As a reviewer, I turn on the flaky-network scenario, restart drones, the server and the database, and the system never stores duplicates, never opens a second alert for the same problem, never crashes, and recovers by itself.

- [x] **E11.1 Chaos layer**

  A wrapper around the agent's HTTP client for flaky drones. It drops 20% of sends, sends 10% of batches twice, holds back 15% and sends them after the next batch, delays command collection by 0–40 s, and every 3–6 min goes silent for 20–40 s. Seeded by `SIM_SEED`. Selected by the flaky scenario.

  *Done when:* a test with a fixed seed reproduces the exact same sequence of faults. *Commit:* `feat(simulator): chaos layer for the flaky scenario`
- [x] **E11.2 Restart marker**

  When a drone's `boot_id` changes, the shard writes a WARN log with source `server`, both boot IDs and the "data buffered before the restart may be lost" message, keyed with `seq = -1`.

  *Done when:* reviving a drone shows the marker once in its log view, even if the server sees the new boot twice. *Commit:* `feat(shard): restart marker log`
- [x] **E11.3 Database outage handling**

  While PostgreSQL is down, live state keeps working in memory, `/readyz` reports degraded, and ingest answers `503` once write buffers fill. The dashboard shows a "Live data may be delayed" banner while health is degraded.

  *Done when:* stopping PostgreSQL for 30 s and starting it again needs no manual step, and the banner appears and clears. *Commit:* `feat: degrade gracefully during database outages`
- [x] **E11.4 Crash recovery**

  After `kill -9` on the server: drones reload as `UNKNOWN` and return Online, open alerts and pending commands are restored, and no alert is duplicated.

  *Done when:* an integration test crashes and restarts the server mid-run and checks those three outcomes. *Commit:* `test(server): crash recovery`
- [x] **E11.5 Flaky fleet drill \[E2E\]**

  `tests/e2e/flaky.sh`: run with `FLEET_MIX=nominal=85,anomalous=10,flaky=5` for 10 minutes (`make e2e` runs a 2-minute version with `FLAKY_MINUTES=2`; the nightly CI runs the full length). Then check: no duplicate keys in the database, at most one open alert per drone and rule, recorded Offline/Online flips for flaky drones, some Timed Out commands, and zero container restarts.

  *Done when:* the script passes twice in a row. *Commit:* `test(e2e): flaky fleet resilience drill`

**Epic done when:** the flaky drill passes, and drone, server and database restarts all recover without manual steps.

## E12 · Seed data, retention and demo readiness

**Story.** As a reviewer, the moment the stack is up I see Nominal, Warning and Offline drones, a filled alert feed, charts with 24 hours of history and a command history, without triggering anything myself.

- [x] **E12.1 Seed history generator**

  `internal/seed/gen` is a pure package that builds the whole seed in memory, with no database. It fast-forwards the drone model from E3.1 over the past 24 h for every drone, with the same `SIM_SEED` and timestamps counted back from start-up, so the history shows real flight and charging cycles. Some drones fly the anomalous scenario, giving about 200 breach episodes. The alert state machine from E8.2 runs over the generated frames to produce the Resolved alerts, so each one matches a spike in the history. The generator also produces: commands that fit the history (a Completed Return to Base is followed by RETURNING); the last 15 min of INFO-and-up logs for online drones; for the ten Offline drones (`drn-9001` … `drn-9010`), history and final logs (weakening signal, a few WARN lines) that stop about 90 min before start-up; and, for the three Warning drones (`drn-0007`, `drn-0013`, `drn-0021`), history that ends mid-breach with an Active `motor_overheat` and an Acknowledged `low_battery` alert. Its `telemetry_1m` rows fill all six extremes, the minimum and maximum of battery, temperature and signal (`battery_min`/`battery_max`, `temp_min`/`temp_max`, `signal_min`/`signal_max`), so the seeded 6 h and 24 h charts draw their min–max band.

  *Done when:* unit and property tests show that every Resolved alert has a matching breach, every seeded `telemetry_1m` row has all six extremes, Offline drones have no data after their last-seen time, every value is within the model's ranges, and the same seed gives identical output. *Commit:* `feat(seed): model-based seed history generator`
- [x] **E12.2 Seed writer**

  `internal/seed` writes the generated set once, when `drones` is empty, in one transaction using `COPY`: drone rows, 24 h of `telemetry_1m`, the last 15 min of raw `telemetry`, logs, alerts and commands. It logs how long seeding took.

  *Done when:* an integration test seeds an empty database twice and the second run changes nothing, and seeding the full fleet takes under 20 s on a laptop. *Commit:* `feat(seed): idempotent seed writer`
- [x] **E12.3 Live data continues the seeded history**

  At start-up the simulator fast-forwards the same model with the same seed, so each drone's first live frame continues its seeded history instead of jumping. `WARNING_AT_START` makes the listed drones start in the middle of an anomalous episode, so live data agrees with the seeded alerts.

  *Done when:* after `make up` the three seeded Active alerts keep updating rather than resolving at once, and a test finds no jump between each drone's last seeded frame and its first live frame beyond one tick's normal change. *Commit:* `feat(simulator): continue the seeded history live`
- [x] **E12.4 Event retention**

  A daily job deletes alerts and commands older than `EVENT_RETENTION` (30 days).

  *Done when:* a test with a fake clock removes only old rows. *Commit:* `feat(store): retention for alerts and commands`
- [x] **E12.5 Demo script \[E2E\]**

  `make demo` runs `make reset up`, waits for health, and prints the URLs plus copy-paste commands for a guided tour: storm a drone, make one flaky, kill and revive one, send a command. `tests/e2e/seed.sh` checks the dashboard API shows 1,010 drones, 10 Offline and 3 Active alerts within 5 s of the web app being healthy.

  *Done when:* both pass from a fresh clone, and `seed.sh` runs in `make e2e`. *Commit:* `feat: one-command demo with seed check`
- [x] **E12.6 UI polish pass**

  Time-boxed to one day; anything left over goes in the README's trade-offs. Add loading skeletons, empty states and error states from the [web dashboard design's table](design/05-web-dashboard.md#loading-error-and-reconnect-states), consistent toasts, visible keyboard focus, a favicon and page titles. Check the Fleet Dashboard and Drone Inspector at phone (375 px), tablet (768 px) and desktop (1,440 px) widths.

  *Done when:* Playwright screenshot tests at the three widths pass against mocked API data (with live values masked), and axe finds no violations on either page. *Commit:* `feat(web): polish pass with visual and accessibility tests`

**Epic done when:** a fresh clone plus `make demo` gives a fully populated dashboard with no manual steps.

## E13 · Observability, load and end-to-end testing

**Story.** As a reviewer, I can see the design targets measured instead of claimed: latency, memory, drops and duplicates, from metrics and repeatable tests.

- [x] **E13.1 Metrics**

  Prometheus metrics at `/metrics` with the full list from the server design (ingest, shards, writer, presence, alerts, commands, WebSocket), plus the agents' reported drop counts.

  *Done when:* every listed metric appears after a minute of traffic. *Commit:* `feat(obs): Prometheus metrics`
- [x] **E13.2 Health, logs and profiling**

  `/healthz` and `/readyz` (database, shards, writer lag) drive the Compose health checks. Logs are structured JSON from `log/slog`. `pprof` listens on `:6060`, which is not published outside Docker.

  *Done when:* `/readyz` turns degraded when PostgreSQL is stopped. *Commit:* `feat(obs): health checks, structured logs and pprof`
- [x] **E13.3 Browser end-to-end test**

  A Playwright test (set up in E0.8) against the Compose stack: the counts appear, an alert is acknowledged, and Return to Base reaches Completed. CI runs it on every push to `main`.

  *Done when:* it passes locally and in CI. *Commit:* `test(web): Playwright end-to-end smoke test`
- [x] **E13.4 Load test**

  `make load` runs 1,000 drones for 10 minutes while a WebSocket client measures frame-to-dashboard latency, and samples memory and goroutine counts from `/metrics`. Write the results to `tests/load/RESULTS.md`.

  *Done when:* p95 latency is under 2 s, and memory and goroutines are flat; otherwise fix and rerun. *Commit:* `test(load): 1,000-drone load test with results`
- [x] **E13.5 CI for the long drills**

  A nightly workflow runs the E2E drills (`backpressure`, `presence`, `alerts`, `commands`, `flaky`, `seed`), keeping the push pipeline fast; `make e2e` already runs the short versions locally.

  *Done when:* the nightly run is green. *Commit:* `ci: nightly end-to-end drills`
- [x] **E13.6 Close coverage gaps and document testing**

  Run `make coverage` and add tests for uncovered branches, starting with the core packages: agent rings and shipper, shard classification, alert and command state machines, stream broker, seed generator, `logBuffer` and `LiveSocket`. Raise `coverage/floor.txt` to the new total. Finish `docs/TESTING.md`: how to run each kind of test, what each drill proves, and any remaining gaps with the reason they are left.

  *Done when:* every core package is at 100% or its gaps are listed with a reason, and the floor is raised. *Commit:* `test: close coverage gaps and document testing`

**Epic done when:** the design targets in the high-level design are measured and met, and all drills run automatically.

## E14 · README and submission

**Story.** As a reviewer, I read one README that tells me how to run everything, why it is built this way, how it survives failures and how it would scale, then I run it and it matches.

- [x] **E14.1 Setup section**

  Prerequisites, `make demo`, the URLs (dashboard, API, control API), every `make` target for tests and drills, the environment variables with their defaults, and every kind of test with how to run it and where the coverage report is (details in `docs/TESTING.md`).

  *Done when:* someone following only the README gets a running demo. *Commit:* `docs: setup and testing instructions`
- [x] **E14.2 Architecture decisions**

  The architecture diagram and the protocol choices (HTTP + gzip JSON, long-poll for commands, WebSockets to the dashboard), the database design (tables, keys, partitions, rollup, `point` locations) and the concurrency strategy (shards, rings, broker). A kernel section, as the team asked: our `kernel_log.h` field table (offsets, sizes, types), little-endian byte order, the fixed 128-byte record with no length prefix (one record is one frame on the Unix socket), how `message` handles NUL padding and invalid UTF-8, the level enum, what happens on a short read or a reconnect, and what a different header or generator would touch: rerun `go generate` for a new header, and change `KERNEL_GEN_CMD` for a new generator.

  *Done when:* each choice states the alternative it was weighed against. *Commit:* `docs: architecture decisions`
- [x] **E14.3 Resilience strategy**

  How duplicates, out-of-order and stale data, disconnects, reconnects and restarts are handled; command timeouts, late results and the two routes for reports; and backpressure at every hop. Link each point to the test that proves it.

  *Done when:* every row of the high-level design's failure-modes table is covered. *Commit:* `docs: resilience strategy`
- [x] **E14.4 Containers, trade-offs and scaling**

  The Compose services and the single command, what was prioritised and what was left out (authentication, high availability, disk spooling on drones), and the path to 10,000+ drones. Include the load-test results from E13.4, and explain `C_KERNEL_DRONES` with the simulator's resource use when every drone runs the C generator (E5.8). Among the trade-offs, record the clock assumption (drone clocks are roughly right, and keep running across a reboot) and its guard: items more than `CLOCK_SKEW_MAX` ahead of the server or older than `TELEMETRY_RETENTION` are dropped and counted by reason, with a CRITICAL server log naming the reason at most once per drone per `CLOCK_SKEW_LOG_INTERVAL`, so a reset clock is a visible error rather than a silently frozen state.

  *Done when:* the brief's five README requirements each have a section. *Commit:* `docs: containers, trade-offs and scaling`
- [x] **E14.5 Component READMEs**

  A short README in each component folder (`kernel/`, `agent/`, `simulator/`, `cmd/`, `internal/`, `web/`, `deploy/`, `tests/`): what the component does, how to build, run and test it on its own, its settings, and links to the design doc sections and tests that cover it. Keep the root README as the entry point and link each component README from it.

  *Done when:* every component folder has a README, every link in them resolves, and the root README links to each one. *Commit:* `docs: add component READMEs`
- [x] **E14.6 Final check and release**

  On a clean machine or fresh clone: `make demo`, `make test`, `make e2e`. Walk through the requirement coverage table below and tick every row. Tag `v1.0` and send the repository link.

  *Done when:* every row is ticked and the tag is pushed. *Commit:* `chore: release v1.0`

**Epic done when:** the submission is sent.

## Requirement coverage

Every requirement in the assignment maps to the tasks that deliver it. Tick a row in E14.6 once you have seen it working in the final build.

**Edge agent (brief section 2A)**

- [x] Read binary kernel events (`timestamp`, `log_level`, `error_code`, `flow_id`, `message`) through a socket: E1.2, E2.1–E2.6
- [x] Enrich into JSON with `drone_id`, `location`, `firmware_ver`: E4.1
- [x] Ring-buffered queue that drops low-priority logs and keeps ERROR/CRITICAL under bursts: E4.2, E4.6
- [x] C header and mock kernel generator, defined by us and documented in the README: E1.2, E2.1, E2.4, E14.2

**Central server (brief section 2B)**

- [x] HTTP ingestion of concurrent, compressed batches from many agents: E4.4, E5.4, E5.5, E5.8
- [x] WebSocket pub/sub filtered by `drone_id`, severity and source: E6.2, E7.1

**Telemetry and idempotency (brief section 3)**

- [x] Telemetry with identity, logs, timestamp, location, battery, signal, motor temperature, status: E3.2
- [x] Duplicates and out-of-order frames cause no duplicate rows or conflicting state changes: E5.2, E5.5, E5.6
- [x] Configurable offline detection: E6.1
- [x] Seamless recovery after reconnects, without crashes: E6.1, E11.4, E11.5

**Alerting (brief section 3)**

- [x] Configurable limits for low battery, high motor temperature and weak signal: E8.1
- [x] One Active alert per problem, updated instead of duplicated: E8.2, E8.3
- [x] Operator acknowledgement: E8.4, E8.6
- [x] Auto-resolution when back in safe bounds: E8.2, E8.7

**Commands (brief section 3)**

- [x] Return to Base and Set Reporting Interval to a specific drone: E9.1, E9.4
- [x] Lifecycle Pending → Delivered → Completed / Failed / Timed Out: E9.3, E9.5, E9.7
- [x] Non-blocking UI that shows the eventual result: E9.6

**Simulator (brief section 4)**

- [x] Nominal flight: E3.1
- [x] Anomalous flight with breaches and recovery: E8.5
- [x] Flaky network (dropouts, reordering, delayed commands): E11.1
- [x] Configured by CLI flag, environment variable or control endpoint: E3.5, E8.5

**Web interface (brief section 5)**

- [x] Fleet metrics (active, offline, alert counts): E6.3, E6.6
- [x] Filterable drone list with status, battery and active alerts: E6.6, E8.6
- [x] Alert feed with single-click Acknowledge: E8.6
- [x] Live log view without lag or leaks; Pause/Resume, auto-scroll, severity filters, device search: E7.3–E7.5
- [x] Drone Inspector with location, battery and telemetry: E10.4
- [x] Historical chart of a telemetry metric: E10.1, E10.2, E10.5
- [x] Command panel with real-time status: E9.6

**Seed data and deliverables (brief section 6)**

- [x] Seeded Nominal, Warning and Offline drones, with telemetry history and alert logs: E12.1, E12.2, E12.3
- [x] Seed history is realistic and consistent (made by the drone model, alerts match breaches, live data continues it): E12.1, E12.3
- [x] README: setup and tests: E14.1
- [x] README: architecture decisions: E14.2
- [x] README: resilience strategy: E14.3
- [x] Containerised services started with one command: E0.6, E1.7, E12.5
- [x] README: trade-offs and scaling past 10,000 drones: E14.4

**Assessment focus**

- [x] Works with at least 1,000 drones: E5.8, E13.4
- [x] Non-blocking concurrency and backpressure at every hop: E4.2, E4.5, E5.5, E6.2
- [x] End-to-end completeness and reliability, proven by drills: E1.7, E4.6, E6.7, E8.7, E9.7, E11.5, E13.3
- [x] Every drone's logs travel C generator → Go agent by default: E3.4, E4.6
- [x] Automated tests of every kind for the core resilience logic, with a coverage report: E0.8, E5.6, E11.5, E13.6
- [x] Responsive, leak-free dashboard with a clean, modern look: E6.0, E7.5, E12.6
