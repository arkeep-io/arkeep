-- Rolling integrity check coverage per destination. A check in mode
-- "rolling" reads one part of the pack data per run (restic check
-- --read-data-subset=n/m, with n = check_rolling_next and
-- m = check_rolling_parts), and n advances after each successful run, so
-- every pack is read once every m runs.
--
-- last_full_coverage_at is when the pack data was last read in full without
-- error: by a successful "full" check, or by the successful run of the last
-- part of a rolling cycle. NULL until then.
--
-- repo_epoch counts the repositories the destination has had: it goes up when
-- the location changes or the repository is reset, so the outcome of a check
-- started before that is not applied to the new repository.
--
-- The defaults leave every existing destination in its current check mode.
ALTER TABLE destinations ADD COLUMN check_rolling_parts INTEGER NOT NULL DEFAULT 30;
ALTER TABLE destinations ADD COLUMN check_rolling_next INTEGER NOT NULL DEFAULT 1;
ALTER TABLE destinations ADD COLUMN last_full_coverage_at TIMESTAMP;
ALTER TABLE destinations ADD COLUMN repo_epoch INTEGER NOT NULL DEFAULT 0;
