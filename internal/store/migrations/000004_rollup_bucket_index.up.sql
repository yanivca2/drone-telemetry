-- The rollup job deletes rows older than ROLLUP_RETENTION every pass; this
-- index keeps that a short range scan instead of a scan of seven days.
CREATE INDEX telemetry_1m_bucket ON telemetry_1m (bucket);
