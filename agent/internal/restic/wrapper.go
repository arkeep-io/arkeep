// wrapper.go provides the Wrapper type, the single public interface through
// which the executor interacts with the backup engine. All restic and rclone
// invocations are encapsulated here — no other package may call these binaries
// directly.
//
// Design notes:
//   - Each method maps to one logical backup operation (backup, forget, check,
//     snapshots, restore). Internally, some operations may combine restic with
//     rclone depending on the destination type.
//   - Progress events from restic --json are parsed and forwarded to a
//     ProgressFunc callback so the caller can stream them to the server via
//     gRPC without coupling the wrapper to the transport layer.
//   - The Wrapper is safe for concurrent use — each method call creates an
//     independent exec.Cmd with its own stdout/stderr pipes.
package restic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/agent/internal/childenv"
	"github.com/arkeep-io/arkeep/shared/s3provider"
)

// cancelGracePeriod is how long a restic subprocess is given to exit after
// receiving SIGINT (see buildCmd) before Go escalates to SIGKILL. Kept well
// under systemd's default TimeoutStopSec (30s) so a clean shutdown always has
// a chance to complete before the service manager forces a kill.
const cancelGracePeriod = 15 * time.Second

// DestinationType identifies the storage backend for a destination.
// It maps directly to the db.Destination.Type field on the server.
type DestinationType string

const (
	DestLocal  DestinationType = "local"
	DestS3     DestinationType = "s3"
	DestSFTP   DestinationType = "sftp"
	DestRest   DestinationType = "rest"
	DestRclone DestinationType = "rclone" // catch-all for rclone-only providers
)

// Destination describes a single backup target passed to Wrapper methods.
// Credentials and Config are JSON-decoded from the db.Destination fields
// before being passed here — the Wrapper works with already-decrypted values.
type Destination struct {
	Type DestinationType
	// RepoURL is the restic repository URL, pre-formatted for the destination
	// type (e.g. "s3:s3.amazonaws.com/bucket", "sftp:user@host:/path",
	// ":local:/mnt/backup"). For rclone destinations this is the rclone remote
	// path (e.g. "gdrive:backups/myserver").
	RepoURL  string
	Password string // restic repository password (decrypted)
	// Env holds extra environment variables required by the backend driver
	// (e.g. AWS_ACCESS_KEY_ID, RCLONE_CONFIG_*). These are added to the
	// subprocess environment alongside the standard restic variables.
	Env map[string]string
	// MustExist reports that the repository is known to exist (the server
	// recorded an earlier success against it). Backups then skip `restic
	// init`: a repository that has gone missing — an unmounted disk, an
	// emptied bucket — fails with ErrRepositoryNotFound instead of being
	// replaced by an empty one.
	MustExist bool
	// Limits caps restic's transfer rates for this run (--limit-upload and
	// --limit-download). A direction left at 0 takes the agent default, see
	// Wrapper.SetDefaultLimits.
	Limits Limits
}

// ErrRepositoryNotFound is returned when a repository that must exist is
// missing.
var ErrRepositoryNotFound = errors.New("restic: repository not found")

// repositoryNotFoundExitCode is restic's dedicated exit status for "repository
// does not exist" (restic 0.17+).
const repositoryNotFoundExitCode = 10

// RepositoryNotFoundError explains a repository that must exist but is missing
// at repoURL. It wraps ErrRepositoryNotFound.
func RepositoryNotFoundError(repoURL string) error {
	return fmt.Errorf("%w at %s: backups were written there before, so it is not created again. "+
		"Check that the storage is mounted and reachable. If it was replaced on purpose, "+
		"use New Repository on the destination page to start a new one", ErrRepositoryNotFound, repoURL)
}

// prepareRepository creates dest's repository unless it must already exist.
func (w *Wrapper) prepareRepository(ctx context.Context, dest Destination) error {
	if dest.MustExist {
		return nil
	}
	if err := w.Init(ctx, dest); err != nil {
		return fmt.Errorf("restic: failed to init repository: %w", err)
	}
	return nil
}

// incompleteSnapshotExitCode is restic's exit status when the backup created a
// snapshot but could not read some source files (restic 0.10+).
const incompleteSnapshotExitCode = 3

// ErrIncompleteSnapshot is returned, together with a BackupResult, when restic
// created the snapshot but skipped files it could not read. The snapshot
// exists in the repository: callers keep its ID (R-12, R-16).
var ErrIncompleteSnapshot = errors.New("restic: snapshot created, but some files could not be read")

// incompleteBackup reports whether err is restic's "snapshot created, some
// files unreadable" exit and the run produced a snapshot.
func incompleteBackup(err error, result *BackupResult) bool {
	var exitErr *exec.ExitError
	return result.SnapshotID != "" && errors.As(err, &exitErr) && exitErr.ExitCode() == incompleteSnapshotExitCode
}

// backupError turns restic's "repository does not exist" exit status into a
// RepositoryNotFoundError when the repository must exist; other errors are
// returned unchanged.
func backupError(dest Destination, err error) error {
	var exitErr *exec.ExitError
	if dest.MustExist && errors.As(err, &exitErr) && exitErr.ExitCode() == repositoryNotFoundExitCode {
		return RepositoryNotFoundError(dest.RepoURL)
	}
	return err
}

// BackupOptions carries the parameters for a backup run.
type BackupOptions struct {
	// Sources is the list of paths or docker-volume references to back up.
	Sources []string
	// Tags are attached to the resulting snapshot for filtering.
	Tags []string
	// ExcludePatterns are passed to restic as --exclude flags.
	ExcludePatterns []string
	// ExcludeCaches skips directories tagged with a CACHEDIR.TAG file
	// (--exclude-caches).
	ExcludeCaches bool
	// ExcludeIfPresent entries ("filename[:header]") are passed to restic as
	// --exclude-if-present flags: a directory holding such a file is skipped.
	ExcludeIfPresent []string
	// OneFileSystem keeps the backup on the file systems of its sources
	// (--one-file-system). Ignored on Windows, where restic refuses it.
	OneFileSystem bool
	// Host is recorded as the snapshot's hostname (--host). Set so a Dockerized
	// agent does not stamp its container ID, which changes on every recreate.
	// Empty leaves restic's default (os.Hostname).
	Host string
}

// StdinBackupOptions carries the parameters for a backup whose content is the
// standard output of a command restic executes itself
// (--stdin-from-command), so nothing is ever written to a temporary file on
// the agent.
type StdinBackupOptions struct {
	// Command is the user-supplied command line. It is run through the host
	// shell so pipes and redirects work (e.g. "pg_dump db | gzip").
	Command string
	// Filename is the name the stream is stored under inside the snapshot.
	Filename string
	// Tags are attached to the resulting snapshot. This source's own tag is
	// the only one set, so its retention pool never overlaps the policy's
	// regular snapshots (see Forget).
	Tags []string
	// Host is recorded as the snapshot's hostname (--host); see BackupOptions.
	Host string
}

// LsEntry represents a single file or directory returned by `restic ls --json`.
type LsEntry struct {
	Path  string `json:"path"`
	Type  string `json:"type"` // "file" or "dir"
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
}

// SnapshotInfo holds the metadata of a single snapshot returned by restic.
type SnapshotInfo struct {
	ID       string   `json:"id"`
	Time     string   `json:"time"`
	Paths    []string `json:"paths"`
	Tags     []string `json:"tags"`
	Hostname string   `json:"hostname"`
	Username string   `json:"username"`
	// ShortID is the 8-character abbreviated snapshot ID.
	ShortID string `json:"short_id"`
	// Summary carries the per-snapshot statistics restic records since 0.17.
	// Absent for snapshots written by older versions, leaving the fields zero.
	Summary SnapshotSummary `json:"summary"`
}

// SnapshotSummary holds the statistics restic records about a snapshot. It
// decodes both the summary stored in a snapshot (`restic snapshots --json`)
// and the summary event of `restic backup --json`, which carry the same
// fields.
type SnapshotSummary struct {
	// BackupStart and BackupEnd bound the restic run that created the
	// snapshot. Zero when restic recorded no summary.
	BackupStart time.Time `json:"backup_start"`
	BackupEnd   time.Time `json:"backup_end"`
	// FilesNew, FilesChanged and FilesUnmodified count the files by how they
	// compare with the parent snapshot.
	FilesNew        int64 `json:"files_new"`
	FilesChanged    int64 `json:"files_changed"`
	FilesUnmodified int64 `json:"files_unmodified"`
	// TotalFilesProcessed and TotalBytesProcessed are the number and the
	// logical size of the files the backup read.
	TotalFilesProcessed int64 `json:"total_files_processed"`
	TotalBytesProcessed int64 `json:"total_bytes_processed"`
	// DataAdded is what the snapshot added to the repository after
	// deduplication.
	DataAdded int64 `json:"data_added"`
	// DataAddedPacked is the footprint the snapshot added to the repository
	// after compression and deduplication — the size recorded for snapshots.
	DataAddedPacked int64 `json:"data_added_packed"`
}

// AddedBytes is the footprint the snapshot added to the repository:
// DataAddedPacked, or DataAdded when restic reported no packed size. It is
// recorded as the snapshot's size so per-snapshot and per-day figures
// reconcile with the destination's real repo size — TotalBytesProcessed is
// the logical source size and would double-count across snapshots.
func (s SnapshotSummary) AddedBytes() int64 {
	if s.DataAddedPacked == 0 {
		return s.DataAdded
	}
	return s.DataAddedPacked
}

// RetentionPolicy mirrors the keep_* fields from db.Policy.
type RetentionPolicy struct {
	Last    int
	Hourly  int
	Daily   int
	Weekly  int
	Monthly int
	Yearly  int
}

// IsEnabled reports whether the policy has at least one non-zero keep rule.
// A zero policy means retention is disabled; Forget should be skipped entirely.
func (p RetentionPolicy) IsEnabled() bool {
	return p.Last > 0 || p.Hourly > 0 || p.Daily > 0 ||
		p.Weekly > 0 || p.Monthly > 0 || p.Yearly > 0
}

// ProgressEvent represents a single JSON event emitted by restic --json.
// Only the fields relevant to progress reporting are decoded; the rest are
// ignored. The raw JSON line is also preserved so callers can forward it
// verbatim to the server log stream.
type ProgressEvent struct {
	// MessageType is "status", "summary", or "error" for backup;
	// "check-ok" or "check-error" for check operations.
	MessageType string  `json:"message_type"`
	PercentDone float64 `json:"percent_done"`
	FilesNew    uint64  `json:"files_new"`
	FilesDone   uint64  `json:"files_done"`
	BytesDone   uint64  `json:"bytes_done"`
	TotalFiles  uint64  `json:"total_files"`
	TotalBytes  uint64  `json:"total_bytes"`

	// Summary-only fields — only present when MessageType == "summary".
	// SnapshotID is the full SHA256 ID of the snapshot created by this backup run.
	// The other summary figures are decoded from Raw (see summaryInterceptor).
	SnapshotID string `json:"snapshot_id"`

	// Raw is the original JSON line, forwarded as-is to the log stream.
	Raw string `json:"-"`
}

// BackupResult holds the outcome of a completed backup run, extracted from
// the restic --json summary event. It is returned by Backup() alongside any
// error so the caller can report per-destination metrics to the server.
type BackupResult struct {
	// SnapshotID is the full ID of the snapshot created by this run.
	// Empty if the backup failed before creating a snapshot.
	SnapshotID string
	// Summary holds the figures of the restic summary event.
	Summary SnapshotSummary
}

// ProgressFunc is called for each progress event emitted during a long-running
// operation. Returning an error from ProgressFunc cancels the operation.
// It is always called from the same goroutine that reads restic's stdout, so
// implementations must not block for long.
type ProgressFunc func(event ProgressEvent) error

// Wrapper executes backup operations using the embedded restic and rclone
// binaries. Create instances with NewWrapper.
type Wrapper struct {
	resticBin string // absolute path to the extracted restic binary
	rcloneBin string // absolute path to the extracted rclone binary
	logger    *zap.Logger

	// cacheDir is restic's cache directory, under the agent's state directory
	// so that it outlives a container recreate: without it restic falls back
	// to $HOME/.cache, which in Docker is not on a volume, and downloads every
	// repository's index again after each image update (#455). Empty means
	// restic's own default. Applied in buildCmd.
	cacheDir string

	// defaultLimits are the agent-wide transfer rate limits, see
	// SetDefaultLimits. Applied in buildCmd.
	defaultLimits Limits

	// privateDir is a private (0700) directory, created on first use, that
	// holds the known_hosts files of SFTP destinations with a pinned host key
	// and the CA bundles of S3 destinations with a custom CA.
	privateDirOnce sync.Once
	privateDir     string
	privateDirErr  error
}

// NewWrapper extracts the embedded binaries (if needed) and returns a ready
// Wrapper. This should be called once at agent startup.
func NewWrapper(extractor *Extractor, logger *zap.Logger) (*Wrapper, error) {
	resticBin, err := extractor.ResticPath()
	if err != nil {
		return nil, fmt.Errorf("restic: failed to prepare restic binary: %w", err)
	}

	rcloneBin, err := extractor.RclonePath()
	if err != nil {
		return nil, fmt.Errorf("restic: failed to prepare rclone binary: %w", err)
	}

	return &Wrapper{
		resticBin: resticBin,
		rcloneBin: rcloneBin,
		logger:    logger.Named("restic"),
		cacheDir:  filepath.Join(extractor.stateDir, "cache"),
	}, nil
}

// NewWrapperWithBinaries returns a Wrapper that runs the given binaries as-is,
// skipping extraction. Intended for tests in other packages that need to
// drive the executor against a fake restic script.
func NewWrapperWithBinaries(resticBin, rcloneBin string, logger *zap.Logger) *Wrapper {
	return &Wrapper{
		resticBin: resticBin,
		rcloneBin: rcloneBin,
		logger:    logger.Named("restic"),
	}
}

// Init initialises the restic repository at dest if it does not exist yet.
// Idempotent: if the repository is already initialised the error is silenced.
//
// Inits of the same repository URL never run side by side in this process.
// `restic init` checks for an existing config and only then writes its own key
// and config, so two concurrent inits of one new repository both pass the
// check, and the config written last is encrypted with a master key the other
// key does not open: the repository is damaged for good ("config or key ... is
// damaged: ciphertext verification failed"). This happens when several
// policies that share a new repository start at the same time. Serialised, the
// second init finds the config the first one wrote and is a no-op.
func (w *Wrapper) Init(ctx context.Context, dest Destination) error {
	unlock, err := repoInitLocks.lock(ctx, dest.RepoURL)
	if err != nil {
		return err
	}
	defer unlock()
	err = w.run(ctx, dest, []string{"init"})
	if err != nil && strings.Contains(err.Error(), "already") {
		return nil
	}
	return err
}

// repoInitLocks serialises Init per repository URL across every Wrapper of
// the agent process.
var repoInitLocks = keyedLocks{held: make(map[string]chan struct{})}

// keyedLocks is a set of mutexes keyed by string whose lock gives up when the
// context ends, so a cancelled job does not keep waiting behind another job's
// init.
type keyedLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

// lock takes the lock for key and returns its release function, or the
// context error if ctx ends first.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	ch, ok := k.held[key]
	if !ok {
		ch = make(chan struct{}, 1)
		k.held[key] = ch
	}
	k.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// buildBackupArgs constructs the restic backup argument slice for the given
// options. goos mirrors runtime.GOOS and is a parameter so the function can
// be tested without cross-compiling.
//
// Sources are appended after a "--" end-of-options marker so that a source
// path beginning with "-" (e.g. "--password-command=...") can never be
// interpreted by restic as a flag: without the marker, restic accepts global
// flags after the backup subcommand, and --password-command in particular
// runs an arbitrary shell command to obtain the repository password.
func buildBackupArgs(opts BackupOptions, goos string) []string {
	args := []string{"backup", "--json"}
	if goos == "windows" {
		// VSS creates a consistent snapshot of locked/in-use files.
		// Requires the agent to run with Administrator privileges.
		args = append(args, "--use-fs-snapshot")
	}
	for _, tag := range opts.Tags {
		args = append(args, "--tag", tag)
	}
	for _, ex := range opts.ExcludePatterns {
		args = append(args, "--exclude", ex)
	}
	if opts.ExcludeCaches {
		args = append(args, "--exclude-caches")
	}
	for _, name := range opts.ExcludeIfPresent {
		args = append(args, "--exclude-if-present", name)
	}
	// restic fails the whole backup with --one-file-system on Windows, so the
	// option is left out there (Backup logs it) rather than breaking every run
	// of a policy shared by Linux and Windows agents.
	if opts.OneFileSystem && goos != "windows" {
		args = append(args, "--one-file-system")
	}
	if opts.Host != "" {
		args = append(args, "--host", opts.Host)
	}
	args = append(args, "--")
	args = append(args, opts.Sources...)
	return args
}

// Backup runs a restic backup for the given destination and sources.
// Progress events are forwarded to onProgress as they arrive on stdout.
// onProgress may be nil if the caller does not need live progress.
//
// Returns a BackupResult with snapshot metadata extracted from the restic
// summary event, and an error if the backup fails. A non-zero restic exit
// code is always wrapped in the returned error with stderr included. When
// restic created the snapshot but could not read some files (exit 3), both
// the result and an error wrapping ErrIncompleteSnapshot are returned.
func (w *Wrapper) Backup(ctx context.Context, dest Destination, opts BackupOptions, onProgress ProgressFunc) (*BackupResult, error) {
	if err := w.prepareRepository(ctx, dest); err != nil {
		return nil, err
	}

	if opts.OneFileSystem && runtime.GOOS == "windows" {
		w.logger.Warn("one-file-system is not supported by restic on Windows, backing up without it")
	}
	args := buildBackupArgs(opts, runtime.GOOS)

	var result BackupResult
	if err := w.runWithProgress(ctx, dest, args, summaryInterceptor(&result, onProgress)); err != nil {
		if incompleteBackup(err, &result) {
			return &result, fmt.Errorf("%w (snapshot %s): %w", ErrIncompleteSnapshot, result.SnapshotID, err)
		}
		return nil, backupError(dest, err)
	}
	return &result, nil
}

// summaryInterceptor wraps onProgress to intercept the restic summary event
// and extract snapshot metadata into result. The summary event is the last
// event emitted by restic on successful completion — it carries snapshot_id
// and byte counts. Shared by Backup and BackupFromCommand.
func summaryInterceptor(result *BackupResult, onProgress ProgressFunc) ProgressFunc {
	return func(ev ProgressEvent) error {
		if ev.MessageType == "summary" {
			result.SnapshotID = ev.SnapshotID
			// The line already decoded as a ProgressEvent, so it is valid
			// JSON: an error can only be a field of an unexpected type, which
			// is left at zero. The figures are informational, the snapshot
			// exists either way.
			_ = json.Unmarshal([]byte(ev.Raw), &result.Summary)
		}
		if onProgress != nil {
			return onProgress(ev)
		}
		return nil
	}
}

// buildStdinBackupArgs constructs the restic argument slice for a backup that
// reads its content from a command's stdout. goos mirrors runtime.GOOS and is
// a parameter so the function can be tested without cross-compiling.
//
// The command is appended after a "--" end-of-options marker for the same
// reason source paths are in buildBackupArgs: without it restic would parse a
// leading "-" as one of its own global flags (--password-command in
// particular runs an arbitrary command to obtain the repository password).
//
// restic runs the command with its own environment, which holds the
// repository password and the backend credentials. hidden names those
// variables: the shell removes them before it runs the command (see
// shellArgv).
//
// Deliberately absent: --use-fs-snapshot (there is no filesystem to
// snapshot) and --exclude (there is a single stream, nothing to exclude).
func buildStdinBackupArgs(opts StdinBackupOptions, hidden []string, goos string) []string {
	args := []string{"backup", "--json", "--stdin-from-command"}
	if opts.Filename != "" {
		args = append(args, "--stdin-filename", opts.Filename)
	}
	for _, tag := range opts.Tags {
		args = append(args, "--tag", tag)
	}
	if opts.Host != "" {
		args = append(args, "--host", opts.Host)
	}
	args = append(args, "--")
	return append(args, shellArgv(opts.Command, hidden, goos)...)
}

// envNameRe matches the variable names shellArgv can remove. Every name it is
// given comes from resticEnv and matches; anything else is refused rather
// than passed to the shell.
var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// shellArgv wraps a command string in the host shell, matching how hooks are
// executed (agent/internal/hooks/runner.go) so a command source and a hook
// behave identically for the same string.
//
// The variables named in hidden are removed first. On Unix a first shell
// unsets them and execs the shell that runs the command, which is passed as
// an argument ("$1"), never spliced into the script: the user's command is run
// exactly as written. On Windows, "set NAME=" removes a variable from cmd's
// environment before the command runs.
func shellArgv(command string, hidden []string, goos string) []string {
	if goos == "windows" {
		var clear strings.Builder
		for _, name := range hidden {
			clear.WriteString("set " + name + "=& ")
		}
		return []string{"cmd", "/C", clear.String() + command}
	}
	if len(hidden) == 0 {
		return []string{"/bin/sh", "-c", command}
	}
	return []string{"/bin/sh", "-c", "unset " + strings.Join(hidden, " ") + `; exec /bin/sh -c "$1"`, "sh", command}
}

// BackupFromCommand runs a restic backup whose content is produced by
// executing opts.Command and reading its standard output — restic runs the
// command itself (--stdin-from-command), so nothing is ever written to a
// temporary file on the agent. Progress events are forwarded to onProgress
// exactly like Backup. A non-zero exit from the command cancels the backup.
func (w *Wrapper) BackupFromCommand(ctx context.Context, dest Destination, opts StdinBackupOptions, onProgress ProgressFunc) (*BackupResult, error) {
	if err := w.prepareRepository(ctx, dest); err != nil {
		return nil, err
	}

	hidden := w.commandSourceHiddenEnv(dest)
	for _, name := range hidden {
		if !envNameRe.MatchString(name) {
			return nil, fmt.Errorf("restic: cannot hide variable %q from the command source: not a valid name", name)
		}
	}
	args := buildStdinBackupArgs(opts, hidden, runtime.GOOS)

	var result BackupResult
	if err := w.runWithProgress(ctx, dest, args, summaryInterceptor(&result, onProgress)); err != nil {
		return nil, backupError(dest, err)
	}
	return &result, nil
}

// Forget runs restic forget --prune to apply the retention policy.
// It removes snapshot metadata and frees storage in a single pass.
//
// tags scopes the retention to the snapshots that carry them, so a policy only
// ever prunes its own snapshots. Without it restic considers every snapshot in
// the repository, and a destination shared by two policies would have both
// pruned by whichever policy ran last — effectively applying the most
// aggressive retention to everything. Callers pass the same tags used for the
// backup, so the filter is symmetric by construction. tags must not be empty:
// see buildForgetArgs.
func (w *Wrapper) Forget(ctx context.Context, dest Destination, policy RetentionPolicy, tags []string) error {
	if !policy.IsEnabled() {
		return nil
	}
	args, err := buildForgetArgs(policy, tags)
	if err != nil {
		return err
	}
	return w.run(ctx, dest, args)
}

// buildForgetArgs assembles the restic forget arguments for a retention policy
// scoped to tags. It returns an error when tags is empty rather than falling
// back to an unscoped forget: pruning nothing is recoverable, pruning another
// policy's snapshots is not.
func buildForgetArgs(policy RetentionPolicy, tags []string) ([]string, error) {
	if len(tags) == 0 {
		return nil, fmt.Errorf("restic: refusing to run forget without tags: an unscoped forget would prune snapshots belonging to other policies")
	}
	// --group-by paths,tags replaces restic's default host,paths. Grouping by
	// host split one pool into a separate group per container ID every time a
	// Dockerized agent was recreated, and keep-* rules were applied to each
	// group alone, so old groups were never pruned (#284). Every Arkeep
	// snapshot carries exactly one pool tag, so grouping by tags keeps each
	// pool separate — also when a sweep passes several pools' tags at once.
	// --cleanup-cache removes the cache directories of repositories this
	// agent has not used for 30 days (a destination deleted or moved), which
	// restic otherwise keeps forever in the persistent cache.
	args := []string{"forget", "--prune", "--json", "--cleanup-cache", "--group-by", "paths,tags"}
	for _, tag := range tags {
		args = append(args, "--tag", tag)
	}
	return appendKeepArgs(args, policy), nil
}

// appendKeepArgs appends the --keep-* flags of the policy's non-zero rules.
func appendKeepArgs(args []string, policy RetentionPolicy) []string {
	if policy.Last > 0 {
		args = append(args, "--keep-last", fmt.Sprintf("%d", policy.Last))
	}
	if policy.Hourly > 0 {
		args = append(args, "--keep-hourly", fmt.Sprintf("%d", policy.Hourly))
	}
	if policy.Daily > 0 {
		args = append(args, "--keep-daily", fmt.Sprintf("%d", policy.Daily))
	}
	if policy.Weekly > 0 {
		args = append(args, "--keep-weekly", fmt.Sprintf("%d", policy.Weekly))
	}
	if policy.Monthly > 0 {
		args = append(args, "--keep-monthly", fmt.Sprintf("%d", policy.Monthly))
	}
	if policy.Yearly > 0 {
		args = append(args, "--keep-yearly", fmt.Sprintf("%d", policy.Yearly))
	}
	return args
}

// Check modes: how much of the repository restic check reads.
const (
	CheckModeStructure = "structure" // repository structure and metadata only
	CheckModeSubset    = "subset"    // plus CheckOptions.SubsetPercent of the pack data
	CheckModeFull      = "full"      // plus all pack data
	CheckModeRolling   = "rolling"   // plus part RollingPart of RollingParts of the pack data
)

// maxCheckRollingParts is the most parts restic check --read-data-subset=n/t
// splits the pack data into.
const maxCheckRollingParts = 256

// CheckOptions selects how much of the repository Check reads.
type CheckOptions struct {
	Mode          string // one of the CheckMode constants
	SubsetPercent int    // 1-100, used by CheckModeSubset only
	// RollingPart of RollingParts is the part a CheckModeRolling check
	// reads. restic assigns each pack to one part by its ID, so reading
	// parts 1 to RollingParts in turn reads every pack once.
	RollingPart  int
	RollingParts int
}

// CheckResult is the outcome of a restic check, read from what restic wrote
// to stderr: the errors found, the repair commands it suggests, or the reason
// it could not run at all.
type CheckResult struct {
	// Damaged is set when restic checked the repository and found errors.
	Damaged bool
	// BrokenPacks lists the damaged pack files, taken from the
	// `restic repair packs` command restic suggests.
	BrokenPacks []string
	// Messages are the non-empty lines restic wrote to stderr.
	Messages []string
	// Fatal is the error that stopped restic, the last paragraph of its
	// stderr. Empty when the check succeeded.
	Fatal string
}

// Check phases reported in CheckProgress.Phase, in the order restic runs them.
const (
	CheckPhaseIndex     = "index"     // loading the repository index
	CheckPhasePacks     = "packs"     // checking the pack files in the index
	CheckPhaseStructure = "structure" // checking snapshots, trees and blobs
	CheckPhaseData      = "data"      // reading pack data (subset and full modes)
)

// CheckProgress is a live progress update of a check (issue #550). restic
// check --json reports no progress at all, so Check runs restic in text mode
// and builds these from its phase and counter lines.
type CheckProgress struct {
	MessageType string `json:"message_type"` // always "check_status"
	Phase       string `json:"phase"`        // one of the CheckPhase constants
	Done        uint64 `json:"done"`         // items done, when restic counts them
	Total       uint64 `json:"total"`        // items in the phase, 0 when unknown
	Unit        string `json:"unit"`         // what restic counts: "snapshots" or "packs"
}

// checkProgressFPS is how many counter lines per second restic check prints.
// Without a terminal it prints a counter only once it finishes, unless
// RESTIC_PROGRESS_FPS asks for updates.
const checkProgressFPS = "1"

// Check verifies the integrity of the repository (issue #307), calling
// onProgress as restic moves through its phases (issue #550). The returned
// CheckResult is filled in whenever restic ran, including when the check
// fails: the error then says it failed, the result says why.
func (w *Wrapper) Check(ctx context.Context, dest Destination, opts CheckOptions, onProgress func(CheckProgress)) (*CheckResult, error) {
	args, err := buildCheckArgs(opts)
	if err != nil {
		return nil, err
	}

	var result CheckResult
	err = w.withLockRetry(ctx, dest, func() error {
		cmd := w.buildCmd(ctx, dest, args)
		cmd.Env = append(cmd.Env, "RESTIC_PROGRESS_FPS="+checkProgressFPS)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return fmt.Errorf("restic: failed to open stdout pipe: %w", err)
		}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("restic: failed to start: %w", err)
		}
		readCheckProgress(stdout, onProgress)
		// Drain what is left if reading stopped early, so restic never
		// blocks on a full pipe.
		_, _ = io.Copy(io.Discard, stdout)
		runErr := cmd.Wait()
		result = parseCheckErrors(stderr.String(), runErr != nil)
		if runErr != nil {
			return commandError(runErr, stderr.String())
		}
		return nil
	})
	return &result, err
}

// buildCheckArgs builds the restic check arguments for opts. There is no
// --json: in JSON mode restic check reports no progress (see CheckProgress).
func buildCheckArgs(opts CheckOptions) ([]string, error) {
	args := []string{"check"}
	switch opts.Mode {
	case CheckModeStructure:
	case CheckModeSubset:
		if opts.SubsetPercent < 1 || opts.SubsetPercent > 100 {
			return nil, fmt.Errorf("restic: check subset percent must be between 1 and 100, got %d", opts.SubsetPercent)
		}
		args = append(args, fmt.Sprintf("--read-data-subset=%d%%", opts.SubsetPercent))
	case CheckModeFull:
		args = append(args, "--read-data")
	case CheckModeRolling:
		if opts.RollingParts < 2 || opts.RollingParts > maxCheckRollingParts {
			return nil, fmt.Errorf("restic: check rolling parts must be between 2 and %d, got %d", maxCheckRollingParts, opts.RollingParts)
		}
		if opts.RollingPart < 1 || opts.RollingPart > opts.RollingParts {
			return nil, fmt.Errorf("restic: check rolling part must be between 1 and %d, got %d", opts.RollingParts, opts.RollingPart)
		}
		args = append(args, fmt.Sprintf("--read-data-subset=%d/%d", opts.RollingPart, opts.RollingParts))
	default:
		return nil, fmt.Errorf("restic: unknown check mode %q", opts.Mode)
	}
	return args, nil
}

// checkCounterLine matches the counter restic check prints while it works,
// "[0:01] 34.69%  17 / 49 packs", or "[0:07]          12 packs" when it does
// not know the total.
var checkCounterLine = regexp.MustCompile(`^\[[0-9:]+\]\s+(?:[0-9.]+%\s+)?([0-9]+)(?: / ([0-9]+))? (.+)$`)

// checkPhase returns the phase a line of restic check's stdout starts, or ""
// for any other line.
func checkPhase(line string) string {
	switch {
	case line == "load indexes":
		return CheckPhaseIndex
	case line == "check all packs":
		return CheckPhasePacks
	case line == "check snapshots, trees and blobs":
		return CheckPhaseStructure
	case strings.HasPrefix(line, "read "):
		// "read all data", "read 5.0% of data packs", "read group #1 of ..."
		return CheckPhaseData
	}
	return ""
}

// readCheckProgress reads restic check's stdout and calls onProgress, if not
// nil, at each phase and counter line. Other lines are ignored.
func readCheckProgress(stdout io.Reader, onProgress func(CheckProgress)) {
	phase := ""
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		progress := CheckProgress{MessageType: "check_status"}
		if p := checkPhase(line); p != "" {
			phase = p
		} else if m := checkCounterLine.FindStringSubmatch(line); m != nil && phase != "" {
			progress.Done, _ = strconv.ParseUint(m[1], 10, 64)
			progress.Total, _ = strconv.ParseUint(m[2], 10, 64)
			progress.Unit = m[3]
		} else {
			continue
		}
		progress.Phase = phase
		if onProgress != nil {
			onProgress(progress)
		}
	}
}

// checkFoundErrors is the last line restic check writes when it checked the
// repository and found errors, as opposed to failing before or during the
// check (a wrong password, a lock held by another operation).
const checkFoundErrors = "Fatal: repository contains errors"

// parseCheckErrors reads restic check's stderr; failed reports whether restic
// exited with an error.
func parseCheckErrors(stderr string, failed bool) CheckResult {
	var result CheckResult
	stderr = strings.TrimSpace(strings.ReplaceAll(stderr, "\r\n", "\n"))
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		result.Messages = append(result.Messages, line)
		if ids, ok := strings.CutPrefix(line, "restic repair packs "); ok {
			result.BrokenPacks = append(result.BrokenPacks, strings.Fields(ids)...)
		}
	}
	if !failed || len(result.Messages) == 0 {
		return result
	}
	result.Damaged = result.Messages[len(result.Messages)-1] == checkFoundErrors
	// restic ends with the fatal error, which can span several lines (a held
	// lock), after a blank line when it follows other messages.
	paragraphs := strings.Split(stderr, "\n\n")
	result.Fatal = strings.TrimSpace(paragraphs[len(paragraphs)-1])
	return result
}

// Snapshots returns the list of snapshots stored in the repository.
func (w *Wrapper) Snapshots(ctx context.Context, dest Destination) ([]SnapshotInfo, error) {
	args := []string{"snapshots", "--json", "--no-lock"}

	out, err := w.output(ctx, dest, args)
	if err != nil {
		return nil, err
	}

	var snapshots []SnapshotInfo
	if err := json.Unmarshal(out, &snapshots); err != nil {
		return nil, fmt.Errorf("restic: failed to parse snapshots output: %w", err)
	}
	return snapshots, nil
}

// SnapshotsFailFast is Snapshots for someone waiting on the answer, such as an
// import of an existing repository. restic retries a failed backend request
// with backoff for many minutes, even when the connection is refused, so the
// caller would give up long before learning why. SnapshotsFailFast stops restic
// at the first retried request and returns that request's error instead.
func (w *Wrapper) SnapshotsFailFast(ctx context.Context, dest Destination) ([]SnapshotInfo, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var stdout bytes.Buffer
	stderr := &retryWatcher{onRetry: cancel}
	cmd := w.buildCmd(ctx, dest, []string{"snapshots", "--json", "--no-lock"})
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if stderr.cause != "" {
		return nil, fmt.Errorf("restic: cannot reach the repository: %s", stderr.cause)
	}
	if err != nil {
		return nil, commandError(err, stderr.buf.String())
	}

	var snapshots []SnapshotInfo
	if err := json.Unmarshal(stdout.Bytes(), &snapshots); err != nil {
		return nil, fmt.Errorf("restic: failed to parse snapshots output: %w", err)
	}
	return snapshots, nil
}

// retryMarker introduces the error in the line restic writes to stderr before
// retrying a failed backend request, e.g.
//
//	Stat(<config/>) returned error, retrying after 1.46s: Head "http://:***@host/config": dial tcp host: connect: connection refused
//
// restic redacts the password in the URL it prints.
const retryMarker = " returned error, retrying after "

// retryWatcher collects a restic command's stderr and calls onRetry once, at
// the first line announcing a retried backend request, keeping its error in
// cause. exec writes stderr from a single goroutine, and cause is read after
// the command has finished.
type retryWatcher struct {
	buf     bytes.Buffer
	partial []byte
	cause   string
	onRetry func()
}

func (r *retryWatcher) Write(p []byte) (int, error) {
	r.buf.Write(p)
	r.partial = append(r.partial, p...)
	for {
		i := bytes.IndexByte(r.partial, '\n')
		if i < 0 {
			break
		}
		r.checkLine(string(r.partial[:i]))
		r.partial = r.partial[i+1:]
	}
	return len(p), nil
}

func (r *retryWatcher) checkLine(line string) {
	if r.cause != "" {
		return
	}
	i := strings.Index(line, retryMarker)
	if i < 0 {
		return
	}
	// Skip the delay ("1.46s: ") that follows the marker.
	rest := line[i+len(retryMarker):]
	j := strings.Index(rest, ": ")
	if j < 0 {
		return
	}
	r.cause = strings.TrimSpace(rest[j+2:])
	r.onRetry()
}

// Restore restores a snapshot (or specific paths within it) to targetDir.
// snapshotID may be "latest" to restore the most recent snapshot.
// includePaths, if non-empty, limits restoration to those sub-paths inside the
// snapshot (each maps to a separate restic --include flag).
// excludePaths lists paths to skip during restore (e.g. read-only volume mounts).
// hostRoot, if non-empty, is the container path where the host filesystem is
// bind-mounted (e.g. "/hostfs"). When set, lchown failures on paths under
// hostRoot are silently tolerated: they occur because the host filesystem
// (typically Windows NTFS) does not support Unix ownership operations, but the
// file data is restored correctly. When empty (native Linux/Windows deployments),
// lchown errors are propagated as-is.
// On SELinux hosts the removal of a security label is always tolerated (issue
// #424, see isSELinuxLabelRemoval).
func (w *Wrapper) Restore(ctx context.Context, dest Destination, snapshotID, targetDir string, includePaths []string, excludePaths []string, hostRoot string) error {
	args := buildRestoreArgs(snapshotID, targetDir, includePaths, excludePaths, runtime.GOOS)
	return w.runRestoreJSON(ctx, dest, args, hostRoot)
}

// escapeGlob escapes the glob pattern characters in p, a literal path, so
// restic matches it exactly in --include and --exclude (verified with restic
// 0.19.1: an unescaped "app[1]" excludes "app1" instead). On Windows the backslash is
// the path separator and cannot escape, so p is returned unchanged there.
func escapeGlob(p, goos string) string {
	if goos == "windows" {
		return p
	}
	var b strings.Builder
	for _, r := range p {
		switch r {
		case '\\', '*', '?', '[':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// buildRestoreArgs constructs the restic restore argument slice. snapshotID
// is appended last, after a "--" end-of-options marker, so a snapshot ID (or
// "latest") can never be interpreted by restic as a flag — see
// buildBackupArgs for why this matters.
//
// On Linux, a restore to a folder (anything but the in-place sentinel "/")
// passes --exclude-xattr security.selinux (issue #424): the restored files
// take the SELinux label of the destination folder, as any new file there
// would, instead of a label saved on another path or host. Without it restic
// tries to remove the label the kernel gave the new file whenever the
// snapshot has none (a command source dump, a backup from a host without
// SELinux), which SELinux always refuses. An in-place restore keeps restoring
// the labels saved in the snapshot. goos is a parameter so the function can
// be tested without cross-compiling.
func buildRestoreArgs(snapshotID, targetDir string, includePaths []string, excludePaths []string, goos string) []string {
	args := []string{"restore", "--target", targetDir, "--json"}
	if goos == "linux" && targetDir != "/" {
		args = append(args, "--exclude-xattr", "security.selinux")
	}
	for _, p := range includePaths {
		args = append(args, "--include", escapeGlob(p, goos))
	}
	for _, ex := range excludePaths {
		args = append(args, "--exclude", escapeGlob(ex, goos))
	}
	args = append(args, "--", snapshotID)
	return args
}

// Ls returns the direct children of dir within snapshotID (non-recursive).
// It runs `restic ls --json <snapshotID> <dir>` and parses the newline-delimited
// JSON output. Without --recursive, restic lists only the immediate entries of
// dir, which keeps the response small and fast even on huge snapshots (the GUI
// expands one directory level at a time). The snapshot header line and the dir
// entry itself are skipped, so the result is exactly the directory's children.
// dir defaults to "/" (the snapshot root) when empty.
//
// See buildLsArgs for the flags.
func (w *Wrapper) Ls(ctx context.Context, dest Destination, snapshotID, dir string) ([]LsEntry, error) {
	if dir == "" {
		dir = "/"
	}
	cmd := w.buildCmd(ctx, dest, buildLsArgs(snapshotID, dir))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("restic: failed to open stdout pipe: %w", err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("restic: failed to start: %w", err)
	}

	var entries []LsEntry
	scanner := bufio.NewScanner(stdout)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 4*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		if strings.Contains(string(line), `"struct_type":"snapshot"`) {
			continue
		}
		var raw struct {
			Path  string `json:"path"`
			Type  string `json:"type"`
			Size  int64  `json:"size"`
			Mtime string `json:"mtime"`
		}
		if err := json.Unmarshal(line, &raw); err != nil {
			continue
		}
		if raw.Path == dir {
			// restic emits the queried directory itself; skip it so the result
			// contains only its direct children.
			continue
		}
		entries = append(entries, LsEntry{
			Path:  raw.Path,
			Type:  raw.Type,
			Size:  raw.Size,
			Mtime: raw.Mtime,
		})
	}
	if err := scanner.Err(); err != nil {
		killAndWait(cmd)
		return nil, fmt.Errorf("restic: error reading ls output: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		return nil, commandError(err, stderrBuf.String())
	}
	return entries, nil
}

// Dump writes the content of path within snapshotID to w: the file itself, or
// a ZIP archive of the directory when archive is true. The output is streamed,
// never buffered, so arbitrarily large files pass through in constant memory.
// A write error from w (the reader went away) makes restic fail on its stdout,
// and cancelling ctx stops it like any other restic command.
func (w *Wrapper) Dump(ctx context.Context, dest Destination, snapshotID, path string, archive bool, out io.Writer) error {
	cmd := w.buildCmd(ctx, dest, buildDumpArgs(snapshotID, path, archive))
	cmd.Stdout = out
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if err := cmd.Run(); err != nil {
		return commandError(err, stderrBuf.String())
	}
	return nil
}

// buildLsArgs constructs the restic ls argument slice.
//
// --no-lock: listing only reads the repository. Without it every directory
// opened in the GUI creates and deletes a lock file on the backend (two
// round trips on a remote one), and browsing fails while a prune holds the
// exclusive lock.
//
// The "--" end-of-options marker separates flags from the positional snapshotID
// and dir, so a dir that begins with "-" (it originates from a user-supplied
// ?path= query) can never be interpreted by restic as a flag.
func buildLsArgs(snapshotID, dir string) []string {
	return []string{"ls", "--json", "--no-lock", "--", snapshotID, dir}
}

// buildDumpArgs constructs the restic dump argument slice. As in Ls, the "--"
// end-of-options marker keeps a user-supplied path beginning with "-" from
// being interpreted as a flag.
func buildDumpArgs(snapshotID, path string, archive bool) []string {
	args := []string{"dump"}
	if archive {
		args = append(args, "--archive", "zip")
	}
	return append(args, "--", snapshotID, path)
}

// StatsResult holds the real on-disk footprint of a restic repository.
type StatsResult struct {
	// TotalSize is the deduplicated, compressed size of all data stored in the
	// repository (total_size from `restic stats --mode raw-data`), i.e. the
	// actual disk usage — not the logical size of the backed-up files.
	TotalSize uint64
}

// ClampInt64 converts a restic byte count to int64 (the type used by the gRPC
// and DB layers), saturating at math.MaxInt64 instead of wrapping negative.
func ClampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// Stats returns the repository's real on-disk size via
// `restic stats --mode raw-data --json`. Used to report per-destination usage.
// restic prints a progress line alongside the JSON on stdout, so the output is
// scanned for the JSON object line rather than unmarshalled wholesale.
func (w *Wrapper) Stats(ctx context.Context, dest Destination) (StatsResult, error) {
	cmd := w.buildCmd(ctx, dest, []string{"stats", "--mode", "raw-data", "--json"})
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return StatsResult{}, fmt.Errorf("restic: failed to open stdout pipe: %w", err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return StatsResult{}, fmt.Errorf("restic: failed to start: %w", err)
	}

	res, found, parseErr := parseResticStats(stdout)
	if parseErr != nil {
		killAndWait(cmd)
		return StatsResult{}, fmt.Errorf("restic: error reading stats output: %w", parseErr)
	}

	if err := cmd.Wait(); err != nil {
		return StatsResult{}, commandError(err, stderrBuf.String())
	}
	if !found {
		return StatsResult{}, fmt.Errorf("restic: stats returned no parsable JSON output")
	}
	return res, nil
}

// parseResticStats extracts the repository size from `restic stats --json`
// output. restic interleaves a human-readable progress line with the JSON
// object on stdout, so only lines that parse as a JSON object are considered;
// the last such object wins. found is false when no JSON object was present.
func parseResticStats(r io.Reader) (StatsResult, bool, error) {
	var raw struct {
		TotalSize uint64 `json:"total_size"`
	}
	found := false
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}
		found = true
	}
	if err := scanner.Err(); err != nil {
		return StatsResult{}, false, err
	}
	return StatsResult{TotalSize: raw.TotalSize}, found, nil
}

// runRestoreJSON runs restic restore --json, consuming stdout as a JSON event
// stream (to prevent pipe stalls) and capturing stderr separately.
// On exit error, only stderr is inspected for tolerated failures — mixing JSON
// stdout with text stderr via CombinedOutput would risk false-positive matches.
// lchown tolerance is applied only when hostRoot is non-empty (Docker deployments
// with a bind-mounted host filesystem); SELinux label removals are tolerated
// everywhere (see isOnlyToleratedRestoreErrors). Any other error is propagated
// unchanged.
func (w *Wrapper) runRestoreJSON(ctx context.Context, dest Destination, args []string, hostRoot string) error {
	return w.withLockRetry(ctx, dest, func() error {
		cmd := w.buildCmd(ctx, dest, args)

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return fmt.Errorf("restic: failed to open stdout pipe: %w", err)
		}
		var stderrBuf strings.Builder
		cmd.Stderr = &stderrBuf

		if err := cmd.Start(); err != nil {
			return fmt.Errorf("restic: failed to start: %w", err)
		}

		// Drain stdout to prevent the subprocess from blocking when its pipe buffer
		// fills up. Restore progress is not streamed to the UI; only the final
		// summary is kept, to tell whether anything matched.
		var empty bool
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if e, ok := emptyRestoreSummary(scanner.Bytes()); ok {
				empty = e
			}
		}
		if err := scanner.Err(); err != nil {
			killAndWait(cmd)
			return fmt.Errorf("restic: failed to read stdout: %w", err)
		}

		if err := cmd.Wait(); err != nil {
			stderr := strings.TrimSpace(stderrBuf.String())
			if isOnlyToleratedRestoreErrors(stderr, hostRoot) {
				return nil
			}
			return commandError(err, stderr)
		}
		if empty {
			return ErrNothingRestored
		}
		return nil
	})
}

// ErrNothingRestored is returned when restic restore succeeded but matched
// nothing in the snapshot, for example files to restore that the snapshot
// does not contain. restic exits 0 in that case, so without this check the
// job would succeed without writing a single file.
var ErrNothingRestored = errors.New("restic: nothing in the snapshot matched the files to restore")

// emptyRestoreSummary reports, for one line of `restic restore --json` output,
// whether it is the summary (ok) and whether that summary counts no entries
// (empty). total_files counts every restored entry, directories included, so
// it is zero only when the selection matched nothing; restic leaves it out of
// the JSON then.
func emptyRestoreSummary(line []byte) (empty, ok bool) {
	var ev struct {
		MessageType string `json:"message_type"`
		TotalFiles  uint64 `json:"total_files"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.MessageType != "summary" {
		return false, false
	}
	return ev.TotalFiles == 0, true
}

// isOnlyToleratedRestoreErrors returns true when every error restic
// encountered left the file data intact and is one of:
//
//   - an lchown/permission-denied failure on a path under hostRoot (only when
//     hostRoot is non-empty). This occurs during in-place restores when the
//     snapshot paths include host-OS mount point ancestors (e.g. /hostfs/c,
//     /hostfs/c/Users) that the container cannot chown because the underlying
//     filesystem (Windows NTFS) does not support Unix ownership. Errors on
//     paths outside hostRoot are always treated as real failures.
//   - the removal of an SELinux label (see isSELinuxLabelRemoval).
//
// Handles both output formats:
//   - JSON (restic --json): {"message_type":"error","error":{"message":"lchown ..."},"item":"..."}
//   - Plain text (fallback): "ignoring error for /hostfs/c: lchown /hostfs/c: permission denied"
func isOnlyToleratedRestoreErrors(stderr, hostRoot string) bool {
	foundTolerated := false
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// ── JSON format (restic --json emits errors to stderr as JSON objects) ──
		if strings.HasPrefix(line, "{") {
			var ev struct {
				MessageType string `json:"message_type"`
				Error       struct {
					Message string `json:"message"`
				} `json:"error"`
				Item string `json:"item"`
			}
			if err := json.Unmarshal([]byte(line), &ev); err == nil {
				switch ev.MessageType {
				case "error":
					isLchown := strings.Contains(ev.Error.Message, "lchown") &&
						strings.Contains(ev.Error.Message, "permission denied")
					isUnderHostRoot := hostRoot != "" && strings.HasPrefix(ev.Item, hostRoot)
					if (isLchown && isUnderHostRoot) || isSELinuxLabelRemoval(ev.Error.Message) {
						foundTolerated = true
						continue
					}
					return false // any other error → real failure
				case "exit_error":
					// {"message_type":"exit_error","code":1,"message":"Fatal: There were N errors\n"}
					// Acceptable summary when all individual errors are tolerated.
					continue
				}
				continue // other JSON event types on stderr — skip
			}
		}

		// ── Plain-text format (fallback for restic without --json) ───────────────
		// "ignoring error for /hostfs/c: lchown /hostfs/c: permission denied"
		if strings.HasPrefix(line, "ignoring error for ") {
			isLchown := strings.Contains(line, "lchown") && strings.Contains(line, "permission denied")
			isUnderHostRoot := hostRoot != "" && strings.Contains(line, hostRoot)
			if (isLchown && isUnderHostRoot) || isSELinuxLabelRemoval(line) {
				foundTolerated = true
				continue
			}
			return false
		}
		if strings.HasPrefix(line, "Fatal: There were ") && strings.HasSuffix(line, "errors") {
			continue
		}
		if strings.HasPrefix(line, "Fatal:") || strings.HasPrefix(line, "Error:") {
			return false
		}
	}
	return foundTolerated
}

// isSELinuxLabelRemoval reports whether msg is restic failing to remove the
// security.selinux xattr of a restored file (issue #424), e.g.
// "xattr.LRemove /restore/mysql-dump security.selinux: permission denied".
// restic removes the xattrs the snapshot does not have, but on an SELinux host
// the kernel labels every new file and refuses to remove a label, even for
// root and in permissive mode. The file data and the rest of its metadata are
// restored regardless, and the file keeps the label of its folder.
func isSELinuxLabelRemoval(msg string) bool {
	return strings.Contains(msg, "xattr.LRemove ") &&
		strings.HasSuffix(msg, " security.selinux: permission denied")
}

// commandError is the error of a failed restic run: restic's own message (see
// errorMessage), then err's text (the exit status). err stays wrapped, so
// callers can still read the exit code with errors.As (see isLockConflict).
func commandError(err error, stderr string) error {
	if msg := errorMessage(stderr); msg != "" {
		return fmt.Errorf("restic: %s (%w)", msg, err)
	}
	return fmt.Errorf("restic: command failed (%w)", err)
}

// maxErrorDetails caps the per-file errors errorMessage appends.
const maxErrorDetails = 3

// maxErrorFallback caps the stderr errorMessage returns when restic wrote no
// exit_error line; the tail is kept, since restic ends with the fatal error.
const maxErrorFallback = 2048

// errorMessage returns the human-readable message in restic's stderr. With
// --json, restic writes {"message_type":"exit_error","message":"Fatal: ..."}
// before exiting: its message is returned, followed by the messages of the
// per-file {"message_type":"error"} lines that caused it, if any. Otherwise
// the trimmed stderr is returned (its last maxErrorFallback bytes). A leading
// "Fatal: " is dropped either way.
func errorMessage(stderr string) string {
	var exitMsg string
	var details []string
	for _, line := range strings.Split(stderr, "\n") {
		var ev struct {
			MessageType string `json:"message_type"`
			Message     string `json:"message"`
			Error       struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) != nil {
			continue
		}
		switch ev.MessageType {
		case "exit_error":
			exitMsg = strings.TrimSpace(ev.Message)
		case "error":
			if ev.Error.Message != "" {
				details = append(details, ev.Error.Message)
			}
		}
	}
	if exitMsg == "" {
		msg := strings.TrimSpace(stderr)
		if len(msg) > maxErrorFallback {
			msg = "…" + strings.ToValidUTF8(msg[len(msg)-maxErrorFallback:], "")
		}
		return strings.TrimPrefix(msg, "Fatal: ")
	}
	msg := strings.TrimPrefix(exitMsg, "Fatal: ")
	if len(details) > maxErrorDetails {
		details = append(details[:maxErrorDetails], fmt.Sprintf("and %d more", len(details)-maxErrorDetails))
	}
	if len(details) > 0 {
		msg += ": " + strings.Join(details, "; ")
	}
	if hint := missingRcloneRemote(stderr); hint != "" {
		msg += ": " + hint
	}
	return msg
}

// rcloneMissingRemote matches rclone's plain-text stderr line for a remote
// that is not in its config file. restic's own exit_error only says "error
// talking HTTP to rclone", so without it the cause would be lost.
var rcloneMissingRemote = regexp.MustCompile(`didn't find section in config file \("([^"]*)"\)`)

// missingRcloneRemote explains a missing rclone remote found in stderr, naming
// the config file rclone read (it inherits RCLONE_CONFIG from the agent; the
// Docker image sets it). It returns "" when stderr reports no such error.
func missingRcloneRemote(stderr string) string {
	m := rcloneMissingRemote.FindStringSubmatch(stderr)
	if m == nil {
		return ""
	}
	config := os.Getenv("RCLONE_CONFIG")
	if config == "" {
		config = "rclone's default config file (~/.config/rclone/rclone.conf of the user running the agent)"
	}
	return fmt.Sprintf("rclone remote %q is not defined in %s", m[1], config)
}

// lockConflictExitCode is restic's dedicated, stable exit status for "unable
// to create lock in backend: repository is already locked" — distinct from
// its other error codes, so detecting it doesn't require matching the
// human-readable (and version-dependent) error string.
const lockConflictExitCode = 11

// isLockConflict reports whether err is restic exiting because it could not
// acquire a repository lock. err may be wrapped (e.g. via fmt.Errorf's %w),
// so this unwraps down to the underlying *exec.ExitError rather than doing a
// direct type assertion.
func isLockConflict(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	return exitErr.ExitCode() == lockConflictExitCode
}

// unlock runs `restic unlock` (without --remove-all) against dest's
// repository. This only removes locks restic itself judges stale — created
// more than 30 minutes ago, or created by a PID no longer running on this
// host — so it never touches a lock genuinely held by a live operation, even
// one running on a different host. Safe to call speculatively.
func (w *Wrapper) unlock(ctx context.Context, dest Destination) error {
	cmd := w.buildCmd(ctx, dest, []string{"unlock"})
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("restic: unlock failed: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// withLockRetry runs fn once. If fn fails because the repository is already
// locked, it attempts to clear a stale lock via unlock and, if that succeeds,
// runs fn again exactly once.
//
// This is what lets a backup recover from an exclusive lock orphaned by a
// forget/prune that was killed mid-run (see buildCmd's graceful-cancellation
// handling for the other half of this fix) instead of failing identically on
// every future run against the same destination. A second failure — including
// a fresh lock conflict, meaning some other operation is genuinely still
// running — is returned as-is; there is no unbounded retry loop.
func (w *Wrapper) withLockRetry(ctx context.Context, dest Destination, fn func() error) error {
	err := fn()
	if !isLockConflict(err) {
		return err
	}
	if unlockErr := w.unlock(ctx, dest); unlockErr != nil {
		// Could not confirm/clear the lock (e.g. it genuinely isn't stale) —
		// surface the original conflict rather than the unlock attempt's error.
		w.logger.Debug("restic: repository locked, unlock attempt did not clear it",
			zap.Error(unlockErr))
		return err
	}
	w.logger.Warn("restic: recovered from a stale repository lock, retrying")
	return fn()
}

// run executes a restic command and waits for it to finish.
// stderr is captured and included in the error if the command fails.
func (w *Wrapper) run(ctx context.Context, dest Destination, args []string) error {
	return w.withLockRetry(ctx, dest, func() error {
		cmd := w.buildCmd(ctx, dest, args)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return commandError(err, string(out))
		}
		return nil
	})
}

// output executes a restic command and returns its stdout as raw bytes.
func (w *Wrapper) output(ctx context.Context, dest Destination, args []string) ([]byte, error) {
	var result []byte
	err := w.withLockRetry(ctx, dest, func() error {
		cmd := w.buildCmd(ctx, dest, args)
		out, err := cmd.Output()
		if err != nil {
			stderr := ""
			if ee, ok := err.(*exec.ExitError); ok {
				stderr = string(ee.Stderr)
			}
			return commandError(err, stderr)
		}
		result = out
		return nil
	})
	return result, err
}

// runWithProgress executes a restic command, reading stdout line by line and
// parsing each line as a JSON progress event. Each event is forwarded to
// onProgress if non-nil. Stderr is collected and included in the error on
// failure.
//
// restic --json emits newline-delimited JSON objects on stdout. Each object
// has a "message_type" field that identifies the event kind. Non-JSON lines
// (e.g. deprecation warnings) are logged at debug level and skipped.
func (w *Wrapper) runWithProgress(ctx context.Context, dest Destination, args []string, onProgress ProgressFunc) error {
	return w.withLockRetry(ctx, dest, func() error {
		cmd := w.buildCmd(ctx, dest, args)

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return fmt.Errorf("restic: failed to open stdout pipe: %w", err)
		}

		// Collect stderr separately so it can be included in error messages.
		var stderrBuf strings.Builder
		cmd.Stderr = &stderrBuf

		if err := cmd.Start(); err != nil {
			return fmt.Errorf("restic: failed to start: %w", err)
		}

		// Read stdout line by line, parsing each as a JSON progress event.
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				continue
			}

			var event ProgressEvent
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				// Non-JSON line (e.g. a warning from an older restic version) —
				// skip silently. The raw line is not forwarded to avoid noise.
				continue
			}
			event.Raw = line

			if onProgress != nil {
				if err := onProgress(event); err != nil {
					// Caller signalled cancellation — kill the process.
					killAndWait(cmd)
					return fmt.Errorf("restic: progress callback cancelled: %w", err)
				}
			}
		}
		if err := scanner.Err(); err != nil {
			killAndWait(cmd)
			return fmt.Errorf("restic: failed to read stdout: %w", err)
		}

		if err := cmd.Wait(); err != nil {
			return commandError(err, stderrBuf.String())
		}
		return nil
	})
}

// killAndWait stops a restic process the caller gave up on and waits for it,
// so that it does not linger as a zombie holding its pipes (R-12). Errors are
// ignored: the process may already have exited, and the caller is returning
// its own error.
func killAndWait(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

// rcloneProgramOption returns the value of restic's "-o" flag that sets
// rclone.program to bin. restic parses it twice, so it is encoded twice:
//   - the option value is split like a shell command line, where whitespace
//     and backslashes outside quotes are separators: an unquoted
//     C:\ProgramData\Arkeep\bin\rclone.exe becomes the program "C:". The path
//     is therefore quoted, with single quotes if it contains a double quote.
//   - the flag itself is a comma-separated list read as CSV, which rejects a
//     quote inside an unquoted field. The whole option is therefore one quoted
//     CSV field, with the quotes in it doubled.
func rcloneProgramOption(bin string) string {
	quote := `"`
	if strings.Contains(bin, `"`) {
		quote = "'"
	}
	option := "rclone.program=" + quote + bin + quote
	return `"` + strings.ReplaceAll(option, `"`, `""`) + `"`
}

// buildCmd constructs the exec.Cmd for a restic invocation.
// It sets RESTIC_REPOSITORY, RESTIC_PASSWORD, and any backend-specific
// environment variables from dest.Env. For rclone destinations it also
// points restic at the embedded rclone binary via the "rclone.program" option.
// The transfer rate limits of dest (see limitsFor) are passed as restic's
// global --limit-upload and --limit-download flags.
func (w *Wrapper) buildCmd(ctx context.Context, dest Destination, args []string) *exec.Cmd {
	// Global flags go before the subcommand. Every restic command accepts
	// them, so they apply to backups, restores, checks, prunes and the rest
	// alike, whatever the backend.
	if limits := w.limitsFor(dest).args(); len(limits) > 0 {
		args = append(limits, args...)
	}

	// For rclone-backed destinations, tell restic where the embedded rclone
	// binary lives. restic does NOT read any RCLONE_BINARY env var: the only
	// way to override the rclone path is the rclone backend's "program" option,
	// passed as a global "-o" flag before the subcommand. Without this, restic
	// looks for "rclone" on $PATH and fails on hosts that have no system rclone.
	// SFTP destinations are also routed through rclone, so key off the repo URL
	// prefix rather than the destination type.
	if strings.HasPrefix(dest.RepoURL, "rclone:") {
		args = append([]string{"-o", rcloneProgramOption(w.rcloneBin)}, args...)
	}
	// The destination's typed S3 options, as global flags like the above.
	args = append(w.s3Options(dest), args...)

	cmd := exec.CommandContext(ctx, w.resticBin, args...)

	// By default, exec.CommandContext kills the process with SIGKILL the
	// instant ctx is cancelled — restic never gets a chance to run its own
	// shutdown handler, which releases its repository lock. Sending SIGINT
	// instead lets restic clean up (it explicitly handles this, same as a
	// user pressing Ctrl-C), avoiding an orphaned exclusive lock that would
	// otherwise block every future backup to this repository. WaitDelay is a
	// safety net: if restic doesn't exit within it, Go falls back to SIGKILL.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = cancelGracePeriod

	// Build environment: start from the current process env so that PATH,
	// HOME, and system variables are inherited, then overlay restic-specific
	// variables. This avoids having to enumerate every variable the OS needs.
	// The agent's own ARKEEP_* variables are left out: restic and rclone do
	// not use them, and a command source, which restic runs with its own
	// environment, must not see the agent secret.
	overlay, rejected := w.resticEnv(dest)
	if len(rejected) > 0 && w.logger != nil {
		w.logger.Warn("dropped destination env vars that are not on the backend allowlist",
			zap.Strings("keys", rejected))
	}
	env := append(childenv.Filter(cmd.Environ()), overlay...)

	cmd.Env = env
	return cmd
}

// resticEnv returns the "name=value" variables buildCmd adds for restic on top
// of the agent's environment: the repository, its password, the cache
// location and the destination's backend credentials. It also returns the
// names of the destination variables dropped because they are not on the
// backend allowlist.
func (w *Wrapper) resticEnv(dest Destination) (env []string, rejected []string) {
	env = []string{
		"RESTIC_REPOSITORY=" + dest.RepoURL,
		"RESTIC_PASSWORD=" + dest.Password,
	}
	// An operator who chose a cache location keeps it: restic reads
	// RESTIC_CACHE_DIR first, then XDG_CACHE_HOME.
	if w.cacheDir != "" && os.Getenv("RESTIC_CACHE_DIR") == "" && os.Getenv("XDG_CACHE_HOME") == "" {
		env = append(env, "RESTIC_CACHE_DIR="+w.cacheDir)
	}

	allowed, rejected := filterDestEnv(dest.Env)
	for k, v := range allowed {
		switch name := strings.ToUpper(k); {
		case name == sftpKnownHostsEnv:
			env = append(env, sftpRcloneEnvPrefix+"KNOWN_HOSTS_FILE="+w.knownHostsFile(v))
		case name == s3provider.EnvCACert:
			// Like the known_hosts file: the server sends the content,
			// never a path, so it cannot point restic at a file of its
			// choosing.
			if strings.TrimSpace(v) != "" {
				env = append(env, "RESTIC_CACERT="+w.caCertFile(v))
			}
		case s3OptionEnv[name]:
			// Turned into "-o s3.*" flags by s3Options.
		default:
			env = append(env, k+"="+v)
		}
	}
	return env, rejected
}

// s3Options returns the "-o s3.*" restic flags for the typed options of an
// S3 destination (s3provider.Env*). Each value is checked again with the
// rules the server applied when the destination was saved: an invalid one
// is dropped and logged, never passed to restic. Options only apply to an S3
// repository.
func (w *Wrapper) s3Options(dest Destination) []string {
	if !strings.HasPrefix(dest.RepoURL, "s3:") {
		return nil
	}
	var opts []string
	if v, ok := destEnvValue(dest.Env, s3provider.EnvBucketLookup); ok {
		if v != "" && s3provider.ValidBucketLookup(v) {
			opts = append(opts, "-o", "s3.bucket-lookup="+v)
		} else {
			w.logInvalidOption(s3provider.EnvBucketLookup)
		}
	}
	if v, ok := destEnvValue(dest.Env, s3provider.EnvStorageClass); ok {
		if v != "" && s3provider.CheckStorageClass(v) == nil {
			opts = append(opts, "-o", "s3.storage-class="+v)
		} else {
			w.logInvalidOption(s3provider.EnvStorageClass)
		}
	}
	if v, ok := destEnvValue(dest.Env, s3provider.EnvListObjectsV1); ok {
		if v == "true" {
			opts = append(opts, "-o", "s3.list-objects-v1=true")
		} else {
			w.logInvalidOption(s3provider.EnvListObjectsV1)
		}
	}
	return opts
}

// logInvalidOption logs a destination option that s3Options dropped.
func (w *Wrapper) logInvalidOption(name string) {
	if w.logger != nil {
		w.logger.Warn("dropped an invalid destination option", zap.String("option", name))
	}
}

// commandSourceHiddenEnv returns the names of the variables a command source
// must not see: those resticEnv sets for restic (repository password, backend
// credentials...), which restic would otherwise pass on to the command it
// runs. The agent's own variables are already absent from restic's
// environment.
func (w *Wrapper) commandSourceHiddenEnv(dest Destination) []string {
	env, _ := w.resticEnv(dest)
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// knownHostsFile writes the known_hosts content of an SFTP destination to a
// private file and returns its path (see privateFile). On failure rclone gets
// a path it cannot open, so it fails instead of connecting without checking
// the host key.
func (w *Wrapper) knownHostsFile(content string) string {
	return w.privateFile(content, "known_hosts", "the SFTP host key cannot be checked")
}

// caCertFile writes the custom CA bundle of an S3 destination to a private
// file and returns its path (see privateFile). On failure restic gets a path
// it cannot open and fails, rather than falling back to the system roots.
func (w *Wrapper) caCertFile(content string) string {
	return w.privateFile(content, "ca.pem", "the custom CA of the destination cannot be used")
}

// privateFile writes content to a file named after its hash in the
// wrapper's private directory and returns its path. The directory is created
// with a random name and mode 0700, so no other local user can plant a file
// there. On failure it logs why, with consequence, and returns a path named
// after name that cannot be opened.
func (w *Wrapper) privateFile(content, name, consequence string) string {
	w.privateDirOnce.Do(func() {
		w.privateDir, w.privateDirErr = os.MkdirTemp("", "arkeep-private-")
	})
	unavailable := filepath.Join(os.DevNull, name)
	if w.privateDirErr != nil {
		w.logError("cannot create the private directory: "+consequence, w.privateDirErr)
		return unavailable
	}
	sum := sha256.Sum256([]byte(content))
	path := filepath.Join(w.privateDir, hex.EncodeToString(sum[:]))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		w.logError("cannot write the "+name+" file: "+consequence, err)
		return unavailable
	}
	return path
}

// logError logs through the wrapper's logger, which tests may leave unset.
func (w *Wrapper) logError(msg string, err error) {
	if w.logger != nil {
		w.logger.Error(msg, zap.Error(err))
	}
}
