# 0032. Let retention sweep the whole repository, opt in and after a preview

- **Status:** Accepted
- **Date:** 2026-12-28
- **Deciders:** Arkeep maintainers

## Context

A retention sweep applies a destination's keep rules one policy at a time:
`restic forget --prune --group-by paths,tags --tag policy:<id>` for every
policy attached to the destination. A snapshot is only ever forgotten when it
carries the tag of one of those policies. This scoping is deliberate: an
unscoped forget would apply one policy's rules to every snapshot of the
repository, and `buildForgetArgs` refuses to build one.

Arkeep can also adopt an existing restic repository (destination import, and
the snapshot sync of issue #288). The snapshots it finds are recorded with
`IsImported` set and no policy or job. They carry no `policy:` tag, so no
sweep ever selects them. The same holds for the snapshots of a policy that
was detached or deleted, and for those another restic client writes to the
repository. Those snapshots stay forever: the repository grows without bound
unless the admin prunes it with restic outside Arkeep, which is what the
import was meant to avoid.

Widening retention changes what Arkeep may delete, and a forget cannot be
undone. An imported snapshot cannot be imported again once forgotten.

## Decision

- A destination gets a **retention scope**:
  - `policies` (the default, and the value of every existing destination):
    today's behaviour, unchanged.
  - `repository`: after the per-policy passes, the sweep runs **one more**
    `restic forget --prune` over every snapshot of the repository, with the
    destination's keep rules, and reports it as its own row of the sweep
    (`repository:<group-by>`).
- The repository-wide pass groups snapshots by one of two settings:
  - `host,paths,tags` (the default). Every snapshot of a policy falls in a
    group that is a subset of that policy's own `paths,tags` group, and keep
    rules are monotone on subsets, so this pass never removes a policy
    snapshot that the per-policy pass keeps. Imported snapshots age out among
    their own host, paths and tags.
  - `host,paths`, restic's default. Imported history joins the timeline of a
    policy that backs up the same paths on the same host, and ages out as new
    snapshots arrive. Two policies with the same host and paths are merged as
    well, so policy snapshots can be removed; the preview counts them.
- The pass can be narrowed with up to 20 `--host` and up to 20 `--tag`
  filters, validated with the character sets of
  [0026](0026-repair-repositories-from-the-gui-under-a-destination-maintenance-mode.md).
  Arguments are built as a list, never through a shell, and validated again
  by the agent (`shared/retention`).
- **A dry run comes first.** `POST /destinations/{id}/retention-scope/preview`
  asks the maintenance agent for `restic forget --dry-run --no-lock --json`
  with the given settings and returns the groups, the counts, and the
  snapshots to remove, oldest first, with those of a policy marked. It
  changes nothing and takes no lock. The list is capped at 2000 snapshots;
  the counts are always complete.
- **Switching is explicit and admin only.** `PUT
  /destinations/{id}/retention-scope` with `scope: repository` needs the
  destination's name in `confirm`, like the destructive repairs of 0026. The
  GUI only offers the switch for settings it has just previewed, and asks for
  the name after showing the count. Going back to `policies` needs no
  confirmation and keeps the stored settings. Both the preview and the
  change are written to the audit log (`destination.retention_scope_preview`,
  `destination.retention_scope`, with the old and new scope).
- The preview is a new, synthetic job type, `JOB_TYPE_FORGET_PREVIEW`,
  answered through a new `ReportForgetPreview` RPC, as the snapshot listing
  of an import is. It is not a flag on `JOB_TYPE_FORGET`: an agent that did
  not know the flag would run a real forget.
- An agent reports, through a new `AgentCapabilities.repository_retention`
  field, that it runs the repository-wide pass. The server refuses the
  preview and the switch on a maintenance agent that does not report it, and
  refuses to move a destination in the repository scope to such an agent. If
  the agent loses the capability anyway (a downgrade), the sweep is refused
  with an error that names the agent, rather than run without the
  repository-wide pass and reported as a success.
- The confirmation is for one repository. When the destination, or its
  maintenance credentials
  ([0031](0031-keep-delete-rights-on-the-maintenance-agent-with-separate-credentials.md)),
  point to another one, the scope goes back to `policies` and has to be
  previewed and confirmed again. The preview runs with the maintenance
  credentials, on the repository the sweep prunes.
- The scope is refused on append-only destinations and on destinations
  without keep rules, as retention is.

## Consequences

- An adopted repository can be brought under the same keep rules as the rest
  of the destination, without restic or its credentials outside Arkeep.
- The default does not change: no existing destination deletes anything new
  after the upgrade.
- A sweep in the repository scope runs a second `forget --prune`, so it takes
  longer and reads the repository index once more. Merging it into the
  per-policy passes would save that, but would change the per-policy
  arguments every existing sweep runs.
- The records of the forgotten snapshots are evicted by the reconcile that
  already follows every sweep.
- The preview reflects the repository at the time it ran; a backup or an
  outside prune in between changes what the next sweep removes. The keep
  rules, not the preview, decide.
- Tests pin the arguments built for restic (dry run and real), the
  validation on both sides, the preview conversion (order, policy count,
  truncation), the payload contracts, the capability checks, and an
  end-to-end run against a real repository where the preview removes nothing
  and the host filter prunes only the filtered host.

## Alternatives considered

- **Tag imported snapshots with a policy tag** (`restic tag --add`). It
  rewrites every snapshot of the repository, and the imported history would
  then be swept by a policy that never produced it, with that policy's
  grouping.
- **Forget snapshot IDs chosen by the server.** Arkeep would reimplement
  restic's keep rules, and the result would drift from what restic does.
- **One forget without any grouping or filter.** The simplest option, and
  the most destructive one: a single group across hosts and paths keeps only
  the newest snapshots of the whole repository.
- **A per-snapshot or per-host "adopt" action.** Finer control, but every
  new client writing to the repository would need its own adoption, and it
  still needs a selection rule; host and tag filters cover the same need.
- **A grouping without the host** (`paths,tags`, the per-policy grouping).
  It avoids the split per container hostname of issue #284, but imported
  snapshots from different machines with the same paths would share one
  timeline. It can be added as a third value if asked for.

## References

- Issue #559.
- Retention scoping: `agent/internal/restic/wrapper.go` (`buildForgetArgs`),
  issue #284.
- Imported snapshots: `server/internal/snapshotsync`, issue #288.
- The repository-wide pass: `shared/retention`,
  `agent/internal/restic/retention.go`,
  `server/internal/retentionscheduler`, `server/internal/api/retention_scope.go`.
- [0010](0010-per-destination-locks-and-fifo-queue.md),
  [0026](0026-repair-repositories-from-the-gui-under-a-destination-maintenance-mode.md).
