-- Zero is monitor-only. Existing plans keep their thresholds.
ALTER TABLE numeric_fp_schedules
    DROP CONSTRAINT numeric_fp_schedules_threshold_check,
    ADD CONSTRAINT numeric_fp_schedules_threshold_check CHECK (threshold BETWEEN 0 AND 5);
