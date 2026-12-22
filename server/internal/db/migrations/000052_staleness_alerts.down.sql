ALTER TABLE destinations DROP COLUMN check_healthcheck_url;
ALTER TABLE destinations DROP COLUMN retention_healthcheck_url;
ALTER TABLE destinations DROP COLUMN check_stale_since;
ALTER TABLE destinations DROP COLUMN check_stale_after_hours;
ALTER TABLE destinations DROP COLUMN retention_stale_since;
ALTER TABLE destinations DROP COLUMN retention_stale_after_hours;
ALTER TABLE policies DROP COLUMN stale_since;
ALTER TABLE policies DROP COLUMN stale_after_hours;
