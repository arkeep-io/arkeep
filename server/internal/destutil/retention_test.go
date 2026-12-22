package destutil

import (
	"reflect"
	"strings"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/shared/retention"
)

func TestRepositorySweep(t *testing.T) {
	tests := []struct {
		name    string
		dest    db.Destination
		want    *retention.RepositorySweep
		wantErr string
	}{
		{
			name: "policies scope has no repository pass",
			dest: db.Destination{RetentionScope: retention.ScopePolicies, RetentionGroupBy: retention.GroupByHostPaths, RetentionHosts: `["a"]`},
		},
		{
			name: "a row written before the column existed reads as policies",
			dest: db.Destination{},
		},
		{
			name: "repository scope without filters",
			dest: db.Destination{RetentionScope: retention.ScopeRepository, RetentionGroupBy: retention.GroupByHostPathsTags, RetentionHosts: "[]", RetentionTags: "[]"},
			want: &retention.RepositorySweep{GroupBy: retention.GroupByHostPathsTags},
		},
		{
			name: "repository scope with filters",
			dest: db.Destination{RetentionScope: retention.ScopeRepository, RetentionGroupBy: retention.GroupByHostPaths, RetentionHosts: `["helios"]`, RetentionTags: `["legacy","daily"]`},
			want: &retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Hosts: []string{"helios"}, Tags: []string{"legacy", "daily"}},
		},
		{
			name:    "unknown scope",
			dest:    db.Destination{RetentionScope: "everything"},
			wantErr: `unknown retention scope "everything"`,
		},
		{
			name:    "stored filter that does not validate",
			dest:    db.Destination{RetentionScope: retention.ScopeRepository, RetentionGroupBy: retention.GroupByHostPaths, RetentionHosts: `["-x"]`},
			wantErr: "invalid host",
		},
		{
			name:    "corrupt filter column",
			dest:    db.Destination{RetentionScope: retention.ScopeRepository, RetentionGroupBy: retention.GroupByHostPaths, RetentionTags: `{`},
			wantErr: "retention_tags",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RepositorySweep(&tt.dest)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("RepositorySweep() error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("RepositorySweep() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("RepositorySweep() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestEncodeStringList(t *testing.T) {
	if got := EncodeStringList(nil); got != "[]" {
		t.Errorf("EncodeStringList(nil) = %q, want []", got)
	}
	if got := EncodeStringList([]string{"a", "b"}); got != `["a","b"]` {
		t.Errorf("EncodeStringList = %q", got)
	}
}
