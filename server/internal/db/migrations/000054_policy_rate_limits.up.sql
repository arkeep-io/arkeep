-- Transfer rate limits per policy, in KiB/s, passed to restic as
-- --limit-upload and --limit-download for the policy's backups. 0 keeps the
-- agent's own default limit (ARKEEP_LIMIT_UPLOAD / ARKEEP_LIMIT_DOWNLOAD),
-- so existing policies run exactly as before.
ALTER TABLE policies ADD COLUMN limit_upload_kib INTEGER NOT NULL DEFAULT 0;
ALTER TABLE policies ADD COLUMN limit_download_kib INTEGER NOT NULL DEFAULT 0;
