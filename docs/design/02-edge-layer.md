# Edge Layer — Drone Agent & Simulator Design

Dec 7, 2026

## Purpose and boundaries

The edge layer turns raw kernel events and drone state into ordered, numbered batches the server can safely receive twice. It also runs each operator command exactly once. Its place in the whole system is described in the [high-level design](01-high-level-design.md).

|  | Edge layer |
| --- | --- |
| Inputs | Binary `struct kernel_log` records from the mock generator; the drone model's state; commands from the server |
| Outputs | Gzipped JSON ingest batches; command results |
| Owns | Decoding, enrichment, priority buffering and dropping, batching, retries, `boot_id` + `seq` numbering, command dedup, all three simulator scenarios |
| Does not own | Alerts, online/offline status, storage. Those belong to the server ([central server design](03-central-server.md)) |

The agent stays useful when the server is unreachable. It keeps buffering within fixed bounds, always keeps `ERROR` and `CRITICAL` logs first, and catches up when the link returns.

## Process model

One Go process, `simulator`, hosts every virtual drone. Each drone is a small group of goroutines with its own buffers, so a drone that is slow or offline never holds up another.

| Goroutine per drone | Job |
| --- | --- |
| Kernel reader | Reads fixed-size records from the drone's kernel source and decodes them |
| Model ticker | Advances position, battery, temperature and signal; emits a telemetry frame each interval |
| Shipper | Drains the buffers into batches and sends them, one request in flight at a time |
| Command poller | Holds a long-poll open for commands and posts results |

At 1,000 drones this is about 4,000 goroutines. That is cheap for Go: a few KB of stack each, mostly parked on timers or the network.

**Kernel sources.** Running 1,000 copies of the C generator would measure process overhead, not the design. Instead, two sources feed the same decoder:

- **C source** (`C_KERNEL_DRONES` drones; the default `all` means every drone): each runs the real mock generator as a child process, writing to its own Unix socket such as `/tmp/kernel/drn-0001.sock`. By default, then, every drone's logs cross the C-to-Go bridge end to end, the path the team named as most important.
- **Go source** (only when C\_KERNEL\_DRONES is set to a number: the remaining drones): a Go emitter writes byte-identical records into an in-memory pipe. The records go through the exact same decoder, so the rest of the pipeline cannot tell the sources apart.

**Default and override.** Each copy of the C generator is a separate operating-system process with its own socket, so the default runs 1,000 small processes in the simulator container. They write about 5,000 records a second in total, which is light, but the container needs `init: true` (so exited generators are cleaned up), a raised open-file limit and a staggered start. E5.8 measures the simulator's memory, CPU and process count with every drone on C. For lighter local runs, set `C_KERNEL_DRONES` to a number (such as `5`) in the untracked `deploy/.env.local`: those drones use C and the rest use the Go emitter. At `0` no C process runs at all and the bridge is checked only in tests, which suits quick development but not the demo.

**Fallback if 1,000 generator processes prove too heavy for a laptop: one C process for the whole fleet.** A single generator produces events for every drone over one socket. The struct has no drone field, so each record gets a 4-byte drone number in front of it. A reader in the simulator uses that number to pass each record to the right drone's decoder. Trade-offs:

- **Gain:** the C path runs live for all 1,000 drones, with no special cases and only one extra process.
- **Cost:** a small envelope around the struct (the drone number), and one process that all drones depend on. If it stops, every drone loses kernel logs until it reconnects, which the reader's reconnect with backoff already handles.

All drones share one `http.Client`. Its transport allows at least two idle connections per drone (one for data, one for the long-poll), so 1,000 drones never queue on the connection pool.

## Kernel event bridge

The hot path decodes records in pure Go. The Go layout is generated from the C header, and a cgo test fails while the generated file is stale, so drift in `kernel_log.h` fails the build instead of corrupting data.

**Record layout** (defined in [`kernel/kernel_log.h`](../../kernel/kernel_log.h); 128 bytes, with a 108-byte message)

| C field | C type | Go type | JSON field |
| --- | --- | --- | --- |
| `timestamp` | `uint64_t`, ns since Unix epoch | `uint64` | `timestamp` (RFC 3339, ms) |
| `log_level` | `uint8_t` enum | `uint8` → `Level` | `level` (`DEBUG` … `CRITICAL`) |
| `error_code` | `int32_t` | `int32` | `error_code` |
| `flow_id` | `uint32_t` | `uint32` | `flow_id` |
| `message` | `char[N]`, NUL-padded | `[N]byte` | `message` (trimmed at the first NUL, invalid UTF-8 replaced) |

**Decoding**

- Read exactly one record at a time with `io.ReadFull` into a reused buffer, so a short read never yields half a record.
- Decode with `encoding/binary` in little-endian order at the generated field offsets, which skip the padding bytes the C compiler inserts between fields.
- An unknown `log_level` becomes `UNKNOWN`, is counted, and is routed to the high-priority buffer: an unexpected value is more likely a problem than noise.
- Events come from a `sync.Pool`, so steady-state decoding does not allocate.

**Why not cgo on the hot path?** Casting bytes to `C.struct_kernel_log` would match the header automatically. But every cgo call costs far more than a Go call, and cgo complicates cross-compiling the container image. A generated layout gets the same safety at build time, and cgo runs only when generating and testing:

- `agent/kernelabi/cheader` reads `sizeof` and `offsetof` for every field of `struct kernel_log` through cgo, along with the message length, the level enum values and whether `error_code` is signed. It refuses a layout the decoder cannot read.
- `go generate ./agent/kernelabi` renders those values as Go constants in `agent/kernelabi/layout_gen.go`, which is committed. The decoder uses only these constants.
- A cgo test fails while `layout_gen.go` differs from what the header would produce. After changing the header, rerun `go generate` and commit the result; no offset is edited by hand.

The agent itself imports only the generated constants, so it still builds without cgo.

**Socket failures.** The generator creates the socket and listens on it, as a kernel exposing its log would; the reader connects to it. If the generator exits or the socket closes, the reader logs a `WARN` agent event and reconnects with backoff (100 ms doubling to 5 s). Telemetry and shipping carry on meanwhile.

## Processing pipeline

Every kernel event is decoded, enriched, numbered and routed by severity before any network I/O happens. Slowness on the network can only ever fill a ring; it never stalls the reader.

```mermaid
flowchart LR
  socket["kernel socket<br/>128-byte records"] --> decoder["decoder<br/>struct → event"]
  decoder --> enrich["enricher<br/>drone_id, location, firmware_ver,<br/>boot_id, seq, source"]
  model["drone model<br/>telemetry at 1 Hz,<br/>agent logs"] --> enrich
  enrich -- "ERROR, CRITICAL, UNKNOWN" --> high["high ring"]
  enrich -- "DEBUG, INFO, WARN" --> low["low ring<br/>DEBUG refused when nearly full"]
  enrich -- "frames" --> tel["telemetry ring"]
  high --> shipper["shipper<br/>batch, gzip, retry with backoff"]
  tel --> shipper
  low --> shipper
  shipper -- "POST /v1/ingest" --> server["central server"]
  server -- "long-poll" --> poller["command poller<br/>and report outbox"]
  poller --> model
```

Enrichment adds `drone_id`, `location` (the drone's position when the event was logged, as `{lat, lon}`), `firmware_ver`, `boot_id`, `seq` and `source` (`kernel` or `agent`). After enrichment, kernel and agent logs share one format and one path.

## Backpressure and priority ring buffers

Each drone has three fixed-size rings, so memory stays bounded no matter how long the server is away. Under pressure `DEBUG` goes first, then the oldest `INFO` and `WARN`, and `ERROR` and `CRITICAL` are kept.

| Ring | Holds | Size | When full |
| --- | --- | --- | --- |
| High priority | `ERROR`, `CRITICAL`, `UNKNOWN` | 50,000 entries | Overwrite the oldest and emit a `CRITICAL` agent event with the count, at most one per telemetry tick and only in a tick when something was overwritten. The event waits in a reserved slot outside the ring, so it cannot be overwritten, and goes first in the next batch. This only happens after a long outage |
| Low priority | `DEBUG`, `INFO`, `WARN` | 10,000 entries | Above 80% full, new `DEBUG` entries are refused at the door. At 100%, the oldest entry is overwritten |
| Telemetry | Frames | 600 frames (10 min at 1 Hz) | Overwrite the oldest frame. The newest state always survives |

**Drop accounting.** Every drop increments a counter per level. The counters ride along in each batch's `dropped` field, so the server and dashboard can show that logs were shed, and how many. They are totals since the agent started, so the server keeps the highest value per level and `(drone_id, boot_id)`, never sums across batches (a repeated or late batch changes nothing), and starts again from zero on a new `boot_id`.

**Concurrency.** Each ring has one producer (the reader or model ticker) and one consumer (the shipper). It is a fixed array with head and tail indexes behind a mutex held for a few nanoseconds per operation. Contention is effectively zero because no two drones share a ring.

**Why not a lock-free ring?** A single-producer, single-consumer ring can be lock-free with atomic indexes. But overwrite-oldest needs the producer to move the consumer's tail, which breaks that design. A mutex keeps overwrite-oldest correct and simple, and the brief allows either. If profiling ever shows the lock, the low-priority ring can switch to lock-free drop-newest.

**Read without losing data.** The shipper *peeks* items into a batch and *commits* (removes) them only after the server answers `2xx`. A failed send leaves everything in place for the retry.

## Shipping: batching, compression and retries

Each drone sends one batch at a time, and a retry resends the same bytes, so the server sees at most a repeat, never a gap or a mix-up.

**Numbering**

- `boot_id`: a UUID chosen when the drone's agent starts.
- `seq`: assigned to every log and every telemetry frame as it enters a ring, with one counter per stream.
- `batch_seq`: one per batch. A retry keeps the same `batch_seq`, so the server can skip a whole repeated batch cheaply.

**Drone identity.** Every batch carries the agent's `firmware_ver` and the drone's `home_location` (`{lat, lon}`, the home base its sensors report), so the server can create the drone's row from the first batch it sees.

**Flush rules.** A batch goes out at whichever comes first: 500 items, 256 KB uncompressed, or 1 s since the last flush. It is filled high-priority logs first, then telemetry, then low-priority logs. That way, when the link is narrow, the important items travel first.

**Compression.** `gzip` at `BestSpeed`, with writers reused from a `sync.Pool`. Repetitive JSON logs typically shrink 5–10×.

**Retries**

| Server answer | Agent does |
| --- | --- |
| `202 Accepted` | Commit the batch's items; reset backoff |
| `400` (malformed batch) or `413` (too large) | Log a CRITICAL agent event, drop the batch, move on: resending the same bytes would get the same answer, so one bad batch would block the drone forever |
| `408`, `429`, any `5xx`, any other `4xx` | Back off, waiting at least `Retry-After` if given; resend the same batch |
| Network error or timeout (10 s) | Back off; resend the same batch |

Backoff is exponential with full jitter: base 250 ms, cap 30 s. The jitter stops 1,000 drones from retrying in lockstep after a server restart.

**Not persisted.** Buffers live in memory only. If the simulator process dies, unsent data is lost. A real drone would spool the high-priority ring to disk;** that is out of scope here and listed as a trade-off**.

## Telemetry generation

Each drone runs a small, deterministic model seeded from its `drone_id`. Values move smoothly and plausibly, so charts look real and every threshold crossing has a cause.

| Field | Unit | Model |
| --- | --- | --- |
| `drone_id`, `boot_id`, `seq`, `timestamp` | — | Identity and ordering (see [Shipping](#shipping-batching-compression-and-retries)) |
| `location` | object `{lat, lon}`, in degrees | Loops a route of waypoints within \~5 km of a home base; bases spread around the Netherlands |
| `battery_pct` | % | Drains while flying (about 1% per minute plus load), charges at base while `CHARGING` |
| `signal_dbm` | dBm | Falls with distance from base, plus noise |
| `motor_temp_c` | °C | Follows throttle with lag toward an ambient of \~20 °C |
| `status` | enum | `IDLE` → `FLYING` → `RETURNING` → `CHARGING` → `IDLE` |
| `logs_dropped` | count | Drops since the last frame, from the ring counters |

- A frame goes out every reporting interval: 1 s by default, changed per drone by the Set Reporting Interval command.
- Below 30% battery a nominal drone turns home by itself. It never reaches the 20% low-battery alert, and the fleet stays steady over a long demo.
- The model also writes agent logs (source `agent`): state changes, command handling, reconnects and drop summaries. These go through the same rings as kernel logs.

**Losses across a restart.** `logs_dropped` is a delta, so it simply starts again at 0 after a restart. What it can't count is whatever was still buffered in memory when the agent stopped. The server covers that gap: when a drone reports with a new `boot_id`, it records a `WARN` event saying data buffered before the restart may be lost (server design, Idempotency and ordering).

## Command handling

The agent may receive a command more than once but runs it only once. It reports every step back, so the dashboard can follow a command from Pending to its final state.

1. The poller holds `GET /v1/agents/{drone_id}/commands?wait=25s` open. The server answers at once when a command is waiting, or with an empty list after 25 s, and the poller asks again straight away.
2. For each command, the agent checks its recent-ID set (last 1,000 IDs, kept 10 minutes). If the ID is there, it resends the stored result and stops.
3. Otherwise it posts `received` (the server marks the command **Delivered**), runs it, then posts `completed` or `failed` with a reason.
4. A result post that fails is retried with the same backoff as shipping. The server ignores repeats, so retrying is always safe.

**Report outbox.** Every report (`received`, `completed`, `failed`) is posted directly and also kept in a small outbox (the last 1,000 reports). Each data batch carries the outbox's unconfirmed reports in its `command_reports` field, oldest first, in at most half the batch's byte budget. A report leaves the outbox once either route is confirmed: a `200` on the direct post, or a `202` on a batch that carried it and counts it among its `command_reports_applied`. Reports waiting wake the shipper, so a batch goes out within `BATCH_MAX_WAIT` even when there is nothing else to send. When the outbox is full, a receipt whose command's result is also waiting gives way first, then the oldest report. The high-level design's command path explains why reports take both routes.

| Command | Parameters | Completes when | Fails when |
| --- | --- | --- | --- |
| `RETURN_TO_BASE` | — | The model has switched to `RETURNING` (arrival shows later in telemetry) | The drone is already `CHARGING` ("already charging at base"), or its battery reads below 5% ("battery below 5%"). The simulator's drones never get that low (a battery sag dips to about 12%), so that rule is a guard, shown by a unit test |
| `SET_REPORTING_INTERVAL` | `interval_ms` | The ticker runs at the new interval | `interval_ms` is outside 200–60,000 |

Each command carries an `expires_at` set by the server. The agent refuses to run a command past that time and reports `failed: expired`. A command the operator saw time out therefore never runs later by surprise. The server alone decides Timed Out; the agent only refuses stale work.

## Scenarios

Every drone runs one of three scenarios, and any drone can switch scenario at runtime. That lets each edge case in the brief be shown live on demand.

| Scenario | Behaviour | Shows on the server and dashboard |
| --- | --- | --- |
| Nominal | Healthy values, clean network | A steady baseline; no alerts |
| Anomalous | Every 2–4 min (start to start), one breach episode, the first about 10 s after the drone turns anomalous: motor temperature climbs to \~95 °C over 30 s, holds for 60 s, then cools over 30 s (only in the air). Other episodes: battery sag (the reading dips to \~12 % for a minute; only with at least 40 % real charge, so it clears) or weak signal (\~-110 dBm for a minute). Each episode adds a burst of kernel ERROR logs (the generator's `e`). Episodes come from their own seeded stream, so a drone flies the same whatever its scenario | An alert opens, keeps updating instead of duplicating, can be acknowledged, then resolves by itself |
| Flaky network | A chaos layer around the HTTP client: drops 20% of sends, sends 10% of batches twice, holds 15% back and sends them after the next batch, and delays command collection by 0–40 s. Every 3–6 min it goes silent for 20–40 s, then reconnects with its backlog | Duplicates ignored; out-of-order frames stored but not applied; drone goes Offline, then back Online; some commands Time Out |

**Log storm.** Separately from scenarios, a burst toggle multiplies one drone's kernel log rate by 250 for 10 s. It shows the backpressure rule at work: DEBUG is shed while every `ERROR` and `CRITICAL` arrives.

All randomness comes from a seeded generator (`SIM_SEED`), so a test run can replay the exact same sequence of failures.

**Control.** Scenarios are set at startup and changed live:

- At startup: `--scenario=flaky` for all drones, or `FLEET_MIX=nominal=85,anomalous=10,flaky=5` for a mixed fleet, dealt out exactly (by largest remainder) in a seeded order over the drone IDs.
- At runtime, through the control API on `:9090`:

| Call | Effect |
| --- | --- |
| `GET /control/drones` | Each drone's scenario and counters |
| `POST /control/drones/{id}/scenario` with `{"scenario": "anomalous"}` | Switch one drone |
| `POST /control/fleet/mix` with `{"nominal": 70, "anomalous": 20, "flaky": 10}` | Reassign the whole fleet |
| `POST /control/drones/{id}/burst` | Start a 10 s log storm |
| `POST /control/drones/{id}/kill` and `/revive` | Stop or restart a drone (new `boot_id`) |

## Configuration

Every setting is an environment variable with a CLI flag of the same name, and the defaults run the full demo.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SERVER_URL` | `http://server:8080` | Central server address |
| `DRONE_COUNT` | `1000` | Virtual drones to run |
| `DRONE_ID_OFFSET` | `0` | Drones are numbered from `DRONE_ID_OFFSET`+1 (`drn-0001` by default), so several simulators can run side by side |
| `FLEET_MIX` | `nominal=85,anomalous=10,flaky=5` | Scenario shares in % |
| `C_KERNEL_DRONES` | `all` | Drones fed by the real C generator: `all` or a number; with a number, the rest use the Go emitter |
| `KERNEL_LOG_RATE` | `1/s` | Average kernel events per drone |
| `TELEMETRY_INTERVAL` | `1s` | Default reporting interval |
| `BATCH_MAX_ITEMS` / `BATCH_MAX_BYTES` / `BATCH_MAX_WAIT` | `500` / `256KB` / `1s` | Flush rules |
| `RING_HIGH` / `RING_LOW` / `RING_TELEMETRY` | `50000` / `10000` / `600` | Ring sizes |
| `RING_LOW_DEBUG_PCT` | `80` | The low-priority ring refuses DEBUG above this percentage full |
| `RETRY_BACKOFF_BASE` / `RETRY_BACKOFF_MAX` | `250ms` / `30s` | Retry backoff: full jitter, doubling from the base up to the maximum |
| `COMMAND_POLL_WAIT` | `25s` | How long each command long-poll waits (the server reads the same setting) |
| `COMMAND_DEDUP_IDS` / `COMMAND_DEDUP_TTL` | `1000` / `10m` | The recent command IDs each agent remembers, so a command delivered again runs once |
| `COMMAND_OUTBOX_SIZE` | `1000` | Unconfirmed command reports each agent keeps (the report outbox) |
| `SIM_SEED` | `42` | Seed for all randomness |
| `CONTROL_ADDR` | `:9090` | Control API address |

`WARNING_AT_START` (default `drn-0007,drn-0013,drn-0021`) lists drones that start in the middle of a breach episode. They match the Warning drones in the seed data, so the live feed agrees with the seeded alerts from the first second.

## Testing

The edge tests prove three things: decoding matches the C header, buffers drop the right things, and retries never lose or duplicate work.

| Test | Checks |
| --- | --- |
| Decoder golden files | Records produced by the real C generator decode to the expected JSON, field by field |
| Layout tests (cgo) | The committed `layout_gen.go` is current with `kernel_log.h`: record size, field offsets and sizes, message length and level values all match, and layouts the decoder cannot read are refused |
| C unit tests (AddressSanitizer, UBSan) | The generator's templates, level mix and control channel behave as specified, with no memory errors |
| Fleet resource check | With every drone on the C generator, the simulator's memory, CPU and process count stay within laptop limits (recorded in E5.8) |
| Decoder fuzzing (`go test -fuzz`) | Random bytes never panic the decoder; bad levels become `UNKNOWN` |
| Ring properties | With room left, no ERROR/CRITICAL is ever dropped; DEBUG is refused above 80%; every drop is counted |
| Shipper vs. `httptest` server | `429` with `Retry-After`, `503`, timeouts and malformed-batch `400` each lead to the documented action; retries resend identical bytes and `batch_seq` |
| Command dedup | The same `command_id` delivered three times runs once and reports the same result three times; expired commands fail |
| Chaos replay | With a fixed `SIM_SEED`, the flaky scenario yields the same sequence of drops, duplicates and reorderings |
| Race detector | All of the above pass under `go test -race` |
