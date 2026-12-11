# Central Server — Ingestion, State & Streaming Design

Dec 7, 2026

## Purpose and boundaries

The central server is the system's single source of truth. It turns messy, repeated, out-of-order input from drones into one consistent view of the fleet, its alerts and its commands, and streams that view to dashboards. It is one Go process; how it fits into the whole is described in the [high-level design](01-high-level-design.md).

|  | Central server |
| --- | --- |
| Inputs | Ingest batches and command results from agents ([edge layer design](02-edge-layer.md)); operator actions from the dashboard |
| Outputs | Live streams and REST responses for the dashboard ([web dashboard design](05-web-dashboard.md)); commands for agents; rows in PostgreSQL ([data layer design](04-data-layer.md)) |
| Owns | Validation, dedup, ordering, fleet state, presence, the alert engine, the command lifecycle, live fan-out |
| Does not own | How drones behave or buffer; how the dashboard renders |

## Module layout

The rules (alerts, command states, ordering) live in packages with no I/O. Thin adapters around them handle HTTP, WebSocket and SQL, so every rule can be unit-tested without a network or a database.

| Package | Responsibility | Does I/O |
| --- | --- | --- |
| `cmd/server` | Wiring, config, graceful shutdown | — |
| `internal/ingest` | `POST /v1/ingest`: size limits, gunzip, validation, routing to shards | HTTP |
| `internal/shard` | Worker goroutines that own drone state; run dedup, ordering, presence and alerts | No |
| `internal/fleet` | Drone state model and ordering rules | No |
| `internal/alerts` | Rule config and the alert state machine | No |
| `internal/commands` | Command state machine, long-poll delivery, timeout sweeper | HTTP + SQL |
| `internal/stream` | WebSocket broker: subscriptions, filters, per-client buffers | WebSocket |
| `internal/api` | Dashboard REST endpoints | HTTP |
| `internal/store` | Repositories, migrations, batched writer | SQL |
| `internal/seed` | Loads the demo data on first start; `GET /v1/seed` tells the simulator where the seeded history starts | SQL, HTTP |
| `internal/obs` | Metrics, structured logs, health checks | HTTP |

Dependencies point inwards: `shard` uses `fleet` and `alerts`; adapters use `shard`; nothing in `fleet` or `alerts` imports an adapter.

## Ingestion API

`POST /v1/ingest` accepts one drone's batch and returns as soon as the batch is queued with that drone's shard. Under overload it says so with `429`, and it never blocks the caller.

**Request.** `Content-Type: application/json`, `Content-Encoding: gzip`, body as in the high-level design. One batch always belongs to one drone.

**Steps**

1. Reject bodies over 1 MB compressed. Decompress through a 16 MB limit, so a gzip bomb cannot exhaust memory.
2. Decode and validate: `v` supported, `drone_id` well formed, `boot_id` a UUID, `firmware_ver` present, `home_location` in range, `seq` present, levels known, numbers in range (battery 0–100, location.lat −90–90, location.lon −180–180, and so on). Invalid items are dropped and counted; if the envelope itself is invalid, the whole batch gets `400`.
   Logs and frames must also be timestamped inside what the server takes, by its own clock at arrival: at most `CLOCK_SKEW_MAX` (5 min) ahead and no older than `TELEMETRY_RETENTION`. Others are dropped and counted as clock skew, by reason (`future` or `too_old`), and the shard worker writes a clock skew log for the drone (below). `CLOCK_SKEW_MAX` may be at most `PARTITIONS_AHEAD` − 1 hours (checked at start-up), so a telemetry frame that passes always has a partition. A log older than `LOG_RETENTION` (but newer than `TELEMETRY_RETENTION`) passes ingest and is dropped and counted by the database writer ([data layer design](04-data-layer.md#write-paths-and-idempotency)).
3. Pick the shard: `fnv32a(drone_id) % SHARD_COUNT`.
4. Try to put the batch on that shard's inbox without waiting. If the inbox is full, answer `429` with `Retry-After: 1`.
5. Answer `202 Accepted`.

| Status | Meaning | Agent does |
| --- | --- | --- |
| `202` | Queued, or a known duplicate | Commit the items |
| `400` | Envelope invalid | Drop the batch, log CRITICAL |
| `413` | Body too large | Drop the batch, log CRITICAL (cannot happen with 256 KB batches) |
| `429` | Shard inbox full | Back off, resend the same batch |
| `503` | Shutting down, or database writes backed up | Back off, resend the same batch |

**Trade-off: acknowledge on enqueue.** `202` is sent before the batch reaches the database. If the server crashes in that moment, up to about one second of queued data is lost. Acknowledging only after the database commit would close that gap, but it would tie every agent's latency to database latency. For telemetry, the faster answer is the better trade.

## Concurrency model

Each drone belongs to exactly one shard worker goroutine, and only that goroutine ever changes the drone's state. Ordering per drone is therefore automatic, and drone state needs no locks.

- **Shards.** `SHARD_COUNT` workers (default 32). Each owns a `map[droneID]*DroneState` and reads one bounded inbox (capacity 256 batches).
- **What runs in the worker.** Batch dedup, item dedup, ordering, live-state updates, alert evaluation, presence sweeps (its own 1 s ticker in the same `select`), and operator acknowledgements, which arrive as messages too.
- **Reads without locks.** After each change, the worker stores an immutable `DroneView` copy behind an `atomic.Pointer`. REST handlers and the broker read those copies and never touch the live state.
- **Outputs never block the worker.** Rows go to the database writer's bounded queue, and events go to the broker with a non-blocking send. A slow database or a slow client cannot stall ingestion.
- **Database writer.** One goroutine per table group collects rows and flushes them with `COPY` every 200 ms or 5,000 rows. When its queue is full, it sheds DEBUG/INFO log rows first and counts them.
- **Commands** run outside the shards. They are low-volume and the database is their source of truth.
- **Shutdown.** On `SIGTERM` the server stops accepting batches (`503`), lets the shards drain their inboxes, flushes the writer and closes WebSockets with code 1001, all within 10 s.

At 1,000 drones and 1 Hz, each of the 32 shards handles about 31 frames per second. That leaves a lot of headroom before a shard becomes the bottleneck.

## Idempotency and ordering

Every frame is either a duplicate, history only, or the new current state. Only the third kind can move live state or alerts, so repeats and stragglers never cause a state change.

**Three layers of dedup**, cheapest first:

1. **Batch.** The worker remembers each drone's last accepted `(boot_id, batch_seq)`. An exact repeat is answered `202` and skipped whole.
2. **Item.** A per-drone LRU of the last 2,048 `(boot_id, seq)` keys per stream catches duplicates inside reshuffled batches.
3. **Database.** Unique indexes with `ON CONFLICT DO NOTHING` catch anything that slips past memory, for example after a restart.

**Classifying a telemetry frame**

```go
func (d *DroneState) classify(f Frame, now time.Time) Class {
    if d.seen.Contains(f.Key()) {
        return Duplicate // dropped
    }
    newer := f.BootID == d.Latest.BootID && f.Seq > d.Latest.Seq ||
        f.BootID != d.Latest.BootID && !d.oldBoots.Has(f.BootID) && f.Timestamp.After(d.Latest.Timestamp)
    if !newer {
        return HistoryOnly // stored, charted, never applied
    }
    if now.Sub(f.Timestamp) > staleAfter { // default 30 s
        return CurrentButStale // becomes latest state; skips alert evaluation
    }
    return Current // becomes latest state and is checked by the alert engine
}
```

- A new `boot_id` with a newer timestamp means the agent restarted. The old boot is added to `oldBoots`, so its late frames become history only.
- **Stale frames** usually come from a backlog after a reconnect. They bring the latest state up to date, but they do not open or resolve alerts: an overheating episode that ended 3 minutes ago should not page anyone now.
- **Logs** are never reordered. They are deduplicated, stored and streamed in arrival order with their own `timestamp`, plus `late: true` when they are older than `staleAfter`, so the dashboard can mark them.

**Clock skew log.** When ingest dropped some of a batch's items for their timestamps, the shard worker writes a CRITICAL log for that drone, at most once per drone per `CLOCK_SKEW_LOG_INTERVAL` (1 h): source `server`, the message "clock skew: timestamps rejected", then the boot and, for each reason present, how many items and one example timestamp ("timestamps ahead of server time" or "older than the retention window"), and the server's time. Two such logs of one boot share `seq = -2` but differ in timestamp, so both are stored and streamed; server logs never pass the agents' per-drone duplicate filter. It is keyed by the batch's `boot_id` with `seq = -2`, its own reserved value, so it never shares a key with the restart marker (`seq = -1`) written for the same batch; it is timed by the server's clock and stored and streamed like any other log. Items older than `TELEMETRY_RETENTION` count too, so a backlog held through an outage longer than that raises it as well. A drone whose clock was reset, for example to 1970 by a reboot, would otherwise look like a drone whose state silently stopped changing.

**Restart marker.** When a drone's `boot_id` changes, the shard worker writes a WARN log for that drone. It has source `server`, the old and new boot IDs, and the message "drone restarted: data buffered before the restart may be lost". It is stored and streamed like any other log, so operators see it in the live log view and the Drone Inspector. Its key uses the new `boot_id` with `seq = -1`, a value agents never use. A boot takes over a drone's state only once (a boot left behind is history only), so however often the server sees the new boot, it writes one marker; and the drone's row is written at once with the new boot, so a server restarted soon after does not mark it again. A restart is detected from frames: a new boot heard from only through logs is marked when its first frame takes over. The agent can't report this loss itself, because its buffers and counters are gone after the restart.

## Presence: offline detection and reconnect

A drone is Offline when the server has received nothing from it for `OFFLINE_AFTER` (default 10 s, about 10 missed reports). Any accepted batch brings it back Online.

- **Clock.** Presence uses the server's receive time only. A drone with a wrong clock is still judged correctly.
- **Sweep.** Each shard worker checks its own drones every `PRESENCE_SWEEP_INTERVAL` (1 s). A drone that goes quiet is marked Offline within `OFFLINE_AFTER` + `PRESENCE_SWEEP_INTERVAL`.
- **Back online.** The first accepted batch after a silence flips the drone to Online, even if that batch is all backlog. The drone is clearly reachable again.
- **State on reconnect.** Backlog frames are classified as usual. History fills in, the latest state catches up, and stale frames skip alerts. Alerts that were open before the silence stay open until fresh telemetry clears them.
- **Every flip** writes `status` and `last_seen_at` to the `drones` table and publishes a fleet delta.
- **Drone rows.** The first batch the server sees from a drone creates its row from the batch's `firmware_ver` and `home_location` (`INSERT … ON CONFLICT DO NOTHING`, so seeded drones keep their rows). The home base is never written again; a new `firmware_ver` is written when it changes, unless it comes from a boot the drone has left. The latest frame and location are written at most every `DRONE_ROW_INTERVAL`, on a batch or on the worker's own ticker when a drone falls quiet, and at shutdown; a drone's new boot is written at once, so a server restarted from the row does not see the restart again.
- **Server restart.** Workers reload each drone's last state, open alerts and boot info (the boots it has left, stored with its latest frame, so their late frames stay history) from the database, and mark every drone `UNKNOWN`. A crash (`kill -9`) needs nothing more: pending commands live in the database, and the partial unique index keeps an alert still breaching from opening twice. Each drone becomes Online on its first batch, or Offline after `OFFLINE_AFTER`. A restart never makes the whole fleet look dead or alive by mistake. The one exception is the start that writes the demo seed: its Offline drones (`drn-9001` … `drn-9010`) start Offline, so the dashboard shows them at once; every later start treats them like any other drone.

Offline is a drone status, not an alert, so the alert feed only ever lists telemetry breaches. A "drone offline" alert rule could be added to the same engine later.

## Alert engine

Each drone has at most one open alert per rule. Repeated breaches update that alert, an operator can acknowledge it, and it resolves by itself once readings are safe again.

```mermaid
stateDiagram-v2
  [*] --> Active: a fresh frame meets the breach threshold (after `for`, if set)
  Active --> Active: another breaching frame updates last, peak and count
  Active --> Acknowledged: operator acknowledges
  Acknowledged --> Acknowledged: breaching frames keep updating it
  Active --> Resolved: a fresh frame meets the clear threshold
  Acknowledged --> Resolved: a fresh frame meets the clear threshold
  Resolved --> [*]
```

**Rules** live in `alerts.yaml`. Each rule has a breach threshold and a separate, safer clear threshold (hysteresis), so a value hovering at the line cannot open and close an alert every second.

```yaml
rules:
  - id: low_battery
    metric: battery_pct
    breach: "< 20"
    clear: ">= 25"
    severity: WARN
  - id: motor_overheat
    metric: motor_temp_c
    breach: "> 85"
    clear: "<= 80"
    severity: CRITICAL
  - id: weak_signal
    metric: signal_dbm
    breach: "< -100"
    clear: ">= -95"
    for: 5s      # must persist 5 s before opening
    severity: WARN
```

**Evaluation**

- Runs inside the drone's shard worker, on `Current` frames only. Duplicates, history and stale frames never move an alert.
- An open alert records `opened_at`, `last_value`, `peak_value`, `last_breach_at` and `breach_count`.
- Updates to an open alert are written at once, but published at most every `ALERT_PUBLISH_INTERVAL` (5 s) per alert; the newest held back goes out once due. State changes (opened, acknowledged, resolved) are published immediately.
- Acknowledging goes through the same shard worker as a message, so it can never race with telemetry for that drone.
- In the database, a partial unique index on `(drone_id, rule)` for open alerts makes a duplicate impossible, even after a restart.

## Command service

A command stays Pending until the agent confirms receipt, then Delivered until the agent reports a result. It becomes Timed Out if neither happens before its deadline. Once a command reaches a final state, it never changes again. The database's clock (`now()`) sets every command time and decides every deadline, so the report updates and the sweeper always agree on whether one has passed.

```mermaid
stateDiagram-v2
  [*] --> Pending: POST /api/drones/{id}/commands (202)
  Pending --> Delivered: the agent reports `received`
  Pending --> Completed: result reported (the receipt was lost)
  Pending --> Failed: result reported (the receipt was lost)
  Pending --> TimedOut: the sweeper finds `expires_at` passed
  Delivered --> Completed: the agent reports `completed`
  Delivered --> Failed: the agent reports `failed`
  Delivered --> TimedOut: the sweeper finds `expires_at` passed
  Completed --> [*]
  Failed --> [*]
  TimedOut --> [*]
  note right of TimedOut: a report after the deadline is kept as `late_result`; the state stays
```

**Lifecycle**

1. **Create.** `POST /api/drones/{id}/commands` validates the type and parameters, inserts a `PENDING` row with `created_at = now()` and `expires_at = now() + COMMAND_TIMEOUT`, publishes it, and answers `202`. Commands to an Offline drone are accepted; the dashboard warns that they may time out.
2. **Deliver.** The agent's long-poll returns the drone's unexpired `PENDING` commands, oldest first, at once if there are any; otherwise it waits up to `wait` (at most `COMMAND_POLL_MAX_WAIT`; `COMMAND_POLL_WAIT` if not given) and answers with an empty list. A new command wakes a waiting long-poll through an in-memory signal channel per drone. When shutdown begins, waiting long-polls answer at once with an empty list, so they never hold it up. Handing a command out does *not* change its state: on a flaky network the response can be lost, so only the agent's `received` report counts.
3. **Report.** The agent's result posts move the command forward with guarded updates, and only before its deadline. A repeat or a late result matches zero rows and changes nothing.
4. **Sweep.** Every `COMMAND_SWEEP_INTERVAL` (1 s), open commands whose `expires_at` has come become `TIMED_OUT`.

```sql
-- receipt
UPDATE commands SET status = 'DELIVERED', delivered_at = now()
 WHERE command_id = $1 AND drone_id = $2 AND status = 'PENDING'
   AND expires_at > now();

-- result (receipt may have been lost, so PENDING is allowed too)
UPDATE commands SET status = $3, finished_at = now(), result = $4
 WHERE command_id = $1 AND drone_id = $2 AND status IN ('PENDING', 'DELIVERED')
   AND expires_at > now();

-- timeout sweeper
UPDATE commands SET status = 'TIMED_OUT', finished_at = now()
 WHERE status IN ('PENDING', 'DELIVERED') AND expires_at <= now()
 RETURNING …;
```

A report that matches zero rows changes nothing. If it repeats what already happened (the same report again, or a receipt after the result) it is only counted as a repeat. Otherwise it is a late result: it came after the deadline (even if the sweeper has not timed the command out yet) or after the command ended otherwise (Timed Out, or finished with the other result). A late result is stored in `late_result` with the time it came (`received_at`), counted in `command_late_results_total`, and published with the command, so the command panel can say "drone reported completed 0.4 s after the deadline". A repeat publishes the command again as it stands (its first copy's move may have committed with the answer lost), and a late result is kept, counted and published once, however many copies arrive; a receipt never replaces a kept result. Either way the agent gets `200`, so it stops sending it; a report for a command its drone does not have gets `404`. The direct post's body is a report with the format version, `{"v": 1, "command_id", "state", "timestamp", "detail"}`. Every successful transition is published on the `commands` stream.

**Two routes for reports.** Agents post command reports directly, and also repeat any unconfirmed reports in their ingest batches (`command_reports`). Once the batch's items are taken, the ingest handler passes those to the command service, which applies them in order with the same guarded updates. A report on a command the drone does not have is skipped and counted. If the database fails midway (or takes longer than `API_DB_TIMEOUT`), the handler stops there, so a database outage never holds up the drone's live state: the `202` says how many reports were applied, `{"v": 1, "command_reports_applied": 2}`, and the agent keeps the rest in its outbox for the next batch. A report that arrives by both routes is therefore applied once. The high-level design's command path explains why agents send both.

## WebSocket broker

One connection per browser tab carries every live stream that tab subscribes to. The server filters before sending, and a slow tab only ever hurts itself.

**Streams**

| Stream | Content | Rate control | If the client falls behind |
| --- | --- | --- | --- |
| `fleet` | Drone status, battery and alert-count deltas, plus a fleet summary (counts) every `FLEET_SUMMARY_INTERVAL` (1 s) | Coalesced: every `FLEET_DELTA_INTERVAL` (250 ms), only the newest change per drone | Send `resync`; the client reloads `/api/drones` |
| `alerts` | Alert opened, updated, acknowledged, resolved | None needed (low volume) | Send `resync`; the client reloads `/api/alerts` |
| `commands` | Command state transitions | None needed (low volume) | Send `resync` |
| `logs` | Log lines matching the filter | Max 200 per second per subscription (`WS_LOG_RATE`): the first 200 of each one-second window, so a storm shows one "lines skipped" divider a second, not one between every two lines | Skip lines; send `skipped` with a count |
| `telemetry` | Every accepted frame of one drone (Drone Inspector), late ones included, each with `class`: `current`, `stale` or `history` (the shard's classification). Duplicates are never streamed | One drone only | Skip frames |

A drone's state on the `fleet` stream is `{"kind": "drone", "drone_id", "status", "flight_status", "battery_pct", "motor_temp_c", "open_alerts", "worst_severity", "last_seen_at", "version"}`, where `open_alerts` counts its Active and Acknowledged alerts, `worst_severity` is the most severe of them (`CRITICAL` or `WARN`; absent with none) and `version` is its view's `updated_at` (UTC wall time), strictly increasing per drone, for the dashboard's version checks. Each interval's changes go to a fleet subscription without a filter as one event, `{"kind": "drones", "drones": [ … ]}`, in drone order, so a tick in which the whole fleet changed still costs a client one buffer slot; a subscription with a `drone_id` filter gets that drone's state alone. `{"kind": "summary", "total", "online", "offline", "unknown", "open_alerts", "unacknowledged_alerts", "at"}` is the fleet's counts, sent to subscriptions without a filter: `open_alerts` counts Active and Acknowledged alerts, `unacknowledged_alerts` the Active ones.

An alert change on the `alerts` stream is `{"kind": "alert", "event", "alert_id", "drone_id", "rule", "severity", "status", "opened_at", "acknowledged_at", "resolved_at", "first_value", "last_value", "peak_value", "breach_count", "last_breach_at", "version"}`, where `event` is `opened`, `updated`, `acknowledged`, `resolved` or `replaced` (an alert merged into the open alert the database already held for its drone and rule, after its insert met that one: clients drop it, and the other's update follows), and `version` (server time) strictly increases per alert, for the same version checks; `GET /api/drones/{id}` lists a drone's open alerts in this shape, without `kind` and `event`.

State streams send `resync` instead of silently dropping, because a lost state change would leave the dashboard wrong. Logs and telemetry can safely skip, because the next message carries fresh information.

**Protocol** (JSON text frames)

```json
// client → server
{"type": "subscribe", "sub": "s1", "stream": "logs",
 "filter": {"drone_id": "drn-0042", "severity": ["WARN", "CRITICAL"], "source": "kernel"}}
{"type": "unsubscribe", "sub": "s1"}

// server → client
{"type": "event", "sub": "s1", "stream": "logs", "seq": 18233, "data": { /* log line */ }}
{"type": "skipped", "sub": "s1", "stream": "logs", "seq": 18234, "count": 312}
{"type": "resync", "sub": "s2", "stream": "fleet", "seq": 18235}
{"type": "error", "sub": "s3", "seq": 18236, "code": "telemetry_requires_drone_id", "message": "…"}
{"type": "heartbeat", "seq": 18237}
```

Events and markers name their subscription and its stream. `drone_id` narrows any stream; `severity` and `source` apply to `logs` only. `telemetry` is one drone per subscription (the Drone Inspector). Subscribing again with a `sub` already in use replaces that subscription.

- **Refused subscriptions.** A subscribe the server cannot serve is answered with an `error` message for that `sub`, with a stable `code` and a `message`, and the connection and its other subscriptions carry on: `unknown_stream`, `filter_not_supported` (`severity` or `source` off `logs`), `unknown_severity`, `telemetry_requires_drone_id`, `too_many_subscriptions` (more than `WS_MAX_SUBSCRIPTIONS`, 64; replacing an existing `sub` does not count). An error for a `sub` means that `sub` is not subscribed: a refused resubscribe ends the subscription it would have replaced. The error goes out before any queued event; client text it quotes is clipped to 64 bytes. A client that lets `WS_MAX_SUBSCRIPTIONS` errors pile up unread is closed with 1008. The dashboard shows the error on that subscription's view and does not retry.
- **Protocol violations.** Only a message that cannot be attributed to a subscription closes the connection, with status 1008 and the reason: not JSON, an unknown message type, a missing or overlong `sub`.
- **Heartbeat.** Every `WS_PING_INTERVAL` (15 s), next to the protocol ping, the server sends `{"type": "heartbeat"}`. Browsers cannot see pings, so the dashboard uses heartbeats, like any message, to tell a quiet connection from a dead one.

`seq` increases by one per message on each connection. The connection's writer goroutine assigns it at send time, so it is gapless for everything actually sent: events, `skipped`, `resync`, `error` and `heartbeat` messages alike. Dropped messages do not use a `seq` number; every drop is reported instead, by `skipped` (logs, telemetry) or `resync` (fleet, alerts, commands):

- **`skipped` (logs, telemetry) waits its turn.** A drop adds to its subscription's pending count. Once the send buffer has drained to half full (checked each time the writer takes a message, and when the subscription's next event arrives), the marker is put at the end of the queue: behind the events already queued, ahead of any newer event of that subscription. It never waits for a new event to be published. Waiting for half the buffer rather than the first free slot matters under sustained overload: each marker is then followed by up to half a buffer of events, instead of the client receiving markers only. Until the marker is queued, newer events of that subscription are dropped and added to its count. The log view's "N lines skipped" divider therefore sits exactly where the drop happened: between the last line queued before it and the first line after it.
- **`skipped`** reports the drops since that subscription's previous marker. One gap may be reported by several markers; their counts add up to the number of dropped messages.
- **`resync` (fleet, alerts, commands) jumps the queue.** The drop sets a pending flag and wakes the writer (a one-slot notify channel), which sends pending resyncs before any queued event, as soon as it can send, so a quiet stream never delays one. Older state events still queued arrive after it; they are harmless, because the client's version checks keep them from overwriting the snapshot it reloads.
- **`resync`** coalesces while pending (one flag, not a count). Several resyncs for one burst of drops are allowed, since reloading twice is harmless, but there is never a drop without a resync after it.

A `seq` gap on the client therefore means an unreported loss, which should never happen; the client treats it as a safety net and reloads over REST.

**Inside the broker**

- Subscriptions are indexed by stream, then by `drone_id` (or "all"). Publishing touches only the matching subscribers, not every client.
- Each client has a reader goroutine, a writer goroutine and a send buffer of 1,024 messages. Publishing is always `select { case ch <- m: default: … }`, so it never waits.
- Ping every `WS_PING_INTERVAL` (15 s); the server closes a connection after two missed pongs. One write may take at most `WS_WRITE_TIMEOUT` (10 s).
- Library: `github.com/coder/websocket`, which is context-aware and handles concurrent writes safely.

## Dashboard REST API

REST serves snapshots, history and operator actions; WebSocket only carries what changes after that. Every live view loads over REST first, then subscribes.

| Method and path | Purpose | Notes |
| --- | --- | --- |
| `GET /api/fleet/summary` | Counts: total, online, offline, unknown, open alerts (Active and Acknowledged) and unacknowledged (Active) alerts | Read from shard views, no SQL |
| `GET /api/drones?status=&q=&has_alert=&bbox=&cursor=` | Filterable drone list, sorted by worst open-alert severity (`CRITICAL`, `WARN`, none), then open alerts (most first), then drone ID, as the Fleet Dashboard shows it; each drone has the fleet stream's drone shape | Cursor pagination, `API_PAGE_SIZE` (100) per page. The cursor is a position in that order (the three keys of the page's last drone), not a drone, so the drone it was taken from changing does not move it. Another drone whose alerts change between pages can cross it: listed twice (it got better) or missed (it got worse). The dashboard keeps a drone listed twice once, by version; a missed drone arrives with its next fleet delta, which carries every field the list shows; and if the list holds a different number of drones than the summary's total for `NEXT_PUBLIC_FLEET_RECONCILE_MS` (5 s), it reloads |
| `GET /api/drones/{id}` | One drone's latest state and open alerts |  |
| `GET /api/drones/{id}/telemetry?metric=&from=&to=&bucket=` | History for charts | `metric` is `battery_pct`, `motor_temp_c` or `signal_dbm` (as the alert rules name them); the range defaults to the last hour. Averaged into time buckets server-side with `date_bin`, at most 500 points: the bucket asked (default 10 s raw, 1 min rollup) moves up to a round size when the range needs it. A range starting no earlier than the hour `TELEMETRY_RETENTION` (6 h) back reads raw telemetry (upkeep keeps that hour's partition whole), so a "last 6 h" chart reads raw even when sent a moment early; any other reads `telemetry_1m`. Each point has the average, the `min` and `max` (left out for a bucket of rollup minutes stored before the rollup kept that extreme) and the `samples` it averages, so the chart can fold live frames into it; buckets without data are left out, so offline periods are gaps |
| `GET /api/logs?drone_id=&severity=&source=&before=&limit=` | Older log lines (INFO and up; DEBUG is never stored), to backfill the live view | Newest first; `severity` is a list of levels; `limit` 200 by default, at most `API_LOG_LIMIT_MAX` (1000); a full page carries `next_before`, which continues after its last line without skipping or repeating lines that share a timestamp; a plain RFC 3339 time also works as `before` |
| `GET /api/alerts?status=active,acknowledged&cursor=` | The alert feed; `status` takes `active`, `acknowledged` and `resolved` (default the first two) | Open alerts come from snapshots each shard publishes of its drones' open alerts (an immutable copy swapped atomically, like a drone's view): no SQL, no message to a worker, with versions, and always in agreement with the summary's counts. All of them come in one answer, most severe then newest first, with no cursor (at most a few hundred). Resolved alerts come from the database through `alerts (status, opened_at DESC)` after them, newest opened first, `API_PAGE_SIZE` at a time; `next_cursor` continues them |
| `POST /api/alerts/{id}/ack` | Acknowledge an alert | `200` with the alert, including when already acknowledged; `409` if already resolved; `404` if there is no such alert. It goes through the drone's shard worker as a message, waiting at most `API_DB_TIMEOUT` (else `503`); when it answers, the feed and the summary already show it |
| `POST /api/drones/{id}/commands` | Send a command: `{"type": "RETURN_TO_BASE"}` or `{"type": "SET_REPORTING_INTERVAL", "params": {"interval_ms": 5000}}` (200 to 60,000) | `202` with the Pending command and its URL in `Location`; `Idempotency-Key` header respected (a repeat answers `202` with the first command as it stands, and publishes it again, in case the first answer was lost); `400` for an unknown type or bad parameters; `404` for a drone that has never reported; `503` with `Retry-After: 1` for one whose row is not written yet |
| `GET /api/drones/{id}/commands?limit=20` | Recent commands for the Inspector, newest first | `limit` 20 by default, at most `API_PAGE_SIZE` |
| `GET /api/commands/{id}` | One command as it stands | `404` if there is no such command |

- Errors use `application/problem+json` (RFC 9457) with a stable `type` (`urn:drone-telemetry:problem:invalid-parameter`, `drone-not-found`, `not-found`, `method-not-allowed`, `unavailable`), so the dashboard can show a clear message.
- The OpenAPI spec is served at `/api/openapi.json`; the handler tests check every response against it.
- The dashboard's origins (`WS_ALLOWED_ORIGINS`) may call the API from the browser (CORS).
- `POST /commands` honours an `Idempotency-Key` header. A double click or a browser retry returns the first command instead of sending two.

`GET /api/alert-rules` returns the loaded rules with their breach and clear thresholds. The Drone Inspector draws its chart lines from it, so they always match the alert engine.

`bbox=minLon,minLat,maxLon,maxLat` answers "which drones are in this area right now?". It reads each drone's latest location from the `drones` table through a spatial index, so positions are at most 5 s old (details in the [data layer design](04-data-layer.md#read-paths-and-indexes)).

## Configuration and observability

Every limit in this doc is configurable, and every drop, duplicate or backlog it mentions is counted in a metric.

| Variable | Default | Meaning |
| --- | --- | --- |
| `DATABASE_URL` | `postgres://…@postgres:5432/fleet` | Connection string |
| `DB_MAX_CONNS` | `20` | Connections in the pool |
| `DB_FLUSH_INTERVAL` / `DB_FLUSH_ROWS` | `200ms` / `5000` | The database writer flushes at whichever comes first |
| `DB_QUEUE_ROWS` | `50000` | Rows queued per table before INFO log rows, then new rows, are shed |
| `TELEMETRY_RETENTION` / `LOG_RETENTION` | `6h` / `2h` | How long raw telemetry and logs are kept; older partitions are dropped |
| `PARTITIONS_AHEAD` / `PARTITION_UPKEEP_INTERVAL` | `3` / `5m` | Hourly partitions made ahead of time, and how often upkeep runs (under 1h) |
| `PARTITION_LOCK_TIMEOUT` | `2s` | How long upkeep waits for a table lock before leaving the work to the next pass |
| `ROLLUP_INTERVAL` / `ROLLUP_WINDOW` / `ROLLUP_RETENTION` | `60s` / `3m` / `168h` (7 days) | How often `telemetry_1m` is recomputed, how many recent minutes each pass recomputes (at least `ROLLUP_INTERVAL` + 1m), and how long its rows are kept |
| `EVENT_RETENTION` / `EVENT_RETENTION_INTERVAL` | `720h` (30 days) / `24h` | How long Resolved alerts and finished commands are kept after they end, and how often (and at start-up) older ones are deleted; open alerts are never deleted |
| `HTTP_ADDR` | `:8080` | One port for agent, REST and WebSocket traffic |
| `INGEST_MAX_BODY_BYTES` / `INGEST_MAX_DECOMPRESSED_BYTES` | `1MB` / `16MB` | Largest ingest body as sent (gzipped), and once decompressed |
| `CLOCK_SKEW_LOG_INTERVAL` | `1h` | Least time between two clock skew logs of one drone |
| `CLOCK_SKEW_MAX` | `5m` | How far ahead of the server's clock a log or frame timestamp may be; one older than `TELEMETRY_RETENTION` is dropped too. At most `PARTITIONS_AHEAD` − 1 hours |
| `SHARD_COUNT` / `SHARD_INBOX` | `32` / `256` | Shard workers and inbox capacity |
| `OFFLINE_AFTER` / `PRESENCE_SWEEP_INTERVAL` | `10s` / `1s` | Silence before Offline, and how often each shard looks for silent drones |
| `STALE_AFTER` | `30s` | Age past which a frame skips alerts |
| `DEDUP_KEYS` | `2048` | `(boot_id, seq)` keys each drone remembers per stream for item dedup |
| `DRONE_ROW_INTERVAL` | `5s` | Least time between writes of a drone's latest frame and location to its row |
| `COMMAND_TIMEOUT` | `30s` | Deadline to reach a final state |
| `COMMAND_SWEEP_INTERVAL` | `1s` | How often the timeout sweeper runs |
| `COMMAND_POLL_WAIT` / `COMMAND_POLL_MAX_WAIT` | `25s` / `60s` | How long an agent's long-poll waits without a `wait`, and the longest `wait` it may name; each of its database queries takes at most `API_DB_TIMEOUT` |
| `ALERT_RULES_FILE` | `/config/alerts.yaml` | Alert rules |
| `ALERT_PUBLISH_INTERVAL` | `5s` | Least time between two published updates of one open alert |
| `WS_CLIENT_BUFFER` / `WS_LOG_RATE` | `1024` / `200/s` | Per-client buffer, and the log lines one `logs` subscription is sent per second (the first that many of each one-second window; the rest are reported as `skipped`) |
| `WS_PING_INTERVAL` / `WS_WRITE_TIMEOUT` | `15s` / `10s` | How often each dashboard client is pinged (two missed pongs close it), and how long one write to it may take |
| `WS_MAX_SUBSCRIPTIONS` | `64` | Subscriptions one connection may hold |
| `API_LOG_LIMIT_MAX` | `1000` | The most lines one page of `GET /api/logs` returns |
| `HEALTH_CHECK_INTERVAL` | `2s` | How often `/readyz` pings the database, each ping allowed as long; also how long a shard worker may be on one message |
| `DB_WRITE_LAG_MAX` | `10s` | How long the oldest row the database writer holds may have waited (since it was received) before `/readyz` reports degraded |
| `PPROF_ADDR` | `:6060` | The debug port serving `pprof`; empty for none |
| `API_PAGE_SIZE` / `API_DB_TIMEOUT` | `100` / `5s` | Drones per page of `GET /api/drones`, and the time a dashboard request's database query (an area search) may take before it answers `503` |
| `FLEET_DELTA_INTERVAL` / `FLEET_SUMMARY_INTERVAL` | `250ms` / `1s` | How often the fleet stream carries each changed drone's newest state, and the fleet's counts |
| `SEED` | `true` | Load demo data when the database is empty |

**Metrics** (Prometheus, at `/metrics`)

- Ingest: `ingest_batches_total{result}`, `ingest_items_total{kind,result=accepted|duplicate|history|stale|invalid}`, `ingest_clock_skew_items_total{reason=future|too_old}`
- Shards: `shard_inbox_depth`, `shard_process_seconds`
- Database writer: `db_write_lag_seconds`, `db_rows_shed_total{table}`, `db_rows_out_of_range_total{table}` (rows no partition holds)
- Presence and alerts: `drones{status}`, `alerts_open{rule}`, `alert_transitions_total{from,to}`
- Commands: `commands_total{state}`, `command_late_results_total`
- WebSocket: `ws_clients`, `ws_skipped_total{stream}`, `ws_resyncs_total`
- Edge (reported in batches): `agent_logs_dropped_total{level}`
- Also: `ingest_duplicate_batches_total`, `ingest_command_reports_total{outcome}`, `db_rows_total{table,result=written|duplicate|rejected|failed}`, `db_queue_rows{table}`, `db_flush_retries_total{table}`, and the Go runtime's and process's own (`go_goroutines`, `go_memstats_*`, `process_resident_memory_bytes`). `ingest_items_total`'s `kind` is `log` or `telemetry`, and for `invalid` also `command_report` or `drop_count`; `alert_transitions_total`'s `from` is `none` for an alert opening. `db_write_lag_seconds` is the age of the oldest row the writer holds, by its receive time

**Health.** `/healthz` reports that the process is alive. `/readyz` checks the database, shard workers and writer lag, and drives the Compose health check. It answers `200 {"status": "ready"}`, or `503` with `"not ready"` (starting or shutting down) or `"degraded"` and its reasons: the database does not answer a ping (every `HEALTH_CHECK_INTERVAL`), the writer's flushes are failing or backed up, its oldest row has waited longer than `DB_WRITE_LAG_MAX`, or a shard worker has been on one message for longer than `HEALTH_CHECK_INTERVAL` (stalled). Compose's health check asks `/readyz`, so a degraded server shows as unhealthy once the check's retries run out; nothing restarts it, as live state carries on. While degraded, live state carries on in memory and ingest answers `503` once the writer's queue is full. It lets the dashboard's origins read it (as the API does), for the "Live data may be delayed" banner. It is never ready before the shards hold every drone and open alert the database had at start-up, so the alert feed is never served empty after a restart, and it turns not ready when shutdown begins. Logs are structured JSON (`log/slog`). `pprof` runs on a separate debug port, `:6060` (`PPROF_ADDR`), which Compose does not publish.

## Testing

The most important test feeds the same telemetry in a scrambled order and checks that the result matches clean, in-order delivery.

| Test | Checks |
| --- | --- |
| **Shuffle property tests** | A generated frame sequence, split across reboots, with the shards' clock within `STALE_AFTER` of it so the alert engine runs. (1) Resent batches (retries, doubles), the order otherwise kept: the alert history equals that of clean, in-order delivery, which opens and resolves at least one alert. (2) Shuffled and partly duplicated: the final drone state and the stored rows equal those from clean, in-order delivery. The alert history may differ, because a frame that arrives after a newer one is history and skips the alert engine (a breach seen only through late frames opens no alert, though it is stored and charted), but it keeps the invariants: at most one open alert per rule, every change backed by a frame that really breached or cleared, and alerts moved only by newer frames. Runs 1,000 random cases per `go test` |
| Alert state machine | Every transition in a table: open, update without duplicating, acknowledge (twice), resolve with hysteresis, re-open after resolve, stale frames ignored |
| Command state machine | Every allowed transition; late results after Timed Out change nothing; `Idempotency-Key` returns the first command |
| Presence | Silence past `OFFLINE_AFTER` gives Offline; a backlog batch gives Online; a restart gives `UNKNOWN` |
| Ingest limits | Gzip bomb, oversized body, malformed envelope, full shard inbox each give the documented status; items outside the clock window are dropped and counted, including a reboot whose new boot starts at 1970, which also gives one CRITICAL clock skew log |
| Broker | A client that never reads gets `skipped` on logs and `resync` on state streams, while a fast client on the same stream gets everything |
| API contract | Every REST handler test validates its response against the published OpenAPI spec, and ingest tests decode batches built by the agent's own encoder, so the two sides cannot drift apart |
| Seed consistency | The generated seed is identical for the same seed value, every Resolved alert matches a breach in the history, and seeding twice changes nothing |
| Integration (Testcontainers) | Unique indexes and conditional updates hold against real PostgreSQL, including after a server restart |
| Load | 1,000 drones for 10 minutes: p95 ingest-to-WebSocket under 2 s, flat memory and goroutine count |
