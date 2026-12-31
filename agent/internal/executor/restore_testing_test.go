package executor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
	"github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/restoretest"
)

// These tests run whole restore test jobs against real restic repositories.

// writeFiles creates files (host path to content) in the test's source tree.
func (env *e2eEnv) writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for p, content := range files {
		h := env.hostPath(p)
		if err := os.MkdirAll(filepath.Dir(h), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// restoreTest runs a restore test job and returns its reported result. It
// always checks that nothing is left in the scratch folder.
func (env *e2eEnv) restoreTest(t *testing.T, ctx context.Context, p restoreTestPayload, sink *recordingSink) (restoreTestResult, *fakeReporter) {
	t.Helper()
	if env.e.restoreTestDir == "" {
		env.e.SetRestoreTestDir(filepath.Join(t.TempDir(), "restore-tests"))
	}
	p.Destination = destinationPayload{DestinationID: "dest-1", Type: "local", RepoURL: env.repoURL}
	if p.RepoPassword == "" {
		p.RepoPassword = "test-password"
	}
	if p.Mode == "" {
		p.Mode = restoretest.ModeRestoreVerify
	}
	if p.MaxBytes == 0 {
		p.MaxBytes = restoretest.DefaultMaxBytes
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeReporter{}
	env.e.execute(ctx, JobAssignment{JobID: "test-1", Type: proto.JobType_JOB_TYPE_RESTORE_TEST, Payload: raw}, sink, r)
	if len(r.restoreTests) != 1 {
		t.Fatalf("%d results reported, want 1; logs:\n%v", len(r.restoreTests), sink.logs)
	}
	if entries, _ := os.ReadDir(env.e.restoreTestDir); len(entries) != 0 {
		t.Errorf("the scratch folder still holds %v", entries)
	}
	res := r.restoreTests[0]
	if res.destinationID != "dest-1" {
		t.Errorf("result for destination %q, want dest-1", res.destinationID)
	}
	return res, r
}

func fileSnapshot(id string) []restoreTestSnapshot {
	return []restoreTestSnapshot{{ResticSnapshotID: id}}
}

// mustResult fails the test unless the result is status with a reason that
// contains reason ("" for none) and the job ended as jobStatus.
func mustResult(t *testing.T, res restoreTestResult, r *fakeReporter, sink *recordingSink, status, reason, jobStatus string) {
	t.Helper()
	if res.status != status || !strings.Contains(res.reason, reason) || (reason == "") != (res.reason == "") {
		t.Errorf("result = %q (%s), want %q (%s); logs:\n%v", res.status, res.reason, status, reason, sink.logs)
	}
	if got := lastStatus(r); got != jobStatus {
		t.Errorf("job status = %q (%s), want %q", got, r.lastMsg, jobStatus)
	}
}

func TestRestoreTestE2E_Passes(t *testing.T) {
	t.Parallel()
	for name, hostRoot := range map[string]bool{"native": false, "docker": true} {
		for _, mode := range []string{restoretest.ModeRestore, restoretest.ModeRestoreVerify} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				env := newE2EEnv(t, hostRoot)
				env.writeFiles(t, map[string]string{
					"/home/u/data/a.txt": "one", "/home/u/data/sub dir/b[1]*.txt": "two!", "/home/u/data/empty": "",
					"/etc/app/$HOME.conf": "x=1",
				})
				id := env.backup(t, "/home/u/data", "/etc/app")
				sink := &recordingSink{}
				res, r := env.restoreTest(t, context.Background(), restoreTestPayload{Mode: mode, Snapshots: fileSnapshot(id)}, sink)
				mustResult(t, res, r, sink, restoretest.StatusPassed, "", "succeeded")
				if res.files != 3 || res.bytes != 10 {
					t.Errorf("tested %d files, %d bytes, want 3 files, 10 bytes", res.files, res.bytes)
				}
			})
		}
	}
}

func TestRestoreTestE2E_CommandSource(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell command")
	}
	env := newE2EEnv(t, false)
	env.writeSource(t)
	id := env.backup(t, e2eSource)
	dump, err := env.e.wrapper.BackupFromCommand(context.Background(), env.dest(),
		restic.StdinBackupOptions{Filename: "db.sql", Command: "echo dump"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	snaps := append(fileSnapshot(id), restoreTestSnapshot{ResticSnapshotID: dump.SnapshotID, CommandSource: "db.sql"})
	res, r := env.restoreTest(t, context.Background(), restoreTestPayload{Snapshots: snaps}, sink)
	mustResult(t, res, r, sink, restoretest.StatusPassed, "", "succeeded")

	// The dump does not fit: the files are still tested, and the result says
	// what was not.
	sink = &recordingSink{}
	res, r = env.restoreTest(t, context.Background(), restoreTestPayload{MaxBytes: 2, Snapshots: snaps[1:]}, sink)
	mustResult(t, res, r, sink, restoretest.StatusSkippedSize, `command source "db.sql"`, "succeeded")
	if !strings.HasPrefix(r.lastMsg, "restore test incomplete: ") {
		t.Errorf("job message = %q, must not read like a passed test", r.lastMsg)
	}
}

func TestRestoreTestE2E_PartlyOverTheLimit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t, false)
	env.writeFiles(t, map[string]string{"/small/f": "ok", "/images/disk": strings.Repeat("x", 5000)})
	id := env.backup(t, "/small", "/images")
	sink := &recordingSink{}
	res, r := env.restoreTest(t, context.Background(), restoreTestPayload{MaxBytes: 1000, Snapshots: fileSnapshot(id)}, sink)
	mustResult(t, res, r, sink, restoretest.StatusSkippedSize, "/images", "succeeded")
	if res.files != 1 || res.bytes != 2 {
		t.Errorf("tested %d files, %d bytes, want the small one", res.files, res.bytes)
	}
}

func TestRestoreTestE2E_NotEnoughSpace(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t, false)
	env.writeFiles(t, map[string]string{"/d/f": strings.Repeat("x", 1000)})
	id := env.backup(t, "/d")
	env.e.freeSpace = func(string) (uint64, error) { return 1499, nil }
	sink := &recordingSink{}
	res, r := env.restoreTest(t, context.Background(), restoreTestPayload{Snapshots: fileSnapshot(id)}, sink)
	mustResult(t, res, r, sink, restoretest.StatusSkippedDisk, "free", "succeeded")
	if res.files != 0 {
		t.Errorf("tested %d files without space for them", res.files)
	}

	env.e.freeSpace = func(string) (uint64, error) { return 1500, nil }
	sink = &recordingSink{}
	res, r = env.restoreTest(t, context.Background(), restoreTestPayload{Snapshots: fileSnapshot(id)}, sink)
	mustResult(t, res, r, sink, restoretest.StatusPassed, "", "succeeded")
}

func TestRestoreTestE2E_Failures(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*e2eEnv, string) {
		env := newE2EEnv(t, false)
		env.writeSource(t)
		return env, env.backup(t, e2eSource)
	}
	run := func(t *testing.T, env *e2eEnv, p restoreTestPayload, reason string) {
		t.Helper()
		sink := &recordingSink{}
		res, r := env.restoreTest(t, context.Background(), p, sink)
		mustResult(t, res, r, sink, restoretest.StatusFailed, reason, "failed")
	}

	t.Run("damaged pack", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t, false)
		// Random content is not compressed, so the packs with the data are the
		// large ones, and the listing still works when only those are damaged.
		content := make([]byte, 3<<20)
		_, _ = rand.Read(content)
		env.writeFiles(t, map[string]string{"/d/f": string(content)})
		id := env.backup(t, "/d")
		err := filepath.WalkDir(filepath.Join(env.repoPath(), "data"), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil || len(b) < 1<<20 {
				return err
			}
			b[len(b)/4] ^= 0xff
			if err := os.Chmod(p, 0o600); err != nil {
				return err
			}
			return os.WriteFile(p, b, 0o600)
		})
		if err != nil {
			t.Fatal(err)
		}
		// Restic itself notices, with and without --verify.
		for _, mode := range []string{restoretest.ModeRestore, restoretest.ModeRestoreVerify} {
			run(t, env, restoreTestPayload{Mode: mode, Snapshots: fileSnapshot(id)}, "decrypting blob <data/")
		}
	})
	t.Run("wrong password", func(t *testing.T) {
		t.Parallel()
		env, id := setup(t)
		run(t, env, restoreTestPayload{RepoPassword: "wrong", Snapshots: fileSnapshot(id)}, "wrong password")
	})
	t.Run("unknown snapshot does not hide the others", func(t *testing.T) {
		t.Parallel()
		env, id := setup(t)
		sink := &recordingSink{}
		snaps := append(fileSnapshot("deadbeefdeadbeef"), fileSnapshot(id)...)
		res, r := env.restoreTest(t, context.Background(), restoreTestPayload{Snapshots: snaps}, sink)
		mustResult(t, res, r, sink, restoretest.StatusFailed, "snapshot deadbeef", "failed")
		if res.files == 0 {
			t.Error("the good snapshot was not tested")
		}
	})
	t.Run("no files", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t, false)
		if err := os.MkdirAll(env.hostPath("/empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		run(t, env, restoreTestPayload{Snapshots: fileSnapshot(env.backup(t, "/empty"))}, "contains no files")
	})
	t.Run("no snapshot", func(t *testing.T) {
		t.Parallel()
		env, _ := setup(t)
		run(t, env, restoreTestPayload{}, "no snapshot")
	})
	t.Run("unknown mode", func(t *testing.T) {
		t.Parallel()
		env, id := setup(t)
		run(t, env, restoreTestPayload{Mode: "off", Snapshots: fileSnapshot(id)}, "mode")
	})
}

func TestRestoreTestE2E_Cancelled(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t, false)
	env.writeSource(t)
	id := env.backup(t, e2eSource)
	sink := &recordingSink{}
	sink.onLog = func(_, msg string) {
		if strings.Contains(msg, "restoring") {
			env.e.Cancel("test-1")
		}
	}
	res, r := env.restoreTest(t, context.Background(), restoreTestPayload{Snapshots: fileSnapshot(id)}, sink)
	mustResult(t, res, r, sink, restoretest.StatusFailed, "cancelled", "cancelled")
}

func TestRestoreTest_InvalidJobID(t *testing.T) {
	e := &Executor{restoreTestDir: t.TempDir()}
	p := restoreTestPayload{
		Mode: restoretest.ModeRestore, MaxBytes: 1, Snapshots: fileSnapshot("abc"),
		Destination: destinationPayload{RepoURL: "/repo"},
	}
	for _, id := range []string{"", ".", "..", "../x", "a/b", "/abs"} {
		if err := e.validateRestoreTest(id, p); err == nil {
			t.Errorf("job ID %q accepted as a folder name", id)
		}
	}
	if err := e.validateRestoreTest("01a2caf3-b930-79b1-992f-5f1cc5fdce7d", p); err != nil {
		t.Errorf("a UUID was refused: %v", err)
	}
}

// TestSetRestoreTestDir_RemovesLeftovers: what a killed agent left is removed
// at the next start, also below a folder that was restored read-only.
func TestSetRestoreTestDir_RemovesLeftovers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "restore-tests")
	readOnly := filepath.Join(dir, "job-1", "etc")
	if err := os.MkdirAll(readOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readOnly, "secret"), []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(dir, "job-1", "link")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}

	newE2EEnv(t, false).e.SetRestoreTestDir(dir)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("left in %s: %v, %v", dir, entries, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("the target of a symbolic link was touched: %v", err)
	}
}

func TestCheckRestored(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file restic.SampleFile
		want string
	}{
		{restic.SampleFile{Path: "/f", Size: 5}, ""},
		{restic.SampleFile{Path: "/f", Size: 6}, "5 bytes instead of 6"},
		{restic.SampleFile{Path: "/missing", Size: 1}, "not restored"},
		{restic.SampleFile{Path: "/d", Size: 0}, "regular file"},
	} {
		err := checkRestored(dir, []restic.SampleFile{tc.file})
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("checkRestored(%+v) = %v, want %q", tc.file, err, tc.want)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 1 << 30: "1.0 GiB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
