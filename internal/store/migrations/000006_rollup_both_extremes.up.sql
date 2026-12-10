-- The chart draws each bucket's minimum and maximum as a band around its
-- average (web dashboard design, "Telemetry chart"), so telemetry_1m keeps
-- the other extreme of each metric too. Minutes rolled up before this
-- migration keep NULL there until they age out; the chart draws no band
-- for them.
ALTER TABLE telemetry_1m
  ADD COLUMN battery_max real,
  ADD COLUMN temp_min    real,
  ADD COLUMN signal_max  real;
