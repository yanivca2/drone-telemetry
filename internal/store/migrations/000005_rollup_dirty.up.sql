-- Minutes the rollup must recompute because a frame arrived for them after
-- the rollup's window had passed them (data layer design, "Write paths").
-- The batch writer marks each (drone, minute) in the same transaction as the
-- frame; the rollup job recomputes the marked minutes and deletes the marks
-- it handled. A mark made again while a pass works on it gets a new number,
-- so the pass, which deletes only the numbers it read, leaves it for the
-- next pass.
CREATE SEQUENCE rollup_dirty_mark;
CREATE TABLE rollup_dirty (
  drone_id text        NOT NULL,
  bucket   timestamptz NOT NULL,
  mark     bigint      NOT NULL DEFAULT nextval('rollup_dirty_mark'),
  PRIMARY KEY (drone_id, bucket)
);
ALTER SEQUENCE rollup_dirty_mark OWNED BY rollup_dirty.mark;
