ALTER TABLE telemetry_1m
  DROP COLUMN IF EXISTS battery_max,
  DROP COLUMN IF EXISTS temp_min,
  DROP COLUMN IF EXISTS signal_max;
