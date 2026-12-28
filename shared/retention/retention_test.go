package retention

import (
	"fmt"
	"strings"
	"testing"
)

func TestRepositorySweepValidate(t *testing.T) {
	tests := []struct {
		name    string
		sweep   RepositorySweep
		wantErr string
	}{
		{name: "default grouping", sweep: RepositorySweep{GroupBy: GroupByHostPathsTags}},
		{name: "host and paths", sweep: RepositorySweep{GroupBy: GroupByHostPaths}},
		{name: "filters", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Hosts: []string{"helios", "selene.lan"}, Tags: []string{"legacy", "policy:019f8ab0-ff71-7dc8-a8a9-4ec2237387e8"}}},

		{name: "no grouping", sweep: RepositorySweep{}, wantErr: "group_by is required"},
		{name: "grouping without host", sweep: RepositorySweep{GroupBy: "paths,tags"}, wantErr: `unknown retention group_by "paths,tags"`},
		{name: "host as a flag", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Hosts: []string{"--password-command=sh"}}, wantErr: "invalid host"},
		{name: "host with a space", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Hosts: []string{"my host"}}, wantErr: "invalid host"},
		{name: "empty host", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Hosts: []string{""}}, wantErr: "invalid host"},
		{name: "tag with a comma", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Tags: []string{"a,b"}}, wantErr: "invalid tag"},
		{name: "tag as a flag", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Tags: []string{"-x"}}, wantErr: "invalid tag"},
		{name: "duplicate host", sweep: RepositorySweep{GroupBy: GroupByHostPaths, Hosts: []string{"a", "a"}}, wantErr: `duplicate host "a"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.sweep.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Validate() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestRepositorySweepValidate_Limits(t *testing.T) {
	hosts := make([]string, maxFilters+1)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("host%d", i)
	}
	err := RepositorySweep{GroupBy: GroupByHostPaths, Hosts: hosts}.Validate()
	if err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("Validate() = %v, want a limit error", err)
	}
	if err := (RepositorySweep{GroupBy: GroupByHostPaths, Tags: hosts[:maxFilters]}).Validate(); err != nil {
		t.Fatalf("Validate() at the limit = %v, want nil", err)
	}
}

func TestRepositorySweepLabelAndDescribe(t *testing.T) {
	s := RepositorySweep{GroupBy: GroupByHostPathsTags}
	if got := s.Label(); got != "repository:host,paths,tags" {
		t.Errorf("Label() = %q", got)
	}
	if got := s.Describe(); got != "group by host,paths,tags" {
		t.Errorf("Describe() = %q", got)
	}
	s = RepositorySweep{GroupBy: GroupByHostPaths, Hosts: []string{"a", "b"}, Tags: []string{"x"}}
	if got := s.Describe(); got != "group by host,paths, hosts a b, tags x" {
		t.Errorf("Describe() = %q", got)
	}
}

func TestPolicySnapshot(t *testing.T) {
	tests := []struct {
		tags []string
		want bool
	}{
		{nil, false},
		{[]string{"legacy", "daily"}, false},
		{[]string{"policy:019f8ab0-ff71-7dc8-a8a9-4ec2237387e8"}, true},
		{[]string{"x", "policy:019f8ab0-ff71-7dc8-a8a9-4ec2237387e8:command:pg"}, true},
		{[]string{"mypolicy:1"}, false},
	}
	for _, tt := range tests {
		if got := PolicySnapshot(tt.tags); got != tt.want {
			t.Errorf("PolicySnapshot(%v) = %v, want %v", tt.tags, got, tt.want)
		}
	}
}
