-- Where the demo seed's history starts and when its Warning drones' warning
-- episode began (data layer design, "Seed data"). The simulator reads them
-- (GET /v1/seed) to fast-forward its drone models from the same moment, so
-- each drone's live data continues its seeded history. One row, written
-- with the seed; none in a database that was never seeded.
CREATE TABLE seed_info (
  id          boolean PRIMARY KEY DEFAULT true CHECK (id),
  epoch       timestamptz NOT NULL,
  warning_at  timestamptz NOT NULL
);
