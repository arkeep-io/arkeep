-- Older versions only know the structure, subset and full modes.
UPDATE destinations SET check_mode = 'subset' WHERE check_mode = 'rolling';
ALTER TABLE destinations DROP COLUMN repo_epoch;
ALTER TABLE destinations DROP COLUMN last_full_coverage_at;
ALTER TABLE destinations DROP COLUMN check_rolling_next;
ALTER TABLE destinations DROP COLUMN check_rolling_parts;
