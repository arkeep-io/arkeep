-- Staleness alerts: tell the admins when backups, retention sweeps or
-- integrity checks silently stop succeeding, and Healthchecks.io pings for
-- retention and check jobs.
--
-- *_stale_after_hours: 0 turns the alert off, -1 derives the limit from the
-- schedule (two of its longest intervals, at least two hours), and any other
-- value is the limit in hours. Existing rows get 0 so that an upgrade does not
-- alert about every policy at once; new ones default to -1 in the API.
--
-- *_stale_since is when the server last reported the breach, NULL while there
-- is none. It is what makes the alert fire once per breach, across restarts,
-- and send a recovery notice when it clears.
--
-- *_stale_watched_from is when the alert last (re)started counting: when it was
-- turned on, or its schedule or limit changed. NULL counts from created_at.
ALTER TABLE policies ADD COLUMN stale_after_hours INTEGER NOT NULL DEFAULT 0;
ALTER TABLE policies ADD COLUMN stale_since TIMESTAMP;
ALTER TABLE policies ADD COLUMN stale_watched_from TIMESTAMP;

ALTER TABLE destinations ADD COLUMN retention_stale_after_hours INTEGER NOT NULL DEFAULT 0;
ALTER TABLE destinations ADD COLUMN retention_stale_since TIMESTAMP;
ALTER TABLE destinations ADD COLUMN retention_stale_watched_from TIMESTAMP;
ALTER TABLE destinations ADD COLUMN check_stale_after_hours INTEGER NOT NULL DEFAULT 0;
ALTER TABLE destinations ADD COLUMN check_stale_since TIMESTAMP;
ALTER TABLE destinations ADD COLUMN check_stale_watched_from TIMESTAMP;

-- Optional Healthchecks.io (or compatible) ping URLs for the destination's
-- retention sweeps and integrity checks, like policies.healthcheck_url (000031)
-- for backups. Empty means no pings.
ALTER TABLE destinations ADD COLUMN retention_healthcheck_url TEXT NOT NULL DEFAULT '';
ALTER TABLE destinations ADD COLUMN check_healthcheck_url TEXT NOT NULL DEFAULT '';
