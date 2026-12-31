package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
	"github.com/arkeep-io/arkeep/shared/restoretest"
)

// restoreTestPayload is the JSON payload of a JOB_TYPE_RESTORE_TEST job (ADR
// 0033): the latest snapshots of one policy on one destination.
type restoreTestPayload struct {
	Destination  destinationPayload `json:"destination"`
	RepoPassword string             `json:"repo_password"`
	// Mode is restoretest.ModeRestore or ModeRestoreVerify.
	Mode string `json:"mode"`
	// MaxBytes limits the sample restored from each snapshot.
	MaxBytes  int64                 `json:"max_bytes"`
	Snapshots []restoreTestSnapshot `json:"snapshots"`
}

// restoreTestSnapshot is one snapshot to test. Every command source has its
// own snapshot, next to the one of the policy's files.
type restoreTestSnapshot struct {
	ResticSnapshotID string `json:"restic_snapshot_id"`
	// CommandSource is the name of the command source, "" for the files.
	CommandSource string `json:"command_source,omitempty"`
}

func (s restoreTestSnapshot) label() string {
	if s.CommandSource != "" {
		return fmt.Sprintf("command source %q (snapshot %.8s)", s.CommandSource, s.ResticSnapshotID)
	}
	return fmt.Sprintf("snapshot %.8s", s.ResticSnapshotID)
}

// SetRestoreTestDir sets the folder restore tests restore into, and removes
// what an agent that stopped in the middle of a test left there.
func (e *Executor) SetRestoreTestDir(dir string) {
	e.restoreTestDir = dir
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.logger.Warn("cannot read the restore test folder", zap.String("dir", dir), zap.Error(err))
		}
		return
	}
	for _, entry := range entries {
		if err := removeRestored(filepath.Join(dir, entry.Name())); err != nil {
			e.logger.Warn("cannot remove the leftovers of a restore test", zap.String("dir", dir), zap.Error(err))
		}
	}
}

// removeRestored removes dir and everything in it. A restored folder keeps its
// permissions, and an agent that is not root cannot empty a read-only one, so
// they are made writable when the first attempt fails.
func removeRestored(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	// An os.Root cannot be led outside dir by a restored symbolic link. WalkDir
	// reads a folder only after the function has run on it. An error here shows
	// up again in the RemoveAll below.
	if root, err := os.OpenRoot(dir); err == nil {
		_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				_ = root.Chmod(p, info.Mode().Perm()|0o700)
			}
			return nil
		})
		_ = root.Close()
	}
	return os.RemoveAll(dir)
}

// executeRestoreTest proves that a policy's latest snapshots on one
// destination can be restored (JOB_TYPE_RESTORE_TEST): it restores a sample of
// each into a scratch folder, checks it, and deletes it.
func (e *Executor) executeRestoreTest(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	log := func(level, msg string) {
		sink.SendLog(job.JobID, level, msg)
		switch level {
		case "error":
			e.logger.Error(msg, zap.String("job_id", job.JobID))
		case "warn":
			e.logger.Warn(msg, zap.String("job_id", job.JobID))
		default:
			e.logger.Info(msg, zap.String("job_id", job.JobID))
		}
	}

	var payload restoreTestPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		msg := fmt.Sprintf("failed to deserialize restore test payload: %v", err)
		log("error", msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
		return
	}
	destID := payload.Destination.DestinationID
	startedAt := time.Now().UTC()
	var files, bytes int64

	// finish reports the outcome of the destination, then the job's. A skipped
	// test is not a failed job: the destination's status tells them apart.
	finish := func(status, msg string) {
		reporter.ReportRestoreTestResult(job.JobID, destID, status, startedAt, files, bytes, msg)
		switch status {
		case restoretest.StatusPassed:
			msg = fmt.Sprintf("restore test passed: %d files (%s) restored and checked", files, formatBytes(bytes))
			log("info", msg)
			reporter.ReportStatus(job.JobID, "succeeded", msg)
		case restoretest.StatusFailed:
			log("error", "restore test failed: "+msg)
			reporter.ReportStatus(job.JobID, "failed", msg)
		default:
			log("warn", "restore test incomplete: "+msg)
			reporter.ReportStatus(job.JobID, "succeeded", "restore test incomplete: "+msg)
		}
	}

	if err := e.validateRestoreTest(job.JobID, payload); err != nil {
		finish(restoretest.StatusFailed, err.Error())
		return
	}

	reporter.ReportStatus(job.JobID, "running", "starting restore test")
	log("info", fmt.Sprintf("restore test started for destination %s, mode %s, up to %s of each of %d snapshot(s)",
		destID, payload.Mode, formatBytes(payload.MaxBytes), len(payload.Snapshots)))

	repoURL := payload.Destination.RepoURL
	if restic.DestinationType(payload.Destination.Type) == restic.DestLocal {
		repoURL = translateLocalPath(repoURL, e.dockerHostRoot)
	}
	d := restic.Destination{
		Type:     restic.DestinationType(payload.Destination.Type),
		RepoURL:  repoURL,
		Password: payload.RepoPassword,
		Env:      payload.Destination.Env,
	}

	status := restoretest.StatusPassed
	var problems []string
	for _, snap := range payload.Snapshots {
		// Every snapshot is tested, also after a failure: one report names all
		// that is wrong.
		res := e.testSnapshot(ctx, d, snap, payload, job.JobID, log)
		if ctx.Err() != nil {
			msg := "restore test cancelled: " + cancelReason(ctx)
			reporter.ReportRestoreTestResult(job.JobID, destID, restoretest.StatusFailed, startedAt, files, bytes, msg)
			log("warn", msg)
			reporter.ReportStatus(job.JobID, "cancelled", cancelReason(ctx))
			return
		}
		files += res.files
		bytes += res.bytes
		status = restoretest.Worse(status, res.status)
		if res.problem != "" {
			problems = append(problems, snap.label()+": "+res.problem)
		}
	}
	finish(status, strings.Join(problems, "; "))
}

func (e *Executor) validateRestoreTest(jobID string, p restoreTestPayload) error {
	if err := restoretest.ValidateRun(p.Mode, p.MaxBytes); err != nil {
		return err
	}
	if e.restoreTestDir == "" {
		return errors.New("this agent has no folder for restore tests")
	}
	// The job ID names the scratch folder.
	if jobID != filepath.Base(jobID) || !filepath.IsLocal(jobID) || jobID == "." {
		return errors.New("invalid job ID")
	}
	if p.Destination.RepoURL == "" {
		return errors.New("restore test payload missing destination repo_url")
	}
	if len(p.Snapshots) == 0 {
		return errors.New("there is no snapshot to test")
	}
	for _, s := range p.Snapshots {
		if s.ResticSnapshotID == "" {
			return errors.New("restore test payload missing restic_snapshot_id")
		}
	}
	return nil
}

// snapshotTest is the outcome of one snapshot's test. problem explains any
// status but StatusPassed.
type snapshotTest struct {
	status, problem string
	files, bytes    int64
}

func (e *Executor) testSnapshot(ctx context.Context, d restic.Destination, snap restoreTestSnapshot, p restoreTestPayload, jobID string, log func(level, msg string)) snapshotTest {
	failed := func(format string, args ...any) snapshotTest {
		return snapshotTest{status: restoretest.StatusFailed, problem: fmt.Sprintf(format, args...)}
	}

	sample, err := e.wrapper.SampleSnapshot(ctx, d, snap.ResticSnapshotID, p.MaxBytes)
	if err != nil {
		return failed("cannot list the snapshot: %v", err)
	}
	if len(sample.MissingPaths) > 0 {
		return failed("the snapshot does not contain %s", quoteList(sample.MissingPaths))
	}
	if sample.TotalFiles == 0 {
		return failed("the snapshot contains no files")
	}
	for _, path := range sample.EmptyPaths {
		log("warn", fmt.Sprintf("%s: %q contains no files", snap.label(), path))
	}
	untested := ""
	if len(sample.UntestedPaths) > 0 {
		untested = fmt.Sprintf("no file of %s could be tested within the limit of %s", quoteList(sample.UntestedPaths), formatBytes(p.MaxBytes))
	}
	if len(sample.Files) == 0 {
		return snapshotTest{status: restoretest.StatusSkippedSize, problem: untested}
	}

	dir := filepath.Join(e.restoreTestDir, jobID)
	// The same rules as a restore to a folder: what is restored must not be
	// readable or replaceable by another local user (P-03).
	if err := secureRestoreTarget(dir); err != nil {
		return failed("the agent's folder for restore tests cannot be used: %v", err)
	}
	defer func() {
		if err := removeRestored(dir); err != nil {
			log("warn", fmt.Sprintf("cannot delete the restored sample in %s: %v", dir, err))
		}
	}()

	free, err := e.freeSpace(dir)
	if err != nil {
		return failed("cannot read the free space of %s: %v", dir, err)
	}
	if need := sample.Bytes + sample.Bytes/2; restic.ClampInt64(free) < need {
		return snapshotTest{
			status: restoretest.StatusSkippedDisk,
			problem: fmt.Sprintf("not tested, the agent has %s free in %s and the test needs %s",
				formatBytes(restic.ClampInt64(free)), e.restoreTestDir, formatBytes(need)),
		}
	}

	log("info", fmt.Sprintf("%s: restoring %d of %d files (%s)", snap.label(), len(sample.Files), sample.TotalFiles, formatBytes(sample.Bytes)))
	if err := e.wrapper.RestoreSample(ctx, d, snap.ResticSnapshotID, dir, sample.Files, p.Mode == restoretest.ModeRestoreVerify); err != nil {
		return failed("%v", err)
	}
	if err := checkRestored(dir, sample.Files); err != nil {
		return failed("%v", err)
	}

	res := snapshotTest{status: restoretest.StatusPassed, files: int64(len(sample.Files)), bytes: sample.Bytes}
	if untested != "" {
		res.status, res.problem = restoretest.StatusSkippedSize, untested
	}
	return res
}

// checkRestored checks that every file of the sample is where the restore must
// have put it, with the size the snapshot records.
func checkRestored(dir string, files []restic.SampleFile) error {
	for _, f := range files {
		fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%q was not restored", f.Path)
		}
		if err != nil {
			return fmt.Errorf("cannot check %q: %w", f.Path, err)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%q was not restored as a regular file", f.Path)
		}
		if fi.Size() != f.Size {
			return fmt.Errorf("%q was restored with %d bytes instead of %d", f.Path, fi.Size(), f.Size)
		}
	}
	return nil
}

// diskFree returns the bytes the agent's user can still write in dir.
func diskFree(dir string) (uint64, error) {
	usage, err := disk.Usage(dir)
	if err != nil {
		return 0, err
	}
	return usage.Free, nil
}

// quoteList joins the first few paths for a message.
func quoteList(paths []string) string {
	const shown = 3
	quoted := make([]string, 0, shown)
	for _, p := range paths[:min(len(paths), shown)] {
		quoted = append(quoted, fmt.Sprintf("%q", p))
	}
	s := strings.Join(quoted, ", ")
	if rest := len(paths) - shown; rest > 0 {
		s += fmt.Sprintf(" and %d more", rest)
	}
	return s
}

// formatBytes renders n for a job log, e.g. "1.0 GiB".
func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	unit := -1
	for v >= 1024 && unit < 4 {
		v /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %ciB", v, "KMGTP"[unit])
}
