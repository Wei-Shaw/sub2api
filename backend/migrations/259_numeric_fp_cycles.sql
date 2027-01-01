-- Existing plans remain single-probe. Persist progress between scheduler ticks.
ALTER TABLE numeric_fp_schedules
 ADD COLUMN attempts INTEGER NOT NULL DEFAULT 1 CHECK(attempts BETWEEN 1 AND 10),
 ADD COLUMN completed INTEGER NOT NULL DEFAULT 0 CHECK(completed>=0 AND completed<attempts),
 ADD COLUMN cycle_due TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS numeric_fp_warning_lookup
 ON numeric_fp_runs (((result->>'Account')::bigint), (result->>'Model'), (result->>'Effort'), (result->>'Suite'), id DESC)
 WHERE result->>'Mode'='verify' AND result->>'State' IN ('shift','conflict','consistent');
