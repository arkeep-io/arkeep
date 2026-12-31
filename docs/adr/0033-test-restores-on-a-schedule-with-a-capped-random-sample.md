# 0033. Test restores on a schedule with a capped random sample

- **Status:** Proposed
- **Date:** 2026-12-31
- **Deciders:** Arkeep maintainers

## Context

A green backup job says that the data was written, not that it can be
restored. `restic check` (issue #307) proves that the repository is intact,
but not that Arkeep, with the credentials, the password and the path
translation it uses for a restore, puts files back. Manual drills do prove it,
and nobody runs them often enough.

Restoring everything is not an option: it costs egress on S3 and B2, time on a
slow link, and disk space the agent may not have. A test that is skipped or
that always reads the same small file looks green and proves nothing.

The design was agreed in issue #503.

## Decision

- **A restore test is a job of its own**, `JOB_TYPE_RESTORE_TEST`, on its own
  cron schedule per policy, like the integrity checks. It does not run after
  every backup. A new policy gets it weekly; existing policies stay off.
- **One job tests one destination of a policy**, and takes that destination's
  lock ([0010](0010-per-destination-locks-and-fifo-queue.md)): a repository
  can be broken while the policy's others work. The result is stored on
  `policy_destinations`; the policy shows the worst of its destinations.
- **What is tested** is the latest successful snapshot of the policy there,
  and the latest one of each of its command sources, which are snapshots of
  their own and often the most important data.
- **The sample** comes from `restic ls --json`, streamed. The agent takes the
  smallest non-empty file of every source path, so that each path is covered,
  and fills the rest with files picked at random, so that successive tests
  reach different data. Half of those are drawn in proportion to their size:
  on 235,000 files of a Linux system, drawing 200 files all alike tested 1 to
  2 MiB, because most files are small. Limits, per snapshot: a size (1 GiB by
  default, configurable), 100 files, because restic compares each with every
  node of the snapshot, and 24,000 bytes of paths, because each is an argument
  of the restic command and Windows limits its length.
- **Modes:** `off`, `restore`, `restore_verify`. Both tests check that restic
  succeeds, that every source path recorded in the snapshot is in it, that it
  holds files, and that every file of the sample is where the restore must put
  it, with the size the snapshot records. `restore_verify` adds
  `restic restore --verify`, which reads the restored files back and compares
  their content with the snapshot.
- **Scratch folder:** `<state dir>/restore-tests/<job id>/`, with the same
  ownership checks as a restore to a folder (`secureRestoreTarget`). It is
  deleted after each snapshot, also when the test fails or is cancelled, and
  the agent empties `restore-tests/` when it starts.
- **Outcomes**, from best to worst:
  - `passed`;
  - `skipped_size`: a source path has files, but none fits the limits (one
    large database dump, for example). The rest is still tested. The report
    names what was not;
  - `skipped_disk`: less than 1.5 times the size of the sample is free;
  - `failed`.
- **A skipped test is not silent.** Either skip sends a warning, and the GUI
  shows how long ago a test last passed when that is longer than the schedule
  allows.
- Extended attributes are not restored, and a refused change of owner is
  ignored: the scratch folder may be on a filesystem that supports neither,
  which says nothing about the backup.
- An agent reports `AgentCapabilities.restore_test`. The server does not send
  the job to an agent without it.
- The GUI calls it **"Last restore test"**, and the documentation says what it
  covers.

## Consequences

- A test proves that the repository is reachable and readable, that the
  credentials and the password are right, that the sampled data is intact, and
  that a restore to a folder puts files in the right place. It does not
  exercise an in-place restore or Docker volumes, so it would not have caught
  issue #501, and it does not prove that an application starts from the data.
- It reads a sample. `restic check` with a data subset or a rolling check
  remains the way to read all of the repository.
- The agent runs one job at a time, so a backup of the same agent waits while
  a test runs. The size limit bounds that time.
- A database dump larger than the limit reports `skipped_size` until the admin
  raises the limit. That is deliberate: the alternatives are an unexpected
  egress bill, or a green result for the one file that matters most.
- A file whose name is not valid UTF-8 cannot be picked, since restic's JSON
  does not carry its name; on Windows the same holds for names with a `[`.

## Alternatives considered

- **A test after every backup.** It downloads data every time, and a backup
  that runs every 15 minutes would test every 15 minutes.
- **Always restoring the smallest source path.** Cheap, but it tests a small
  configuration folder for ever and never the data that matters.
- **Comparing the number of files and their total size with `restic ls`.**
  Neither is a checksum; `--verify` compares the content.
- **Streaming with `restic dump` and discarding the output.** It needs no disk
  space, but does not go through the restore path, which is what is tested.
- **One size limit for all the snapshots of a policy.** The database dumps and
  the files would compete for it, and which of them is tested would depend on
  their sizes that day.

## References

- Issues #503, #307, #501.
- `shared/restoretest`, `agent/internal/restic/sample.go`,
  `agent/internal/executor/restore_testing.go`.
- [0010](0010-per-destination-locks-and-fifo-queue.md).
