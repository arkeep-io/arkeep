package restic_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
	"github.com/arkeep-io/arkeep/agent/internal/restic/restictest"
)

// TestBackup_ConcurrentFirstRunsShareOneNewRepository reproduces several
// policies that share one new repository starting at the same time: each
// backup runs `restic init` first. Unserialised, every init writes its own key
// and its own config, the last config wins, and the repository can no longer
// be opened with the other keys ("config or key ... is damaged: ciphertext
// verification failed").
func TestBackup_ConcurrentFirstRunsShareOneNewRepository(t *testing.T) {
	w := restictest.Wrapper(t)
	dest := restictest.NewLocalRepo(t)

	const runs = 4
	srcs := make([]string, runs)
	for i := range srcs {
		srcs[i] = filepath.Join(t.TempDir(), "src")
		restictest.WriteTree(t, srcs[i])
	}

	var wg sync.WaitGroup
	errs := make([]error, runs)
	for i := range runs {
		wg.Go(func() {
			_, errs[i] = w.Backup(context.Background(), dest, restic.BackupOptions{Sources: []string{srcs[i]}}, nil)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("backup %d: %v", i, err)
		}
	}

	keys, err := os.ReadDir(filepath.Join(dest.RepoURL, "keys"))
	if err != nil {
		t.Fatalf("read keys: %v", err)
	}
	if len(keys) != 1 {
		t.Errorf("repository has %d keys, want 1: it was initialised more than once", len(keys))
	}
	snaps, err := w.Snapshots(context.Background(), dest)
	if err != nil {
		t.Fatalf("open repository after concurrent first backups: %v", err)
	}
	if len(snaps) != runs {
		t.Errorf("repository has %d snapshots, want %d", len(snaps), runs)
	}
}

// TestInit_AlreadyInitialisedIsNoop checks that initialising an existing
// repository again changes nothing: no second key, the repository still opens.
func TestInit_AlreadyInitialisedIsNoop(t *testing.T) {
	w := restictest.Wrapper(t)
	dest := restictest.NewInitializedLocalRepo(t)
	if err := w.Init(context.Background(), dest); err != nil {
		t.Fatalf("second init: %v", err)
	}
	keys, err := os.ReadDir(filepath.Join(dest.RepoURL, "keys"))
	if err != nil {
		t.Fatalf("read keys: %v", err)
	}
	if len(keys) != 1 {
		t.Errorf("repository has %d keys after a second init, want 1", len(keys))
	}
	if _, err := w.Snapshots(context.Background(), dest); err != nil {
		t.Fatalf("open repository after a second init: %v", err)
	}
}
