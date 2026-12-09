-- Fleet-wide backfill at any severity (INFO included): newest lines first
-- across all drones. The partial logs_warn_time index serves WARN and up.
CREATE INDEX logs_time ON logs (timestamp DESC);
