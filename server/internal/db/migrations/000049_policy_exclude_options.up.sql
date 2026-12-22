-- More of restic's backup exclusion options per policy, next to
-- exclude_patterns (000006):
--
-- exclude_caches skips directories tagged with a CACHEDIR.TAG file
-- (--exclude-caches). exclude_if_present is a JSON array of
-- "filename[:header]" entries: a directory holding such a file is skipped
-- (--exclude-if-present, once per entry). one_file_system keeps the backup on
-- the file systems its sources are on (--one-file-system).
--
-- All default to off, so existing policies back up exactly what they did.
ALTER TABLE policies ADD COLUMN exclude_caches BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE policies ADD COLUMN exclude_if_present TEXT NOT NULL DEFAULT '[]';
ALTER TABLE policies ADD COLUMN one_file_system BOOLEAN NOT NULL DEFAULT FALSE;
