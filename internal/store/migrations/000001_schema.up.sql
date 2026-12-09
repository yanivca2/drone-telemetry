-- The schema from the data layer design ("Schema"). Every idempotency rule
-- the server relies on is a key or a unique index here.
--
-- Locations use PostgreSQL's built-in point type: point(lon, lat), so
-- x = longitude and y = latitude. No extension needed.
--
-- telemetry and logs are partitioned by hour on timestamp. This migration
-- creates only the parents; the server's partition upkeep creates the hourly
-- partitions ahead of time and drops those past retention.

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
  latest         jsonb,          -- last applied frame, for a fast restart
  updated_at     timestamptz NOT NULL DEFAULT now()
);
-- Area search: which drones are inside a box right now.
CREATE INDEX drones_location ON drones USING gist (location);

-- The key includes timestamp because a partitioned table's unique key must
-- contain the partition column; a resent frame carries the same timestamp,
-- so every true duplicate is still rejected.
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
CREATE INDEX telemetry_drone_time ON telemetry (drone_id, timestamp DESC);

CREATE TABLE telemetry_1m (
  drone_id     text        NOT NULL,
  bucket       timestamptz NOT NULL,
  battery_avg  real, battery_min real,
  temp_avg     real, temp_max    real,
  signal_avg   real, signal_min  real,
  samples      int NOT NULL,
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
CREATE INDEX logs_drone_time ON logs (drone_id, timestamp DESC);
-- Fleet-wide backfill with the severity filter set (WARN and above).
CREATE INDEX logs_warn_time ON logs (timestamp DESC) WHERE level >= 2;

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
-- At most one open alert per drone and rule.
CREATE UNIQUE INDEX alerts_one_open ON alerts (drone_id, rule)
  WHERE status IN ('ACTIVE', 'ACKNOWLEDGED');
CREATE INDEX alerts_status_opened ON alerts (status, opened_at DESC);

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
-- A repeated create with the same Idempotency-Key returns the first command.
CREATE UNIQUE INDEX commands_idempotency ON commands (drone_id, idempotency_key)
  WHERE idempotency_key IS NOT NULL;
CREATE INDEX commands_open ON commands (drone_id, created_at)
  WHERE status IN ('PENDING', 'DELIVERED');
CREATE INDEX commands_expiry ON commands (expires_at)
  WHERE status IN ('PENDING', 'DELIVERED');
