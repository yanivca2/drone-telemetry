-- Staging tables for the batch writer (data layer design, "Why the staging
-- table?"). COPY cannot skip conflicts, so each flush copies rows here and
-- moves them into telemetry or logs with INSERT ... ON CONFLICT DO NOTHING,
-- then deletes them, all in one transaction. The staged rows are never
-- committed, so concurrent writers never see each other's rows.
--
-- UNLOGGED: no write-ahead log for rows that live only inside a transaction.
CREATE UNLOGGED TABLE telemetry_staging (LIKE telemetry);
CREATE UNLOGGED TABLE logs_staging (LIKE logs);
