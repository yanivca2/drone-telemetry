# Central server

`internal/` holds the central server's packages, and a few shared with the agent and simulator. The server's entry point and wiring is [../cmd/server](../cmd/server/main.go).

| Package | Used by | Job |
| --- | --- | --- |
| [ingest](ingest/) | server | `POST /v1/ingest`: body limits, gunzip, validation, the clock-skew window, routing to shards, applying batched command reports |
| [shard](shard/) | server | The workers that own drone state: dedup, ordering, presence, alerts, restart and clock-skew logs; publish views and events |
| [fleet](fleet/) | server | Pure drone-state rules: frame classification, dedup memory, drop totals, presence, immutable views |
| [alerts](alerts/) | server | Pure alert rules (`alerts.yaml`) and the alert state machine |
| [commands](commands/) | server | The command state machine, the agents' long-poll and result routes, the timeout sweeper |
| [stream](stream/) | server | The WebSocket broker: subscriptions, filters, per-client buffers, `skipped` and `resync`; the coalesced fleet feed |
| [api](api/) | server | The dashboard's REST endpoints and their OpenAPI spec ([api/openapi.json](api/openapi.json)) |
| [store](store/) | server | PostgreSQL: migrations, the batched writers, partitions, rollup, retention, reads |
| [seed](seed/) | server | Loads the demo seed into an empty database; serves `GET /v1/seed` |
| [obs](obs/) | server, simulator | Structured logs (`log/slog`), `/readyz` health checks, `pprof`; [obs/metrics](obs/metrics/) is the server's Prometheus collector |
| [seed/gen](seed/gen/) | server, simulator | Builds the seed set by fast-forwarding the simulator's drone model; the simulator reads its Warning drone defaults |
| [contract](contract/) | agent, server, simulator | The agent–server JSON: batches, logs, frames, command reports, IDs, timestamps, levels, and the server's validating decoder |
| [clock](clock/) | agent, server, simulator | A clock interface, so tests run on a fake clock |
| [config](config/) | server, simulator | Typed environment variables with defaults, collecting every bad value into one error |
| [testutil](testutil/) | tests only | A fake clock, golden files, helper processes; [pgtest](testutil/pgtest/) (a PostgreSQL per test, with Testcontainers), [wstest](testutil/wstest/) (a WebSocket test client) and [kerneltest](testutil/kerneltest/) (builds mockgen) |

## What it is

One Go process and the system's single source of truth. It turns repeated, out-of-order input from 1,000 drones into one consistent view of the fleet, its alerts and its commands. It stores that view in PostgreSQL and streams it to the dashboard ([../web](../web/README.md)). It sits between the agents ([../agent](../agent/README.md)), which send it batches and long-poll it for commands, and the database and dashboard.

## Design

- [03-central-server.md](../docs/design/03-central-server.md): ingestion, the concurrency model, idempotency and ordering, presence, the alert engine, the command service, the WebSocket broker, the REST API, configuration and metrics.
- [04-data-layer.md](../docs/design/04-data-layer.md): the schema, write and read paths, partitions, rollup, retention and seed data.
- [01-high-level-design.md](../docs/design/01-high-level-design.md): contracts between layers, identity and ordering, the backpressure chain and failure modes.

The root README's [Architecture decisions](../README.md#architecture-decisions) and [Resilience strategy](../README.md#resilience-strategy) summarise them as built.

## Build, run and test

```sh
make up                                           # the server with the rest of the stack (see the root README)
go test -race ./internal/... ./cmd/server         # unit tests, no Docker
go test -race -tags integration ./internal/... ./cmd/server   # with the PostgreSQL integration tests (Docker)
go run ./cmd/server                               # alone; needs PostgreSQL and ALERT_RULES_FILE
```

The root README's [Work on the Go code](../README.md#work-on-the-go-code) starts PostgreSQL alone and runs the server against it. With OrbStack, integration tests run by hand need `export DOCKER_HOST=$(docker context inspect --format '{{.Endpoints.docker.Host}}')`; `make` sets it itself.

## Configuration

Defaults are from [../cmd/server/main.go](../cmd/server/main.go). The ones marked * are not passed by Compose, so the stack runs with the default.

| Variable | Default | What it sets |
| --- | --- | --- |
| `DATABASE_URL` | `postgres://fleet:fleet@postgres:5432/fleet?sslmode=disable` | PostgreSQL connection string |
| `DB_MAX_CONNS` | `20` | Pool connections |
| `DB_FLUSH_INTERVAL` / `DB_FLUSH_ROWS` | `200ms` / `5000` | Writer flushes, whichever comes first; the drone and alert writers flush on the same interval |
| `DB_QUEUE_ROWS` | `50000` | Rows queued per table; past it INFO rows are shed, then ingest answers `503` |
| `DB_WRITE_LAG_MAX` | `10s` | Oldest held row's age before `/readyz` is degraded |
| `TELEMETRY_RETENTION` / `LOG_RETENTION` | `6h` / `2h` | Raw retention (hourly partitions) |
| `PARTITIONS_AHEAD` | `3` | Hourly partitions made ahead |
| `PARTITION_UPKEEP_INTERVAL` / `PARTITION_LOCK_TIMEOUT` | `5m` / `2s` | Upkeep interval (under `1h`), and its lock timeout |
| `ROLLUP_INTERVAL` / `ROLLUP_WINDOW` / `ROLLUP_RETENTION` | `1m` / `3m` / `168h` | Per-minute rollup: how often, how far back (at least interval + 1m), how long kept |
| `EVENT_RETENTION` / `EVENT_RETENTION_INTERVAL` | `720h` / `24h` | Resolved alerts and finished commands kept, and how often older ones are deleted |
| `SHARD_COUNT` / `SHARD_INBOX` | `32` / `256` | Shard workers, and batches each queues before `429` |
| `STALE_AFTER` | `30s` | Older frames skip alerts; older logs are marked late |
| `DEDUP_KEYS` | `2048` | Item keys remembered per stream per drone |
| `DRONE_ROW_INTERVAL` | `5s` | Latest frame and location written to the drone's row at most this often |
| `OFFLINE_AFTER` / `PRESENCE_SWEEP_INTERVAL` | `10s` / `1s` | Silence before Offline, and the sweep interval |
| `CLOCK_SKEW_MAX` / `CLOCK_SKEW_LOG_INTERVAL` | `5m` / `1h` | Timestamps further ahead are dropped (at most `PARTITIONS_AHEAD` − 1 hours); one CRITICAL log per drone per interval |
| `INGEST_MAX_BODY_BYTES` / `INGEST_MAX_DECOMPRESSED_BYTES` | `1MB` / `16MB` | Body limits |
| `INGEST_READ_TIMEOUT` * | `10s` | Time to read an ingest body |
| `HTTP_ADDR` * / `HTTP_IDLE_TIMEOUT` * | `:8080` / `60s` | Listen address and keep-alive timeout |
| `SHUTDOWN_TIMEOUT` | `10s` | Graceful-stop budget |
| `STARTUP_TIMEOUT` | `2m` | Start-up budget: the schema, partitions, seed and stored drones must load within it, or the server exits |
| `ALERT_RULES_FILE` / `ALERT_PUBLISH_INTERVAL` | `/config/alerts.yaml` / `5s` | Alert rules, and the least time between published updates of one open alert |
| `COMMAND_TIMEOUT` / `COMMAND_SWEEP_INTERVAL` | `30s` / `1s` | Command deadline, and the sweeper interval |
| `COMMAND_POLL_WAIT` / `COMMAND_POLL_MAX_WAIT` | `25s` / `1m` | Default and longest long-poll wait |
| `WS_CLIENT_BUFFER` / `WS_LOG_RATE` | `1024` / `200/s` | Messages per client before drops; log lines per subscription per second |
| `WS_PING_INTERVAL` / `WS_WRITE_TIMEOUT` / `WS_MAX_SUBSCRIPTIONS` | `15s` / `10s` / `64` | Ping and heartbeat interval, write timeout, subscriptions per socket |
| `WS_ALLOWED_ORIGINS` | `localhost:3000,127.0.0.1:3000` | Browser origins for the WebSocket and CORS |
| `FLEET_DELTA_INTERVAL` / `FLEET_SUMMARY_INTERVAL` | `250ms` / `1s` | Fleet stream coalescing, and summary interval |
| `API_PAGE_SIZE` / `API_DB_TIMEOUT` / `API_LOG_LIMIT_MAX` | `100` / `5s` / `1000` | Drones per page, a request's query time before `503`, and the most log lines per page |
| `HEALTH_CHECK_INTERVAL` | `2s` | `/readyz` ping interval, and the stall limit of a shard worker |
| `PPROF_ADDR` | `:6060` | Profiler address; empty turns it off |
| `SEED` | `true` | Load the demo seed into an empty database |
| `SIM_SEED`, `DRONE_COUNT`, `DRONE_ID_OFFSET`, `KERNEL_LOG_RATE`, `WARNING_AT_START` | `42`, `1000`, `0`, `1/s`, `drn-0007,drn-0013,drn-0021` | The seed's shape, shared with the simulator |
| `LOG_LEVEL` | `info` | `debug` logs every batch |

At start-up the server refuses a `CLOCK_SKEW_MAX` over `PARTITIONS_AHEAD` − 1 hours, a `COMMAND_POLL_WAIT` over `COMMAND_POLL_MAX_WAIT`, a `PARTITION_UPKEEP_INTERVAL` of an hour or more, and a `ROLLUP_WINDOW` under `ROLLUP_INTERVAL` + 1m.

## Tests

Integration tests (`*_integration_test.go`, `//go:build integration`) each get their own PostgreSQL 16 database from Testcontainers.

| Test | Kind | What it proves |
| --- | --- | --- |
| [fleet/drone_test.go](fleet/drone_test.go) | unit, property | Frame classification (duplicate, history, stale, current) across boots; the dedup memory matches a reference LRU; drop totals are maxima per boot, never sums; views share nothing |
| [fleet/presence_test.go](fleet/presence_test.go) | unit | Unknown until the first batch; Offline after silence; any batch brings a drone back; restored drones start Unknown |
| [shard/shard_test.go](shard/shard_test.go) | unit | Each drone has one worker; dedup and publish; stale frames applied and counted; a reboot keeps the new boot current and is marked once; a full inbox is busy; a stalled worker is reported; clock-skew logs once per interval; close drains, then refuses |
| [shard/shuffle_test.go](shard/shuffle_test.go) | property | Resent batches keep the in-order alert history; a full shuffle with duplicates ends in the same state and rows as in-order delivery, keeping the alert invariants (1,000 cases); a breach seen only through late frames opens no alert |
| [shard/alerts_test.go](shard/alerts_test.go) | unit | The alert engine inside the shards: stale frames move no alert, `for` waits end at a reboot or Offline, acknowledgements go through the worker, an alert the database holds is adopted |
| [shard/presence_test.go](shard/presence_test.go), [shard/delta_test.go](shard/delta_test.go) | unit | Offline and back from a backlog; restarts start Unknown; versioned deltas; summary counts |
| [alerts/alert_test.go](alerts/alert_test.go), [alerts/rules_test.go](alerts/rules_test.go) | unit | Every alert transition, with hysteresis; acknowledge twice; restore and adopt; the shipped `alerts.yaml` and every rule error |
| [ingest/ingest_test.go](ingest/ingest_test.go), [ingest/status_test.go](ingest/status_test.go) | unit | Every status code (`202`, `400`, `413`, `429`, `503`); invalid items dropped and counted; a gzip bomb stops at the limit without memory growth; a slow body is cut off |
| [ingest/clockskew_test.go](ingest/clockskew_test.go) | unit | Items outside the server's clock window are dropped and counted by reason |
| [ingest/reports_test.go](ingest/reports_test.go) | unit | Batched command reports are applied before the batch is taken; ones the database could not apply stay with the agent |
| [ingest/validate_alloc_test.go](ingest/validate_alloc_test.go) | unit | Validating items allocates nothing (run without the race detector) |
| [contract/](contract/) | contract | The example batch round-trips through the golden file [contract/testdata/example_batch.json](contract/testdata/example_batch.json); the validating decoder agrees with plain decoding; drone IDs and timestamps |
| [commands/command_test.go](commands/command_test.go) | unit | The command state machine: every allowed move, final states, report kinds |
| [commands/report_test.go](commands/report_test.go), [commands/poll_test.go](commands/poll_test.go), [commands/service_test.go](commands/service_test.go), [commands/http_test.go](commands/http_test.go) | unit | Reports and the sweeper; late results after Timed Out change nothing; a long-poll answers at once, wakes within 100 ms of a new command and ends at shutdown; `Idempotency-Key` returns the first command; the agent routes' contract |
| [stream/broker_test.go](stream/broker_test.go) | unit | Filters; a slow client gets `resync` while a fast one gets everything; `skipped` lands where the drop happened and counts every drop; the log rate cap; refused subscriptions; heartbeats and pings; origins |
| [stream/fleet_test.go](stream/fleet_test.go) | unit | Fleet deltas are coalesced per drone; the summary |
| [api/api_test.go](api/api_test.go), [api/history_test.go](api/history_test.go), [api/commands_test.go](api/commands_test.go) | unit, contract | Every handler's response is validated against the OpenAPI spec; drone list paging, filters, area search and cursor; the alert feed and acknowledge; history source and buckets, never over 500 points; log backfill paging; send command |
| [store/writer_test.go](store/writer_test.go), [store/drones_test.go](store/drones_test.go), [store/alerts_test.go](store/alerts_test.go), [store/partitions_test.go](store/partitions_test.go), [store/migrate_test.go](store/migrate_test.go) | unit | Shedding INFO first; keeping rows while the database is down; lag; merging drone and alert changes; the partition window; every migration has up and down |
| [store/writer_integration_test.go](store/writer_integration_test.go), [store/partitions_integration_test.go](store/partitions_integration_test.go), [store/rollup_integration_test.go](store/rollup_integration_test.go) | integration | A repeated batch is stored once; only refused rows are dropped; partition upkeep; the rollup folds in late frames and backlogs and catches up after failures and restarts |
| [store/alerts_integration_test.go](store/alerts_integration_test.go), [store/commands_integration_test.go](store/commands_integration_test.go), [store/drones_integration_test.go](store/drones_integration_test.go), [store/events_integration_test.go](store/events_integration_test.go) | integration | The partial unique index keeps one open alert per rule; guarded command transitions, the sweeper and late results; drone rows; event retention |
| [store/history_integration_test.go](store/history_integration_test.go), [store/logs_integration_test.go](store/logs_integration_test.go), [store/area_integration_test.go](store/area_integration_test.go), [store/migrate_integration_test.go](store/migrate_integration_test.go), [store/pool_integration_test.go](store/pool_integration_test.go) | integration | History from raw and rollup; log backfill pages through every line once, on its indexes; area search; schema, partitions and indexes; the health pinger's own connection |
| [seed/gen/gen_test.go](seed/gen/gen_test.go), [seed/gen/drone_test.go](seed/gen/drone_test.go) | unit, property | The same seed gives the same set; every Resolved alert matches a spike in the history; Warning drones end mid-breach; Offline drones stop at their last-seen time; rollups have all six extremes |
| [seed/seed_integration_test.go](seed/seed_integration_test.go), [seed/handler_test.go](seed/handler_test.go), [seed/seed_test.go](seed/seed_test.go) | integration, unit | Seeding once, then never again; a failed seed leaves nothing; the full fleet seeds in time; `GET /v1/seed` |
| [obs/health_test.go](obs/health_test.go), [obs/log_test.go](obs/log_test.go), [obs/debug_test.go](obs/debug_test.go), [obs/metrics/metrics_test.go](obs/metrics/metrics_test.go) | unit | Health states and the database ping; log levels; pprof endpoints; every metric reads its source |
| [config/env_test.go](config/env_test.go), [clock/clock_test.go](clock/clock_test.go) | unit | Defaults, parsing of durations, sizes, rates and booleans, every bad value reported; the real clock |
| [testutil/](testutil/) | unit | The test helpers themselves: fake clock, golden files, per-test databases, WebSocket client |
| [../cmd/server/main_test.go](../cmd/server/main_test.go) | integration | The server in-process: routes, a posted batch reaching WebSocket clients, the telemetry stream's classes, `/healthz` and `/readyz`, configuration checks |
| [../cmd/server/rows_integration_test.go](../cmd/server/rows_integration_test.go), [../cmd/server/recovery_integration_test.go](../cmd/server/recovery_integration_test.go) | integration | `SIGTERM` under load loses no accepted batch; a reboot with a reset clock is logged, not stored; presence and alerts across a restart; crash recovery after `kill -9` |
| [../cmd/server/commands_integration_test.go](../cmd/server/commands_integration_test.go), [../cmd/server/main_integration_test.go](../cmd/server/main_integration_test.go), [../cmd/server/metrics_integration_test.go](../cmd/server/metrics_integration_test.go) | integration | A real agent runs a command sent through the API; commands finish when every direct report is lost; migration, seeding and shutdown of the real binary; every design metric is listed |

**Coverage:** 100% of `internal/`'s lines (4,403 of 4,403), from `make coverage`: 3,755 in the server's own packages and 648 in the shared ones (`contract`, `clock`, `config`, `obs`, `seed/gen`). `cmd/server` and `testutil` are not counted; the tests above run them.

## Implementation notes

- **Packages beyond the design's module layout.** The server design lists the server's own packages. `contract`, `clock` and `config` are shared with the agent and simulator, `obs/metrics` holds the Prometheus collector, and `testutil` holds test helpers. The data design names the seed generator `server/seed/gen`; it is [seed/gen](seed/gen/).
- **Drone rows and alerts are written by their own writers.** The data design says the shard worker writes them. The worker hands each change to a `DroneWriter` or `AlertWriter`, which merges changes per drone or alert and flushes every `DB_FLUSH_INTERVAL`, so a worker never waits on the database. An insert that meets an open alert already in the database hands that alert back to its shard, which adopts it (the `replaced` event).
- **Settings beyond the design's table.** `INGEST_READ_TIMEOUT` (a slow body is cut off), `HTTP_IDLE_TIMEOUT`, `SHUTDOWN_TIMEOUT`, `STARTUP_TIMEOUT` (a database that accepts connections but never answers would otherwise hold the server in start-up for good: unhealthy to Compose, which restarts only a container that exits), `WS_ALLOWED_ORIGINS` and `LOG_LEVEL` are settings too.
- **Metrics are read at scrape time.** A collector reads each component's counters when `/metrics` is scraped, instead of updating Prometheus objects on the hot path. Only `shard_process_seconds` is a histogram. After a restart, each drone's restored boot takes its first drop totals as a baseline, so they are not counted twice.
- **Dedup memory dominates the server's memory.** `DEDUP_KEYS` keys per stream per drone fill over about 34 minutes and then hold: about 770 MB resident at 1,000 drones. Drones are never evicted. Fine for a trusted fleet; see the root README's [scaling notes](../README.md#scaling-past-10000-drones).
- **The seed and restarts.** Seeded Online drones get no boot or latest frame, so their first live frame writes no restart marker. Only the start that writes the seed starts its Offline drones (`drn-9001` …) Offline; every later start marks every drone Unknown, as the design says for restarts. `SIGTERM` during the 10-second seed exits with status 1, like a failed migration.
- **A failed start shares no deadline.** If start-up fails after the shards and writers have started, each deferred close (shards, alert writer, drone writer, row writer) gets its own `SHUTDOWN_TIMEOUT`, so the exit can take up to four times it, 40 s, if the database is unreachable. The normal shutdown uses one budget.
- **Volume.** The data design's 7 GB estimate assumed 5 kernel events per drone per second; the default `KERNEL_LOG_RATE` is 1, so the stored log volume is about a fifth of that.
