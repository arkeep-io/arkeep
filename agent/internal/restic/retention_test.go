package restic

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/arkeep-io/arkeep/shared/retention"
)

func TestBuildRepositoryForgetArgs(t *testing.T) {
	tests := []struct {
		name    string
		policy  RetentionPolicy
		sweep   retention.RepositorySweep
		dryRun  bool
		want    []string
		wantErr string
	}{
		{
			name:   "whole repository, default grouping",
			policy: RetentionPolicy{Daily: 7, Weekly: 4},
			sweep:  retention.RepositorySweep{GroupBy: retention.GroupByHostPathsTags},
			want: []string{"forget", "--json", "--group-by", "host,paths,tags", "--prune", "--cleanup-cache",
				"--keep-daily", "7", "--keep-weekly", "4"},
		},
		{
			name:   "filters, one flag each",
			policy: RetentionPolicy{Last: 3},
			sweep:  retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Hosts: []string{"a", "b"}, Tags: []string{"legacy"}},
			want: []string{"forget", "--json", "--group-by", "host,paths", "--prune", "--cleanup-cache",
				"--host", "a", "--host", "b", "--tag", "legacy", "--keep-last", "3"},
		},
		{
			name:   "preview is a dry run without a lock or a prune",
			policy: RetentionPolicy{Monthly: 6},
			sweep:  retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Hosts: []string{"a"}},
			dryRun: true,
			want: []string{"forget", "--json", "--group-by", "host,paths", "--dry-run", "--no-lock",
				"--host", "a", "--keep-monthly", "6"},
		},
		{
			name:    "no keep rule",
			sweep:   retention.RepositorySweep{GroupBy: retention.GroupByHostPaths},
			wantErr: "without a keep rule",
		},
		{
			name:    "a filter that would read as a flag",
			policy:  RetentionPolicy{Last: 1},
			sweep:   retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Tags: []string{"--password-command=sh"}},
			wantErr: "invalid tag",
		},
		{
			name:    "unknown grouping",
			policy:  RetentionPolicy{Last: 1},
			sweep:   retention.RepositorySweep{GroupBy: "tags"},
			wantErr: "unknown retention group_by",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildRepositoryForgetArgs(tt.policy, tt.sweep, tt.dryRun)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("buildRepositoryForgetArgs() = %v, %v; want an error containing %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildRepositoryForgetArgs() unexpected error: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("buildRepositoryForgetArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestForgetRepository_RefusesBeforeRunning checks the settings are checked
// before restic is run at all.
func TestForgetRepository_RefusesBeforeRunning(t *testing.T) {
	w := &Wrapper{resticBin: "/nonexistent/restic", rcloneBin: "/nonexistent/rclone"}
	dest := Destination{Type: DestLocal, RepoURL: "/tmp/repo", Password: "pw"}
	err := w.ForgetRepository(context.Background(), dest, RetentionPolicy{}, retention.RepositorySweep{GroupBy: retention.GroupByHostPaths})
	if err == nil || !strings.Contains(err.Error(), "without a keep rule") {
		t.Errorf("ForgetRepository() = %v, want the missing keep rule refused", err)
	}
	if _, err := w.ForgetPreview(context.Background(), dest, RetentionPolicy{Last: 1}, retention.RepositorySweep{}); err == nil {
		t.Error("ForgetPreview() with no grouping = nil error, want one")
	}
}

func TestParseForgetGroups(t *testing.T) {
	groups, err := parseForgetGroups([]byte("\n"))
	if err != nil || groups != nil {
		t.Errorf("empty output = %v, %v; want no group", groups, err)
	}
	out := `[{"tags":null,"host":"old","paths":["/srv"],"keep":[{"id":"aa","time":"2024-01-02T00:00:00Z","hostname":"old"}],` +
		`"remove":[{"id":"bb","time":"2024-01-01T00:00:00Z","hostname":"old","tags":["legacy"]}],"reasons":[]}]`
	groups, err = parseForgetGroups([]byte(out))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(groups) != 1 || groups[0].Host != "old" || len(groups[0].Keep) != 1 || groups[0].Remove[0].ID != "bb" {
		t.Errorf("groups = %+v", groups)
	}
	if _, err := parseForgetGroups([]byte("not json")); err == nil {
		t.Error("garbage output parsed without error")
	}
}
