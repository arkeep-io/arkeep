# 0031. Keep delete rights on the maintenance agent with separate credentials

- **Status:** Accepted
- **Date:** 2026-12-28
- **Deciders:** Arkeep maintainers

## Context

A destination has one credential set ([0007](0007-encrypt-credentials-at-rest.md)).
Every job that touches its repository receives it: every backup of every
policy writing there, restores, browsing, snapshot syncs, and the jobs of the
destination's maintenance agent (`RetentionAgentID`): retention sweeps,
integrity checks and repairs ([0026](0026-repair-repositories-from-the-gui-under-a-destination-maintenance-mode.md)).

So every backed-up host holds credentials that can delete the repository. An
attacker who takes over one of them, ransomware typically, can read the
credentials from the restic process environment and delete or encrypt every
snapshot of every host on that destination. The usual defence is storage
that refuses deletes for the backup clients: an S3 key without delete rights,
rest-server with `--append-only`. Arkeep supports that only through the
`AppendOnly` flag, which turns retention off: the repository then grows
forever unless something outside Arkeep prunes it, with credentials Arkeep
does not know about.

Arkeep already sends deletes to a single place: retention sweeps, checks and
repairs run on the maintenance agent only. What is missing is a way to give
that agent different credentials from everyone else.

restic needs more than append rights even for a backup: it writes a lock
file, replaces it every five minutes and removes it at the end. Lock refresh
creates a new lock file and then deletes the old one; when the delete fails,
the refresh counts as failed, and restic aborts the operation once its lock
would go stale (30 minutes). Backup credentials that cannot delete anything
at all therefore fail every backup that runs longer than that. Storage that
allows deletes under `locks/` only does not have this problem; rest-server's
`--append-only` mode allows exactly that.

## Decision

- A destination gets an optional **second credential set, its maintenance
  credentials**, stored in `destinations.maintenance_credentials` as a
  `db.EncryptedString`, like `credentials`. They follow every rule of 0007:
  encrypted at rest, write-only (the API returns `has_maintenance_credentials`
  only), wiped when the destination is deleted, and asked for again when the
  server they were entered for changes (S-17).
- **Which jobs get which credentials** is decided on the server, in one place,
  `destutil.ForRole`:
  - **backup role**: backups, restores, browsing, downloads, imports and
    snapshot syncs. They get `credentials`, never the maintenance ones, also
    when the backup runs on the maintenance agent itself.
  - **maintenance role**: retention sweeps (`forget --prune`), integrity checks
    and repairs, the jobs that already run only on the maintenance agent.
    They get the maintenance credentials when set, otherwise `credentials`.
  Checks are in the maintenance role although they only read: they run on the
  maintenance agent anyway, and a long `check --read-data` would otherwise
  fail on the lock refresh described above.
- **Without maintenance credentials nothing changes**: both roles get
  `credentials`, so every job receives exactly what it receives today.
- Maintenance credentials are accepted for **s3** and **rest** destinations,
  the types whose credentials Arkeep sends to the agent:
  - s3: an `access_key` and `secret_key`, for the same endpoint and bucket.
  - rest: a `user` and `password`, and optionally a `url` that replaces the
    destination's URL for maintenance jobs. rest-server's `--append-only` is
    a flag of the whole server, so the usual setup is a second rest-server on
    the same data directory without it, reachable from the maintenance agent.
  - local, sftp and rclone refuse them. local and rclone destinations carry
    no credentials of their own (filesystem permissions; `rclone.conf` on each
    agent, where the backup hosts and the maintenance agent can already be
    given different keys under the same remote name). An SFTP server has no
    append-only mode that restic could use.
- The server refuses maintenance credentials that log in as the same identity
  as the backup credentials (same S3 access key; same rest user on the same
  URL), in either order of saving, so the split cannot be configured to do
  nothing.
- When the destination moves to another repository, maintenance credentials with
  their own `url` must be entered again: they name the old repository, and
  retention would go on deleting there.
- Setting or removing them takes a session, like a destination's credentials
  ([0030](0030-scoped-api-tokens-read-operate-and-write.md)).
- `AppendOnly` keeps its meaning: nothing ever deletes from that repository,
  so retention stays off whatever credentials are stored.
- **Rule for new features:** any job that deletes from a repository (forget,
  prune, `repair snapshots --forget`, `repair packs`, unlock, removing a single
  snapshot) runs on the maintenance agent and builds its destination payload
  with `destutil.ForRole(dest, destutil.RoleMaintenance)`. Every other job
  uses the backup role. Deleting a snapshot from the GUI only removes
  Arkeep's record today and sends nothing to an agent; a future "delete from
  the repository" must follow this rule.
- The agent does not change: it already receives the backend credentials in
  the job payload's environment and passes through only the variables on its
  allowlist.

## Consequences

- With backup credentials that can only add (and remove locks), a
  compromised backup host can no longer delete the repository. Only the
  maintenance agent can, and it can be a host that runs no other workload and
  accepts no inbound connections.
- Retention keeps working on such storage, instead of being turned off with
  `AppendOnly`.
- The maintenance agent becomes the one host whose compromise exposes the
  repository; the GUI says which agent holds delete rights.
- The server still holds every credential (0007): this protects against
  compromised backup hosts, not against a compromised server.
- Lock files that backup credentials could not remove (storage that refuses
  every delete) are removed by the maintenance agent once they are stale
  (30 minutes): its jobs already run `restic unlock` when they find the
  repository locked. Long backups with such credentials still fail as
  described above, so the documentation recommends allowing deletes under
  `locks/`.
- Tests prove that backup and restore payloads never contain any part of the
  maintenance credentials, and that maintenance jobs receive them.

## Alternatives considered

- **Make `AppendOnly` mean "backup credentials are append-only"** and allow
  retention with it. It changes the meaning of an existing flag for
  existing destinations, and still needs the second credential set.
- **Credentials per agent instead of per role.** More flexible, but the jobs
  that delete already run on one designated agent; per-agent credentials
  would add a matrix to manage without protecting more.
- **Keep the maintenance credentials on the maintenance agent only** (a local
  file or environment variable), never on the server. The server would no
  longer hold the key that can delete, which is stronger, but it breaks the
  central configuration of 0007, cannot be validated or shown in the GUI, and
  needs a new agent configuration channel. It remains possible later.
- **Restic key per host** (`restic key add`). restic keys only protect the
  encryption key; they give no storage-level delete protection.

## References

- restic lock handling: `internal/repository/lock.go` and `lock_file.go`
  (lock refresh replaces the lock file and removes the old one).
- rest-server `--append-only`:
  <https://github.com/restic/rest-server#why-use-rest-server>
- `server/internal/destutil/role.go`, `server/internal/api/destinations.go`,
  `server/internal/scheduler`, `server/internal/retentionscheduler`,
  `server/internal/checkscheduler`, `server/internal/repairs`.
