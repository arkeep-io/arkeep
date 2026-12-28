package restic_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
	"github.com/arkeep-io/arkeep/agent/internal/restic/restictest"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// adoptedRepo is a repository holding three snapshots of an older backup
// setup (host "old", tag "legacy", the kind an import brings in) and two of
// an Arkeep policy (host "new", tag "policy:abc"), all of the same path.
func adoptedRepo(t *testing.T) (*restic.Wrapper, restic.Destination) {
	t.Helper()
	w := restictest.Wrapper(t)
	dest := restictest.NewInitializedLocalRepo(t)
	src := filepath.Join(t.TempDir(), "src")
	restictest.WriteTree(t, src)
	backup := func(host, tag string) {
		t.Helper()
		if _, err := w.Backup(context.Background(), dest, restic.BackupOptions{Sources: []string{src}, Host: host, Tags: []string{tag}}, nil); err != nil {
			t.Fatalf("backup: %v", err)
		}
	}
	for range 3 {
		backup("old", "legacy")
	}
	for range 2 {
		backup("new", "policy:abc")
	}
	return w, dest
}

func countSnapshots(t *testing.T, w *restic.Wrapper, dest restic.Destination) map[string]int {
	t.Helper()
	snaps, err := w.Snapshots(context.Background(), dest)
	if err != nil {
		t.Fatalf("snapshots: %v", err)
	}
	byHost := map[string]int{}
	for _, s := range snaps {
		byHost[s.Hostname]++
	}
	return byHost
}

func TestForgetPreview_ChangesNothing(t *testing.T) {
	w, dest := adoptedRepo(t)
	ctx := context.Background()
	keepLast := restic.RetentionPolicy{Last: 1}

	groups, err := w.ForgetPreview(ctx, dest, keepLast, retention.RepositorySweep{GroupBy: retention.GroupByHostPathsTags})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %+v, want one per host", groups)
	}
	for _, g := range groups {
		wantRemove := map[string]int{"old": 2, "new": 1}[g.Host]
		if len(g.Keep) != 1 || len(g.Remove) != wantRemove || len(g.Tags) != 1 {
			t.Errorf("group %s %v: keep %d, remove %d; want keep 1, remove %d", g.Host, g.Tags, len(g.Keep), len(g.Remove), wantRemove)
		}
	}
	if got := countSnapshots(t, w, dest); got["old"] != 3 || got["new"] != 2 {
		t.Errorf("snapshots after a preview = %v, want all 5 kept", got)
	}

	// host,paths merges the two setups into one timeline of the same path.
	groups, err = w.ForgetPreview(ctx, dest, keepLast, retention.RepositorySweep{GroupBy: retention.GroupByHostPaths})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(groups) != 2 || len(groups[0].Tags) != 0 {
		t.Errorf("host,paths groups = %+v, want 2 groups without tags", groups)
	}

	// A filter that matches nothing: restic prints nothing, which is no group.
	groups, err = w.ForgetPreview(ctx, dest, keepLast, retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Tags: []string{"nomatch"}})
	if err != nil || len(groups) != 0 {
		t.Errorf("preview with no match = %+v, %v; want no group, no error", groups, err)
	}
}

// TestForgetRepository_HostFilter prunes the imported snapshots of host "old"
// with the keep rules and leaves the policy's snapshots alone.
func TestForgetRepository_HostFilter(t *testing.T) {
	w, dest := adoptedRepo(t)
	sweep := retention.RepositorySweep{GroupBy: retention.GroupByHostPathsTags, Hosts: []string{"old"}}
	if err := w.ForgetRepository(context.Background(), dest, restic.RetentionPolicy{Last: 1}, sweep); err != nil {
		t.Fatalf("forget: %v", err)
	}
	if got := countSnapshots(t, w, dest); got["old"] != 1 || got["new"] != 2 {
		t.Errorf("snapshots = %v, want old pruned to 1 and new untouched at 2", got)
	}
}
