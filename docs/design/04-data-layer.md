# Data Layer — Storage & Schema Design

Dec 7, 2026

## Purpose and boundaries

PostgreSQL holds the system's durable history and backs up every idempotency rule with a database constraint. Live fleet state stays in the server's memory; the database is where that state is rebuilt from after a restart. The wider picture is in the [high-level design](01-high-level-design.md).

- **Only the central server connects**, through its `internal/store` package ([central server design](03-central-server.md)). Agents and the dashboard never see SQL.
- **The database is not a message bus.** Nothing polls it for live updates; those travel over WebSocket.
- **Constraints are the last line of defense.** The server deduplicates in memory first, and unique indexes catch anything that slips through, for example after a restart.

## Technology choice

Plain PostgreSQL 16, with hourly partitions for the two high-volume tables and a per-minute rollup for charts. One store covers relational state (drones, alerts, commands) and time series, which keeps the stack to one database to run, seed and test.

| Option | Strength | Why not now |
| --- | --- | --- |
| **PostgreSQL 16 (chosen)** | Constraints and conditional updates for idempotency; `COPY` for fast batch writes; everyone can run it | Retention and rollups need a little code (below) |
| TimescaleDB | Hypertables, continuous aggregates, compression | An extension the reviewer must trust; the scaling path, not the start |
| ClickHouse for logs | Very fast log search and compression | A second database for a 1,000-drone demo |
| Redis for live state | Fast shared state across servers | Only one server; in-process memory is faster and simpler |

Access is through `pgx` v5 with a pool of 20 connections. Migrations are plain SQL files applied by `golang-migrate` when the server starts.

## Schema

Seven tables. The two high-volume tables are partitioned by hour, and every idempotency rule from the server design is a key or index here.

| Table | One row per | Key | Kept for |
| --- | --- | --- | --- |
| `drones` | Drone | `drone_id` | Always |
| `telemetry` | Telemetry frame | `(drone_id, boot_id, seq, timestamp)` | 6 h |
| `telemetry_1m` | Drone per minute (averages, min, max) | `(drone_id, bucket)` | 7 days |
| `rollup_dirty` | Drone minute that got a frame too late for the rollup's window | `(drone_id, bucket)` | Until the next rollup pass |
| `logs` | Log line, INFO and above (DEBUG is live-only) | `(drone_id, boot_id, seq, timestamp)` | 2 h |
| `alerts` | Alert incident | `alert_id`; one open per `(drone_id, rule)` | 30 days |
| `commands` | Command | `command_id` | 30 days |

**Why `timestamp` is in the key.** PostgreSQL requires a partitioned table's unique key to include the partition column. A resent frame carries the same `timestamp`, so `(drone_id, boot_id, seq, timestamp)` still rejects every true duplicate.

```sql
-- Locations use PostgreSQL's built-in point type: point(lon, lat),
-- so x = longitude and y = latitude. No extension needed.

CREATE TABLE drones (
  drone_id       text PRIMARY KEY,
  firmware_ver   text NOT NULL,
  home_location  point NOT NULL,
  location       point,          -- latest known position
  location_at    timestamptz,    -- when that position was reported
  status         text NOT NULL DEFAULT 'UNKNOWN'
                 CHECK (status IN ('ONLINE', 'OFFLINE', 'UNKNOWN')),
  last_seen_at   timestamptz,
  boot_id        uuid,
  last_seq       bigint,
  latest         jsonb,          -- last applied frame and the boots left before it (old_boots), for a fast restart
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX drones_location ON drones USING gist (location);

CREATE TABLE telemetry (
  drone_id      text        NOT NULL,
  boot_id       uuid        NOT NULL,
  seq           bigint      NOT NULL,
  timestamp     timestamptz NOT NULL,
  received_at   timestamptz NOT NULL,
  location      point,
  battery_pct   real,
  signal_dbm    real,
  motor_temp_c  real,
  status        text,
  PRIMARY KEY (drone_id, boot_id, seq, timestamp)
) PARTITION BY RANGE (timestamp);
CREATE INDEX ON telemetry (drone_id, timestamp DESC);

CREATE TABLE telemetry_1m (
  drone_id     text        NOT NULL,
  bucket       timestamptz NOT NULL,
  battery_avg  real, battery_min real, battery_max real,
  temp_avg     real, temp_min    real, temp_max    real,
  signal_avg   real, signal_min  real, signal_max  real,
  samples      int NOT NULL,
  PRIMARY KEY (drone_id, bucket)
);
CREATE INDEX ON telemetry_1m (bucket);  -- retention deletes by age

-- Minutes the rollup must recompute: a frame arrived after its window passed them.
CREATE SEQUENCE rollup_dirty_mark;
CREATE TABLE rollup_dirty (
  drone_id  text        NOT NULL,
  bucket    timestamptz NOT NULL,
  mark      bigint      NOT NULL DEFAULT nextval('rollup_dirty_mark'),
  PRIMARY KEY (drone_id, bucket)
);

CREATE TABLE logs (
  drone_id      text        NOT NULL,
  boot_id       uuid        NOT NULL,
  seq           bigint      NOT NULL,
  timestamp     timestamptz NOT NULL,
  received_at   timestamptz NOT NULL,
  source        text        NOT NULL CHECK (source IN ('kernel', 'agent', 'server')),
  level         smallint    NOT NULL,   -- 1 INFO, 2 WARN, 3 ERROR, 4 CRITICAL, 9 UNKNOWN
  error_code    int,
  flow_id       bigint,
  message       text        NOT NULL,
  location      point,
  firmware_ver  text,
  PRIMARY KEY (drone_id, boot_id, seq, timestamp)
) PARTITION BY RANGE (timestamp);
CREATE INDEX ON logs (drone_id, timestamp DESC);
CREATE INDEX ON logs (timestamp DESC) WHERE level >= 2;
CREATE INDEX ON logs (timestamp DESC);

CREATE TABLE alerts (
  alert_id         uuid PRIMARY KEY,
  drone_id         text NOT NULL REFERENCES drones,
  rule             text NOT NULL,
  severity         text NOT NULL,
  status           text NOT NULL
                   CHECK (status IN ('ACTIVE', 'ACKNOWLEDGED', 'RESOLVED')),
  opened_at        timestamptz NOT NULL,
  acknowledged_at  timestamptz,
  resolved_at      timestamptz,
  first_value      real NOT NULL,
  last_value       real NOT NULL,
  peak_value       real NOT NULL,
  breach_count     int  NOT NULL DEFAULT 1,
  last_breach_at   timestamptz NOT NULL
);
CREATE UNIQUE INDEX alerts_one_open ON alerts (drone_id, rule)
  WHERE status IN ('ACTIVE', 'ACKNOWLEDGED');
CREATE INDEX ON alerts (status, opened_at DESC);

CREATE TABLE commands (
  command_id       uuid PRIMARY KEY,
  drone_id         text NOT NULL REFERENCES drones,
  type             text NOT NULL,
  params           jsonb NOT NULL DEFAULT '{}',
  status           text NOT NULL CHECK (status IN
                   ('PENDING', 'DELIVERED', 'COMPLETED', 'FAILED', 'TIMED_OUT')),
  idempotency_key  text,
  created_at       timestamptz NOT NULL DEFAULT now(),
  expires_at       timestamptz NOT NULL,
  delivered_at     timestamptz,
  finished_at      timestamptz,
  result           jsonb,
  late_result      jsonb
);
CREATE UNIQUE INDEX ON commands (drone_id, idempotency_key)
  WHERE idempotency_key IS NOT NULL;
CREATE INDEX commands_open ON commands (drone_id, created_at)
  WHERE status IN ('PENDING', 'DELIVERED');
CREATE INDEX commands_expiry ON commands (expires_at)
  WHERE status IN ('PENDING', 'DELIVERED');

-- One row, written with the seed: where its history starts and when its
-- Warning drones' warning episode began (see "Seed data").
CREATE TABLE seed_info (
  id          boolean PRIMARY KEY DEFAULT true CHECK (id),
  epoch       timestamptz NOT NULL,
  warning_at  timestamptz NOT NULL
);
```

`telemetry` and `logs` carry no foreign key to `drones`. Checking one on every row would slow the hot path, and the server creates a drone's row the first time it sees that drone, from the `firmware_ver` and `home_location` every batch carries.

## Write paths and idempotency

Every write can safely run twice. High-volume rows arrive in batches through `COPY`, and state rows change only through guarded updates.

| Data | Written by | How | On a repeat |
| --- | --- | --- | --- |
| Telemetry, logs | Batch writer, every 200 ms or 5,000 rows | `COPY` into an unlogged staging table, then `INSERT … SELECT … ON CONFLICT DO NOTHING`, in one transaction. The same statement marks in `rollup_dirty` the (drone, minute) of each frame too late for the rollup's window (older than `ROLLUP_WINDOW` − `ROLLUP_INTERVAL` when written), and frames that turned that old while the write was under way are marked just after the commit; a mark made again takes a new `mark` number | Silently skipped; a late repeat marks its minute again |
| Drone created | Shard worker, on the first batch it sees from a drone | `INSERT … ON CONFLICT (drone_id) DO NOTHING` from the batch's `firmware_ver` and `home_location` | Existing row (seeded, or from before a restart) kept, home included |
| Drone firmware | Shard worker, when a batch reports another `firmware_ver` | `UPDATE … WHERE firmware_ver IS DISTINCT FROM $2` | Zero rows |
| Drone status | Shard worker on each Online/Offline flip; latest frame and location every 5 s at most (`DRONE_ROW_INTERVAL`), and at once for a new boot | `UPDATE … WHERE drone_id = $1` (the row exists from creation) | Same values written again |
| Alert opened | Shard worker | `INSERT … ON CONFLICT DO NOTHING` against `alerts_one_open` | Existing open alert is loaded and updated instead |
| Alert updated, acknowledged, resolved | Shard worker | `UPDATE … WHERE alert_id = $1 AND status IN (…)` | Zero rows; no change |
| Command created | Command service | `INSERT`, unique on `(drone_id, idempotency_key)` | Returns the first command |
| Command transitions | Command service | Guarded `UPDATE` ([central server design](03-central-server.md#command-service)) | Zero rows; logged as late or repeat |
| `telemetry_1m` rollup | Rollup job, every 60 s (`ROLLUP_INTERVAL`) | `INSERT … SELECT date_bin('1 minute', timestamp, …) … GROUP BY … ON CONFLICT DO UPDATE` over the last 3 minutes (`ROLLUP_WINDOW`), read drone by drone through `telemetry (drone_id, timestamp DESC)`; the same pass deletes rows older than `ROLLUP_RETENTION` | Recomputed; late frames are folded in. A pass after failed ones, or the first after a restart (from `ROLLUP_WINDOW` plus `CLOCK_SKEW_MAX` before the newest stored minute, at most `TELEMETRY_RETENTION` back, an hour per statement), reaches back far enough that no minute is skipped. Each pass also recomputes the minutes marked in `rollup_dirty`, 1,000 at a time, then deletes the marks whose number it read (a minute marked again meanwhile keeps its mark), so a frame arriving later than the window (an agent backlog after a partition) is folded in at the next pass |

**Why the staging table?** `COPY` is the fastest way into PostgreSQL but cannot skip conflicts on its own. Copying into an unlogged staging table and moving rows across with `ON CONFLICT DO NOTHING` keeps both the speed and the dedup.

**Partition upkeep.** At start-up, before ingest opens, the server creates the hourly partitions of `telemetry` and `logs` for the whole retention window plus the next 3 hours; it does not start without them, but an old partition it cannot drop yet (a lock held elsewhere) does not stop it. A server goroutine then repeats this every 5 minutes, and drops partitions older than the retention window. A pass whose creates fail drops nothing, so the hours the writer relies on never shrink. Dropping a partition is instant, whereas a `DELETE` of millions of rows would bloat the table.

**No row without a partition.** A row no partition holds fails the whole `COPY` it is in, and there is deliberately no `DEFAULT` partition to catch it: such rows would pile up there unseen and outlive retention. Two guards keep them out. Ingest drops items whose timestamp is more than `CLOCK_SKEW_MAX` ahead of the server's clock or older than `TELEMETRY_RETENTION` (server design). As a safety net, the database writer drops and counts any row outside the hours that upkeep has actually created (if upkeep keeps failing, that range stops growing) or outside the table's retention. This includes a log older than `LOG_RETENTION` but newer than `TELEMETRY_RETENTION`, which ingest lets through.

## Read paths and indexes

The busiest reads (fleet counts, the drone list, latest values) come from server memory, not SQL. The database serves history, backfill and restart, each through an index built for that query.

| Query | Used by | Index |
| --- | --- | --- |
| Telemetry for one drone, range up to 6 h, in 10 s buckets | Inspector chart | `telemetry (drone_id, timestamp DESC)` |
| Telemetry for one drone, longer ranges | Inspector chart | `telemetry_1m` primary key |
| Older logs for one drone | Live log view backfill | `logs (drone_id, timestamp DESC)` |
| Older WARN+ logs across the fleet | Live log view backfill, severity Warn or Critical | Partial `logs (timestamp DESC) WHERE level >= 2` |
| Older logs across the fleet, INFO included | Live log view backfill, severity All or Info | `logs (timestamp DESC)` |
| Resolved alerts | Alert feed, `status=resolved` (Active and Acknowledged come from the shards' memory, loaded at start-up) | `alerts (status, opened_at DESC)` |
| Open commands for a drone | Agent long-poll | Partial `commands_open` |
| Commands past their deadline | Timeout sweeper | Partial `commands_expiry` |
| Last state, open alerts, boots | Server restart | `drones` primary key; `alerts_one_open` |

Charts never receive raw rows. The API buckets them with `date_bin` and returns at most 500 points, however long the range.

**Area search: "which drones are in this area right now?"** The query reads each drone's latest position in `drones`, through the GiST index on `location`. PostgreSQL's built-in `point` type and GiST index cover this without an extension:

```sql
SELECT drone_id, location, location_at
  FROM drones
 WHERE location <@ box(point($1, $2), point($3, $4));  -- (min lon, min lat), (max lon, max lat)
```

- With 1,010 drones, the index makes this a sub-millisecond lookup. Positions are at most about 5 s old, because shard workers write each drone's latest frame at most every 5 s (`DRONE_ROW_INTERVAL`).
- `point` measures flat x/y distance, not metres on the globe. That is fine for rectangular areas and rough nearness at city scale. True distances in kilometres would need PostGIS.
- Past positions come from `telemetry.location`, searched by drone and time. That table has no spatial index, which keeps 1,000 inserts per second cheap.

## Volume and retention

At 1,000 drones the database takes about 3,000 rows per second. Retention keeps it near 7 GB, comfortable for a laptop running Docker. Sizes are rough estimates (about 150 bytes per telemetry row and 230 per log row, indexes included; a log row has three: by drone, WARN and up, and by time), to be checked by the load test.

| Table | Rows per second | Retention | Rows kept | Approx. size |
| --- | --- | --- | --- | --- |
| `telemetry` | 1,000 (1 Hz) | 6 h | 21.6 M | 3 GB |
| `logs` | \~2,000 (assumes 5 events/s per drone, 40% of them INFO or above) | 2 h | 14.4 M | 3.3 GB |
| `telemetry_1m` | \~17 | 7 days | 10.1 M | 1 GB |
| `alerts` | Under 1 | 30 days | Thousands | Small |
| `commands` | Under 1 | 30 days | Thousands | Small |

- DEBUG logs are not stored. They appear in the live tail, which is where they are useful, and storing them would roughly double the `logs` volume.
- Retention windows are settings: `TELEMETRY_RETENTION`, `LOG_RETENTION`, `ROLLUP_RETENTION`, `EVENT_RETENTION`.
- Charts longer than 6 h read `telemetry_1m`, so dropping raw partitions costs no chart range.

## Seed data

The dashboard shows all three operational states, a filled alert feed and populated charts in its first second. The seed runs once, when `drones` is empty, in a single transaction using `COPY`, from a fixed random seed so every reviewer sees the same demo. Timestamps are counted back from start-up, so the demo never looks out of date.

| Group | Drones | State at startup | Seeded rows |
| --- | --- | --- | --- |
| Nominal fleet | `drn-0001` … `drn-1000` (minus the Warning set) | Online once the simulator connects | Drone rows; 24 h of `telemetry_1m`; the last 15 min of raw `telemetry` and of INFO-and-up logs |
| Warning | `drn-0007`, `drn-0013`, `drn-0021` | Online with an open alert | As above, plus one Active `motor_overheat` and one Acknowledged `low_battery` alert. The simulator starts these drones mid-breach (`WARNING_AT_START`), so the live data agrees with the seed |
| Offline | `drn-9001` … `drn-9010` | Offline (no simulator) | Drone rows with `last_seen_at` about 90 min ago; history and final logs (weakening signal, a few WARN lines) that stop at that moment |
| Alert history | Spread across the fleet | — | About 200 Resolved alerts over the past 24 h, each matching a breach in the generated history |
| Command history | A dozen drones | — | Completed, Failed and Timed Out commands that fit the history (a Completed Return to Base is followed by RETURNING), so the Inspector's command panel is not empty |

**How the history is made.** The seed is not random numbers. A pure generator (`server/seed/gen`) fast-forwards the same deterministic drone model the simulator uses (see the [edge layer design](02-edge-layer.md#telemetry-generation)) over the past 24 h, so the charts show real flight and charging cycles, with temperature following throttle and signal falling with distance. Some drones fly the anomalous scenario, and the alert state machine runs over the generated frames: every Resolved alert therefore matches a real spike in the chart. At start-up the simulator fast-forwards the same model with the same seed, so each drone's live data continues its history without a jump. It learns where the history starts from the server: the seed stores its epoch (start-up, to the second, minus 24 h) and the moment the Warning drones' warning episode began (2 min before start-up) in `seed_info`, and `GET /v1/seed` returns them (`404` for a database that was never seeded, when the drones start fresh). The Warning drones' warning episode is an overheat and a battery sag at once, held for 15 min, so the seeded Active and Acknowledged alerts keep updating well into a demo before they resolve by themselves. Tests check that every Resolved alert has a matching breach, that Offline drones have no data after their last-seen time, and that every value is within the model's ranges. The Offline drones' logs fall out of the 2 h log retention about 30 min into a demo; their telemetry history and alerts stay.

The Nominal set follows `DRONE_COUNT`, which the server and simulator read from the same `.env` file, so their drone IDs always match. `make reset` drops the volume and starts from a fresh seed.

## Scaling path

The schema carries over to 10,000+ drones unchanged; what changes is the engine underneath and who writes to it.

| Step | Change | Gain |
| --- | --- | --- |
| 1 | Turn on TimescaleDB: `telemetry` and `logs` become hypertables; `telemetry_1m` becomes a continuous aggregate; retention becomes a policy | Drops the partition and rollup code; compression typically shrinks time series by an order of magnitude |
| 2 | Move logs to ClickHouse or OpenSearch | Fast full-text log search; PostgreSQL keeps state and telemetry |
| 3 | Add PgBouncer and a read replica for chart and backfill queries | Ingest writes stop competing with dashboard reads |
| 4 | Let partition workers (from the high-level design's message log) own writes per partition | Write throughput grows with the number of workers |
