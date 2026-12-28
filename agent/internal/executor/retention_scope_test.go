package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// runRetentionWithFakeRestic runs a retention sweep against a fake restic
// that records its arguments, one call per line, and fails any forget whose
// arguments contain failOn (when set).
func runRetentionWithFakeRestic(t *testing.T, payload retentionSweepPayload, failOn string) (*fakeReporter, []string) {
	t.Helper()
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls")
	script := filepath.Join(dir, "fake-restic.sh")
	body := "#!/bin/sh\necho \"$*\" >> '" + callLog + "'\n"
	if failOn != "" {
		body += "case \"$*\" in *'" + failOn + "'*) echo 'Fatal: boom' >&2; exit 1;; esac\n"
	}
	body += "exit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	e := New(restic.NewWrapperWithBinaries(script, "/fake/rclone", zap.NewNop()), nil, nil, zap.NewNop(), "", "")
	reporter := &fakeReporter{}
	e.executeRetention(context.Background(), JobAssignment{JobID: "job-1", Type: proto.JobType_JOB_TYPE_FORGET, Payload: raw}, fakeSink{}, reporter)

	data, _ := os.ReadFile(callLog)
	var forgets []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "forget") {
			forgets = append(forgets, line)
		}
	}
	return reporter, forgets
}

func sweepPayload(tags []string, sweep *retention.RepositorySweep) retentionSweepPayload {
	return retentionSweepPayload{
		Destination:  destinationPayload{DestinationID: "dest-1", Type: "s3", RepoURL: "s3:s3.example.com/b/"},
		RepoPassword: "pw",
		Retention:    retentionPayload{Daily: 7},
		Tags:         tags,
		Repository:   sweep,
	}
}

// TestExecuteRetention_RepositoryPass runs the per-policy tags first, then the
// repository-wide pass with its grouping and filters, each reported on its own.
func TestExecuteRetention_RepositoryPass(t *testing.T) {
	sweep := &retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Hosts: []string{"old-host"}}
	reporter, forgets := runRetentionWithFakeRestic(t, sweepPayload([]string{"policy:abc"}, sweep), "")

	if len(forgets) != 2 {
		t.Fatalf("forget calls = %q, want the policy tag then the repository pass", forgets)
	}
	if !strings.Contains(forgets[0], "--tag policy:abc") || !strings.Contains(forgets[0], "--group-by paths,tags") {
		t.Errorf("first forget = %q, want the policy tag pass", forgets[0])
	}
	want := "forget --json --group-by host,paths --prune --cleanup-cache --host old-host --keep-daily 7"
	if forgets[1] != want {
		t.Errorf("repository forget = %q, want %q", forgets[1], want)
	}
	if len(reporter.retentionResults) != 2 || reporter.retentionResults[1].tag != "repository:host,paths" || reporter.retentionResults[1].status != "succeeded" {
		t.Errorf("retention results = %+v, want the repository pass reported as succeeded", reporter.retentionResults)
	}
	if final := reporter.statuses[len(reporter.statuses)-1]; final != "succeeded" {
		t.Errorf("final job status = %q, want succeeded", final)
	}
}

// TestExecuteRetention_RepositoryPassOnly sweeps a destination with no policy
// attached yet: only the repository-wide pass runs.
func TestExecuteRetention_RepositoryPassOnly(t *testing.T) {
	sweep := &retention.RepositorySweep{GroupBy: retention.GroupByHostPathsTags}
	reporter, forgets := runRetentionWithFakeRestic(t, sweepPayload(nil, sweep), "")
	if len(forgets) != 1 || !strings.Contains(forgets[0], "--group-by host,paths,tags") || strings.Contains(forgets[0], "--tag") {
		t.Errorf("forget calls = %q, want one unfiltered repository pass", forgets)
	}
	if final := reporter.statuses[len(reporter.statuses)-1]; final != "succeeded" {
		t.Errorf("final job status = %q, want succeeded", final)
	}
}

// TestExecuteRetention_RepositoryPassFails fails the sweep when the
// repository-wide pass fails, after the policy tags still ran.
func TestExecuteRetention_RepositoryPassFails(t *testing.T) {
	sweep := &retention.RepositorySweep{GroupBy: retention.GroupByHostPaths}
	reporter, forgets := runRetentionWithFakeRestic(t, sweepPayload([]string{"policy:abc"}, sweep), "host,paths")
	if len(forgets) != 2 {
		t.Fatalf("forget calls = %q, want both passes attempted", forgets)
	}
	got := reporter.retentionResults
	if len(got) != 2 || got[0].status != "succeeded" || got[1].status != "failed" || !strings.Contains(got[1].errMsg, "boom") {
		t.Errorf("retention results = %+v, want the policy tag succeeded and the repository pass failed", got)
	}
	if reporter.destResults["dest-1"].status != "failed" || reporter.statuses[len(reporter.statuses)-1] != "failed" {
		t.Errorf("destination %+v, statuses %v; want failed", reporter.destResults["dest-1"], reporter.statuses)
	}
}

// TestExecuteRetention_PoliciesScopeUnchanged: without a repository pass the
// sweep runs exactly the per-tag forgets it always did.
func TestExecuteRetention_PoliciesScopeUnchanged(t *testing.T) {
	_, forgets := runRetentionWithFakeRestic(t, sweepPayload([]string{"policy:a", "policy:b"}, nil), "")
	if len(forgets) != 2 || strings.Contains(strings.Join(forgets, "\n"), "host") {
		t.Errorf("forget calls = %q, want one per tag and nothing repository-wide", forgets)
	}
}
