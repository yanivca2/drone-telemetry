# Drone Telemetry System — High-Level Design

Dec 7, 2026

## Purpose and scope

The system captures kernel logs, agent logs and telemetry from 1,000+ simulated drones. It streams them to one central Go server and shows them live in a Next.js dashboard, where operators handle alerts and send commands. This doc is the entry point. Each layer has its own design doc:

| Layer | Design doc | Owns |
| --- | --- | --- |
| Edge | [02-edge-layer.md](02-edge-layer.md) | C event bridge, Go agent pipeline, drone simulator |
| Central server | [03-central-server.md](03-central-server.md) | Ingestion, fleet state, presence, alerts, commands, live streaming |
| Data | [04-data-layer.md](04-data-layer.md) | PostgreSQL schema, idempotency constraints, retention, seed data |
| Web | [05-web-dashboard.md](05-web-dashboard.md) | Fleet Dashboard and Drone Inspector views |

This doc owns everything that crosses a layer boundary: the contracts, the identity and ordering rules, the backpressure chain, failure handling, deployment and scaling.

## Goals and non-goals

The system is graded on resilience and end-to-end completeness, not on feature count, so the goals are ranked in that order.

**Goals, in priority order**

1. **Resilience.** Duplicate, out-of-order, stale and lost data never corrupts state, never creates duplicate alerts and never crashes a service.
2. **End-to-end completeness.** Every path works, from a C kernel event to a line in the dashboard, and from an operator click to a drone acknowledging a command.
3. **Clean separation.** Each layer can be replaced behind its contract without changes to the others.
4. **Capacity.** At least 1,000 simulated drones at a 1 s telemetry interval on a single laptop.
5. **One-command start.** `make demo` brings up a seeded, demo-ready system.

**Design targets** (checked by the load test)

| Target | Value |
| --- | --- |
| Drones sustained | 1,000 |
| Telemetry frame to dashboard, p95 | under 2 s |
| ERROR / CRITICAL logs dropped by the agent | 0 while its high-priority buffer has room |
| Duplicate alerts in the flaky-network scenario | 0 |
| Server memory over a 10-minute run | flat (no leak) |

**Non-goals**

- A real Linux kernel module; our own mock generator stands in for it.
- Authentication, roles and multi-tenancy; a single operator is assumed.
- High availability of the central server; one instance is enough at this scale.
- Long-term analytics and a map view. (The area search, `GET /api/drones?bbox=…`, was built as the map's data source; no view uses it yet.)

## Architecture overview

Data flows top to bottom, from the drones to the server and on to storage and the dashboard. Commands are the one path that runs back up, and it also goes through the server.

```mermaid
flowchart TB
  subgraph sim["simulator container: one process, 1,000 virtual drones"]
    direction LR
    mockgen["C mock kernel<br/>mockgen, one per drone"] -- "128-byte records<br/>Unix socket" --> agent["Go agent, one per drone<br/>decoder → rings → shipper<br/>command poller"]
  end
  subgraph server["server container: one Go process"]
    ingest["ingest<br/>POST /v1/ingest"] --> shards["shard workers<br/>dedup, ordering, presence, alerts"]
    shards --> writer["database writers"]
    shards --> broker["WebSocket broker<br/>/ws"]
    cmds["command service<br/>long-poll, sweeper"] --> broker
    api["REST API<br/>/api"] -. "reads views" .-> shards
  end
  pg[("PostgreSQL<br/>hourly partitions, rollup")]
  web["web container<br/>Next.js dashboard"]
  agent -- "HTTP + gzip JSON" --> ingest
  cmds -- "commands, HTTP long-poll" --> agent
  agent -- "command reports" --> cmds
  writer --> pg
  cmds --> pg
  api --> pg
  broker -- "live streams" --> web
  web -- "snapshots, ack, send command" --> api
  style shards stroke-width:3px
```

The shard workers are highlighted because they hold the rules this assignment is graded on: one owner per drone, dedup, ordering, presence and alerts.

## Components and boundaries

The server is the single source of truth for drone status, alert state and command state. Drones report facts; the server decides what they mean; the dashboard only shows the result.

| Component | Owns | Does not own | Talks to |
| --- | --- | --- | --- |
| Mock kernel generator (C, written by us) | Producing binary `struct kernel_log` events | Anything after the socket | Edge agent, over a Unix socket |
| Edge agent (Go) | Decoding, enrichment, priority buffering, batching, retries, sequence numbers, running commands exactly once | Alert decisions, online/offline status, storage | Ingest API, command API |
| Drone simulator (Go) | The fleet of virtual drones, telemetry values, scenarios, network chaos | Any server-side logic | Hosts the agents; exposes a control endpoint |
| Central server (Go) | Validation, dedup, ordering, fleet state, presence, alerts, command lifecycle, live fan-out | Rendering; drone-side behaviour | Agents, PostgreSQL, dashboard |
| PostgreSQL | Durable history; uniqueness that enforces idempotency | Business rules | Central server only |
| Web dashboard (Next.js) | Presentation, local view state, optimistic UI | Thresholds, timeouts or any other business rule | Central server REST + WebSocket only |

**Boundary rules**

- Only the central server connects to PostgreSQL. The dashboard never reads the database.
- The agent knows nothing about alerts, and the dashboard never computes them.
- Every message between layers carries a version number (`"v": 1`). When a message format changes, for example when a field is added, the sender raises the number. The receiver can then accept both the old and the new format for a while. Drones, server and dashboard can be updated one at a time instead of all at once.
- A layer may be slow or down at any moment. Each one keeps working on its own side and catches up when the other returns.

## Contracts between layers

Every boundary is at-least-once with idempotent receivers: senders retry freely, and receivers make repeats harmless.

| Boundary | Transport | Payload | Delivery guarantee |
| --- | --- | --- | --- |
| Kernel generator → agent | Unix domain socket stream | Fixed-size `struct kernel_log` records (layout from `kernel_log.h`) | In order; the source may drop under load |
| Agent → server (data) | HTTP/1.1 `POST /v1/ingest`, gzip | JSON batch of logs + telemetry, each item with `boot_id` + `seq` | At-least-once; `202` accepted, `429`/`503` + `Retry-After` to slow down |
| Server → agent (commands) | HTTP long-poll `GET /v1/agents/{drone_id}/commands?wait=25s` | List of pending commands | At-least-once; agent dedupes by `command_id` |
| Agent → server (results) | `POST /v1/agents/{drone_id}/commands/{command_id}/result` | `received` / `completed` / `failed` + detail | At-least-once; server ignores repeats and late results |
| Server → dashboard (snapshots, actions) | REST, JSON under `/api` | Fleet, drone, history, alerts; ack and send-command calls | Request/response |
| Server → dashboard (live) | WebSocket `/ws` | Subscribed streams: fleet deltas, logs, alerts, command updates | Best effort; a per-connection sequence lets the client spot gaps and resync via REST |
| Server ↔ PostgreSQL | pgx connection pool | SQL; batched `COPY` for logs and telemetry | Transactions; unique keys enforce idempotency |

An ingest batch looks like this (full field list in the edge and server docs). Every batch also names the drone's firmware (`firmware_ver`) and home base (`home_location`), which only the drone knows for certain, so the server can create the drone's row the first time it hears from it, whenever that happens:

```json
{
  "v": 1,
  "drone_id": "drn-0042",
  "boot_id": "5f1c…",
  "batch_seq": 913,
  "firmware_ver": "1.4.2",
  "home_location": {"lat": 52.35, "lon": 4.91},
  "command_reports": [
    {"command_id": "c81e…", "state": "received", "timestamp": "2026-12-07T10:41:02.870Z"}
  ],
  "logs": [
    {"seq": 88121, "source": "kernel", "level": "ERROR", "timestamp": "2026-12-07T10:41:03.120Z",
     "error_code": 17, "flow_id": 4021, "message": "dma timeout",
     "location": {"lat": 52.37, "lon": 4.89}, "firmware_ver": "1.4.2"}
  ],
  "telemetry": [
    {"seq": 5120, "timestamp": "2026-12-07T10:41:03.000Z",
     "location": {"lat": 52.37, "lon": 4.89},
     "battery_pct": 63.5, "signal_dbm": -71, "motor_temp_c": 58.2, "status": "FLYING"}
  ]
}
```

HTTP + JSON was chosen over gRPC for this assignment: it is easy to inspect with `curl` and the browser's dev tools, and gzip removes most of the size cost. The [scaling section](#scaling-beyond-10000-drones) covers the switch to protobuf.

## End-to-end flows

Four flows cover every requirement. Each step names the layer that owns it.

**Log path: a kernel event becomes a line in the live log view**

1. Edge: the generator writes a `struct kernel_log` to the socket. The agent decodes it, turns it into JSON and adds `drone_id`, `location`, `firmware_ver`, `boot_id` and `seq`.
2. Edge: the log goes into the high-priority buffer (`ERROR`, `CRITICAL`) or the low-priority buffer (`DEBUG`, `INFO`, `WARN`). Under burst load, only the low-priority buffer drops entries.
3. Edge: the batcher flushes every 500 items or every 1 s, gzips the batch and `POST`s it, retrying with backoff.
4. Server: the ingest API validates the batch and routes each item to the shard worker that owns its drone.
5. Server: the shard worker queues the log for a batched database write and publishes it to the WebSocket broker.
6. Server: the broker forwards it to every dashboard subscription whose filters match (drone, severity, source).
7. Web: the live log view appends it to a bounded buffer and renders it in the next animation frame.

**Telemetry path: a frame updates fleet state**

1. Edge: the drone model emits a frame every reporting interval; it rides the same batches as logs.
2. Server: the shard worker drops exact duplicates (same `drone_id`, `boot_id`, `seq`).
3. Server: a frame newer than the last applied one updates live state and goes to the alert engine. An older frame is stored for history only.
4. Server: the frame refreshes the drone's last-seen time, which is what presence uses.
5. Server: state changes go out as fleet deltas over WebSocket. The data layer writes the frame in the next batch.

**Alert path: a breach opens, updates and resolves one incident**

1. Server: the alert engine checks each in-order frame against the configured rules (low battery, high motor temperature, weak signal).
2. Server: the first breach opens an **Active** alert. Later breaches update that same alert's latest and peak values; they never open a second one.
3. Web: the operator clicks Acknowledge. The server moves the alert to **Acknowledged**.
4. Server: once the value is back inside the safe band (with hysteresis), the alert moves to **Resolved**, whether or not anyone acknowledged it.

**Command path: an operator click reaches a drone and reports back**

1. Web: the operator sends "Return to Base". The server stores the command as **Pending** and returns `202` at once; the UI shows Pending.
2. Edge: the drone's agent receives it through its open long-poll, records receipt and reports it. The server moves it to **Delivered**.
3. Edge: the agent runs the command once (it remembers recent `command_id`s) and reports **Completed** or **Failed**.
4. Server: if no delivery or result arrives before the deadline, a sweeper moves it to **Timed Out**. Terminal states are final, so a late result cannot change them.
5. Web: every transition reaches the dashboard as a WebSocket update; nothing in the UI waits on the request.

**Command reports travel two routes.** The agent posts each report (`received`, `completed`, `failed`) directly to the server. It also copies every report the server hasn't yet confirmed into its next data batches, in a `command_reports` field, until either route is confirmed. The server applies both routes with the same guarded update, so a report that arrives twice changes nothing.

The second route looks redundant, but it guards against a specific failure: the drone has the command, yet the server never hears so and shows a false Pending or Timed Out.

- **It gets through whenever anything gets through.** Data batches leave every second and are retried until accepted, so a report reaches the server with the first traffic that succeeds. It doesn't wait for its own retry timer.
- **Two independent tries.** On a flaky link, the direct post and the data batch are separate requests sent at different moments. Both failing before the deadline is much less likely than one failing.
- **Catching up after an outage.** The backlog replays reports together with the telemetry that shows their effect, so the server's command states catch up with what really happened on the drone.
- **Almost free.** It adds a few dozen bytes to a request that is being sent anyway, and idempotent handling makes the duplicates harmless.

## Identity, ordering, idempotency and backpressure

Ordering comes from sequence numbers, presence comes from server time, and every hop has a bound and a defined behavior when it is full.

**Identity**

- `drone_id`: a stable name such as `drn-0042`.
- `boot_id`: a UUID the agent picks at every start, so a restart is visible and its sequence numbers can begin again at 0.
- `seq`: a counter per drone, per boot and per stream (logs and telemetry each have their own). It is the ordering and dedup key.
- `command_id` and `alert_id`: UUIDs chosen by the server.

**Time and ordering**

- Each item carries two times: `timestamp` (the drone's clock) and `received_at` (the server's clock).
- Within one boot, `seq` decides what is newer. Device timestamps are only used to order frames across boots, because device clocks can drift.
- Presence (online/offline) uses `received_at` only, so a drone with a wrong clock is still judged correctly.
- The server checks device timestamps against its own clock when a batch arrives. A log or frame more than `CLOCK_SKEW_MAX` (5 min) ahead, or older than `TELEMETRY_RETENTION`, is dropped and counted by reason (`future` or `too_old`), and the server writes at most one CRITICAL log per drone per `CLOCK_SKEW_LOG_INTERVAL` (1 h), "clock skew: timestamps rejected", naming the reason. A drone whose clock was reset, say to 1970 after a reboot, is then a visible error rather than a drone whose state silently stops changing.
- Only the newest frame changes live state and alerts. Older frames are stored, so charts stay complete.

**Idempotency keys**

| What | Key | Enforced by | Layer |
| --- | --- | --- | --- |
| Telemetry frame | `(drone_id, boot_id, seq)` | Unique index; insert ignores conflicts | Server shard worker (in memory) first; data layer as the backstop |
| Log entry | `(drone_id, boot_id, seq)` | Unique index; insert ignores conflicts | Server shard worker (in memory) first; data layer as the backstop |
| Open alert | `(drone_id, rule)` while `Active` or `Acknowledged` | Partial unique index | Server alert engine first; data layer as the backstop |
| Command transition | `command_id` + expected current state | Conditional `UPDATE … WHERE status IN (…)` | Data layer, called by the server's command service |
| Command execution on the drone | `command_id` | Agent's set of recently run IDs | Edge agent |

**Backpressure chain**

| Hop | Bound | When full |
| --- | --- | --- |
| Agent low-priority buffer (`DEBUG`, `INFO`, `WARN`) | Ring of 10,000 entries | Overwrite the oldest; count the drops |
| Agent high-priority buffer (`ERROR`, `CRITICAL`) | Ring of 50,000 entries | Never drops while there is room; only at the limit is the oldest overwritten, and that is logged |
| Agent → server | One request in flight per drone | `429`/`503` → exponential backoff with jitter; data stays buffered |
| Server shard queue | Bounded channel per shard | Ingest replies `429` + `Retry-After`; the agent slows down |
| Server → database writer | Bounded batch queue | Stop storing `DEBUG`/`INFO` first; telemetry, alerts and commands are always kept |
| Server → each dashboard socket | Buffered channel per client | Skip log messages for that client and send a "skipped N" notice; never block the broker |

## Failure modes

The table lists what can go wrong, including every case the assignment mentions. For each one it shows how the system notices the problem, what the system does about it, and what the operator sees on the dashboard.

| Failure | Detected by | Response | Operator sees |
| --- | --- | --- | --- |
| Duplicate telemetry or log | Unique key conflict / shard's last-seq check | Ignored and counted | Nothing |
| Out-of-order frame | `seq` lower than the last applied | Stored for history; does not change live state or alerts | Nothing; charts stay complete |
| Drone silent past `OFFLINE_AFTER` | Presence sweeper (every 1 s) | Status becomes Offline; a fleet delta goes out | Offline badge; offline count goes up |
| Drone reconnects with a backlog | First frame after Offline | Back to Online on the first in-order frame; backlog stored | Online again; history fills in |
| Agent restarts | New `boot_id` | New sequence accepted from 0 | Nothing |
| Drone clock wrong (for example reset to 1970 by a reboot) | Timestamp more than `CLOCK_SKEW_MAX` ahead of the server, or older than `TELEMETRY_RETENTION` | Item dropped and counted by reason | CRITICAL "clock skew" log for the drone, naming the reason, at most once per `CLOCK_SKEW_LOG_INTERVAL` |
| Server down or returning `5xx` | Failed request on the agent | Exponential backoff with jitter; bounded buffers keep errors first | A gap that fills in when the server returns |
| Server overloaded | Full shard queue | `429` + `Retry-After` | Slightly higher latency |
| Command never collected | Deadline sweeper | Timed Out | Timed Out in the command panel |
| Result arrives after timeout | Guarded state update | Ignored; logged as late | Stays Timed Out |
| Command delivered twice | Agent's recent-ID set | Runs once; the result is sent again | Nothing |
| Slow dashboard tab | Full per-client buffer | Log messages skipped for that client only | "Skipped N logs" marker in the log view |
| Dashboard socket drops | Close event or missed heartbeat | Client reconnects with backoff, then reloads snapshots over REST | "Reconnecting" indicator |
| Database unavailable | Write errors | Live state keeps working in memory; health reports degraded; ingest returns `503` once write buffers fill | Degraded banner |

## Deployment, configuration and seed data

Four containers start with one command, `docker compose up --build`. Health checks order the startup, so the demo is usable the moment the web container is ready.

| Service | Image | Starts after | Role |
| --- | --- | --- | --- |
| `postgres` | `postgres:16` | — | Storage |
| `server` | Go, multi-stage build | `postgres` healthy | Runs migrations and seeding, then serves the ingest, agent and dashboard APIs on `:8080` |
| `simulator` | Go + the compiled C mock generator | `server` healthy | Runs the fleet of virtual drones; control endpoint on `:9090` |
| `web` | Next.js standalone build | `server` healthy | Dashboard on `:3000` |

**Main settings** (environment variables, with defaults in `docker-compose.yml`)

| Variable | Service | Default | Meaning |
| --- | --- | --- | --- |
| `DRONE_COUNT` | server, simulator | `1000` | Virtual drones to run, and the seeded Nominal fleet |
| `SEED` | server | `true` | Load the demo data when the database holds no drones |
| `SIM_SEED` | server, simulator | `42` | Seed for the drone models and all simulator randomness; the demo seed fast-forwards the same models |
| `WARNING_AT_START` | server, simulator | `drn-0007,drn-0013,drn-0021` | Drones whose seeded history ends mid-breach, and that the simulator starts mid-breach |
| `FLEET_MIX` | simulator | `nominal=85,anomalous=10,flaky=5` | Share of drones per scenario, in % |
| `TELEMETRY_INTERVAL` | simulator | `1s` | Default reporting interval |
| `OFFLINE_AFTER` | server | `10s` | Silence after which a drone is Offline |
| `ROLLUP_INTERVAL` / `ROLLUP_WINDOW` / `ROLLUP_RETENTION` | server | `60s` / `3m` / `168h` | How often per-minute chart rollups are recomputed, how far back each pass reaches (late frames within it are folded in; later ones are marked by the writer and recomputed by the next pass), and how long rollups are kept |
| `EVENT_RETENTION` / `EVENT_RETENTION_INTERVAL` | server | `720h` / `24h` | How long Resolved alerts and finished commands are kept, and how often older ones are deleted |
| `COMMAND_TIMEOUT` | server | `30s` | Deadline for a command to reach a final state |
| `COMMAND_SWEEP_INTERVAL` | server | `1s` | How often open commands past their deadline become Timed Out |
| `COMMAND_DEDUP_IDS` / `COMMAND_DEDUP_TTL` | simulator | `1000` / `10m` | The recent command IDs each agent remembers, so a command delivered again runs once |
| `COMMAND_OUTBOX_SIZE` | simulator | `1000` | Unconfirmed command reports each agent keeps, posting them and repeating them in batches |
| `COMMAND_POLL_WAIT` / `COMMAND_POLL_MAX_WAIT` | server, simulator | `25s` / `60s` | How long an agent's command long-poll waits when it names no `wait`, and the longest `wait` it may name |
| `ALERT_RULES_FILE` | server | `/config/alerts.yaml` | Thresholds and hysteresis per rule |
| `ALERT_PUBLISH_INTERVAL` | server | `5s` | Least time between two published updates of one open alert |
| `SHARD_COUNT` | server | `32` | Shard workers that own drones |
| `CLOCK_SKEW_LOG_INTERVAL` | server | `1h` | Least time between two clock skew logs of one drone |
| `CLOCK_SKEW_MAX` | server | `5m` | How far ahead of the server's clock an item's timestamp may be (at most `PARTITIONS_AHEAD` − 1 hours); older than `TELEMETRY_RETENTION` is refused too |
| `NEXT_PUBLIC_API_URL` | web | `http://localhost:8080` | Server address for the browser |
| `NEXT_PUBLIC_WS_BACKOFF_MIN_MS` / `NEXT_PUBLIC_WS_BACKOFF_MAX_MS` | web | `500` / `10000` | The dashboard socket's reconnect backoff: first and longest wait |
| `NEXT_PUBLIC_WS_IDLE_TIMEOUT_MS` | web | `30000` | Silence (no message, heartbeats included) after which the dashboard socket reconnects |
| `NEXT_PUBLIC_LOG_BUFFER_LINES` | web | `5000` | Lines the live log view keeps in memory: its ring, and the second ring while paused |
| `NEXT_PUBLIC_LOG_BACKFILL_LINES` | web | `200` | Stored lines the live log view loads after a filter change, a reconnect or a return to the tab |
| `NEXT_PUBLIC_FLEET_RECONCILE_MS` | web | `5000` | How long the drone list may hold a different number of drones than the fleet summary's total before it reloads |
| `NEXT_PUBLIC_ALERT_FADE_MS` | web | `5000` | How long a resolved alert stays in the alert feed, fading out |
| `NEXT_PUBLIC_CHART_RELOAD_MS` / `NEXT_PUBLIC_CHART_GAP_MIN_MS` / `NEXT_PUBLIC_CHART_LIVE_FRAMES` | web | `60000` / `30000` / `4000` | The Inspector chart: how often the 6 h and 24 h ranges reload their history; the shortest silence drawn as a gap (a gap is also at least three buckets); the live frames kept for the 15 min and 1 h ranges |
| `HEALTH_CHECK_INTERVAL` | server | `2s` | How often `/readyz` pings the database, each ping allowed as long; no answer, the writer's flushes failing or backed up, or a shard worker on one message for longer than this, reports degraded |
| `DB_WRITE_LAG_MAX` | server | `10s` | How long the oldest row the database writer holds may have waited before `/readyz` reports degraded |
| `PPROF_ADDR` | server | `:6060` | The debug port serving `pprof`, not published outside Docker; empty for none |
| `NEXT_PUBLIC_HEALTH_POLL_MS` | web | `5000` | How often the dashboard asks `/readyz`, for its "Live data may be delayed" banner |
| `NEXT_PUBLIC_LOG_RATE_WINDOW_S` / `NEXT_PUBLIC_LOG_RATE_SKIPPING_S` | web | `5` / `3` | The live log view: skipping is continuous when skipped markers came in at least this many of the last window's seconds; the view then shows one rate line instead of "lines skipped" dividers |

**Seed data.** On first start, the server loads a seed set: drones that are Nominal, Warning (an open alert) and Offline (seed-only, with no live simulator), 24 h of historical telemetry, and alerts in every state. The [data layer design](04-data-layer.md#seed-data) lists the exact set.

## Testing strategy

Most tests target the edge cases the brief grades on: duplicates, reordering, disconnects and timeouts. They are written as fast, table-driven Go tests, with a few slower tests across the whole system. Every kind of test runs with one command, and the implementation plan's Testing strategy lists which task adds which tests.

| Level | What it proves | Tooling | Command |
| --- | --- | --- | --- |
| Unit | C struct decoding matches the header byte for byte; the priority buffers keep ERROR/CRITICAL under burst; alert and command state machines follow every allowed transition and reject the rest | Go `testing`, golden byte files produced by the C generator; a C test runner with AddressSanitizer and UBSan for the generator itself | `make test` |
| Property and fuzz | Shuffled and duplicated frames end in the same state as clean delivery; ring drop counts always add up; random bytes never crash the decoder | rapid (property tests), Go fuzzing | `make test` (fuzzing for 30 s in CI) |
| Contract | Agent and server agree on the JSON; every REST response matches the OpenAPI spec; the generated kernel layout is current | Golden JSON, OpenAPI response validation | `make test` |
| Integration | Duplicates, out-of-order frames, offline/reconnect and late command results against a real database | Go + Testcontainers PostgreSQL | `make test` |
| End-to-end | The whole stack under each scenario: backpressure under a log storm, offline detection, alerts open and resolve, commands reach every final state, the flaky network, the seed | Docker Compose + a Go test client against the REST API | `make e2e` |
| Load | 1,000 drones for 10 minutes: p95 latency, flat memory and goroutine count | Simulator + Prometheus metrics | `make load` |
| UI | Log view stays bounded and the page's memory returns to its baseline after a log storm; command panel shows every state; ack is optimistic and rolls back on error; no accessibility violations; layout holds at phone, tablet and desktop widths | Vitest + Testing Library + MSW; Playwright for user journeys, memory, accessibility (axe) and screenshots | `make test`, `make e2e` |

The race detector (`go test -race`) runs on every Go package in CI.

**Coverage.** `make coverage` merges Go, C and web coverage into one report. The aim is 100% of hand-written logic, with generated code and `main` wiring excluded. It is a goal rather than a promise: CI enforces a floor that only goes up, and any gaps left at the end are listed with a reason in `docs/TESTING.md`.

## Scaling beyond 10,000 drones

The per-drone shard model is what scales: it already gives every drone a single owner, so growth means spreading shards across machines rather than redesigning. At 10,000 drones and 1 Hz, the server takes in about 10,000 telemetry frames per second. If each drone also sends an assumed 5 logs per second, that adds about 50,000 log lines per second.

| Concern | At 1,000 drones (this build) | At 10,000+ drones |
| --- | --- | --- |
| Ingest | One server process | Stateless ingest replicas behind a load balancer |
| Ordering and ownership | In-process shards keyed by `drone_id` | A durable log (Kafka, Redpanda or NATS JetStream) partitioned by `drone_id`; one processing worker per partition keeps the single-owner rule |
| Telemetry storage | PostgreSQL table with an index on `(drone_id, timestamp)` | TimescaleDB hypertables with compression, or ClickHouse |
| Log storage | PostgreSQL with a short retention | ClickHouse or OpenSearch, with retention by severity |
| Live fan-out | Broker inside the server | A separate WebSocket gateway tier subscribing to per-drone topics |
| Agent link | HTTP + gzip JSON, long-poll for commands | gRPC bidirectional streams with protobuf: fewer bytes and less CPU |
| Dashboard | Full fleet list in the browser, shown a page at a time | Server-side aggregation, pagination and search; the browser never holds 10,000 rows |

## Assumptions, trade-offs and open questions

**Assumptions**

- `kernel_log.h` defines a fixed-size record, with `message` as a fixed `char` array and `log_level` as a small integer enum. We write the header ourselves, as the team confirmed on Dec 8, and document its layout and framing in the README.
- Drone clocks are roughly in sync (within seconds), and keep running across a reboot. Ordering never depends on them within a boot. The server enforces the bounds it relies on: see `CLOCK_SKEW_MAX` under "Time and ordering".
- One operator role; no login.
- Telemetry every 1 s by default, changeable per drone with the Set Reporting Interval command.

**Trade-offs**

| Chose | Over | Why |
| --- | --- | --- |
| HTTP + gzip JSON | gRPC + protobuf | Easy to inspect and test; fast enough for 1,000 drones |
| HTTP long-poll for commands | A bidirectional stream | Simple, survives flaky networks, and 1,000 held connections are cheap in Go |
| One server process with in-memory shards | A message broker and several services | Fewer moving parts; the shard model maps directly onto partitions later |
| PostgreSQL for everything | A separate time-series or log store | One store to run, seed and test at this scale |
| Dropping low-priority logs under pressure | Unbounded buffers | Memory stays bounded, and the logs that matter survive |

**Open questions**

- **Answered (Dec 8):** we write `kernel_log.h` ourselves, so its levels are our own DEBUG, INFO, WARN, ERROR and CRITICAL, and the [web dashboard design](05-web-dashboard.md#live-log-view) sets how its severity filter maps onto them.
- Beyond Return to Base and Set Reporting Interval, are other commands expected?
- Is there a required retention period for logs and telemetry?
