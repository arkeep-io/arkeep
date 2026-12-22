package metrics

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

type fakeStateSource struct {
	policies     []repositories.PolicyMetrics
	destinations []repositories.DestinationMetrics
	policyErr    error
	destErr      error
}

func (f *fakeStateSource) PolicyMetrics(context.Context) ([]repositories.PolicyMetrics, error) {
	return f.policies, f.policyErr
}

func (f *fakeStateSource) DestinationMetrics(context.Context) ([]repositories.DestinationMetrics, error) {
	return f.destinations, f.destErr
}

var (
	policyID = uuid.MustParse("01900000-0000-7000-8000-000000000001")
	idleID   = uuid.MustParse("01900000-0000-7000-8000-000000000002")
	destID   = uuid.MustParse("01900000-0000-7000-8000-000000000003")
)

// stateFixture is one policy with a success, one that never succeeded and is
// overdue, and a destination whose last check has no start time and whose
// retention is overdue.
func stateFixture() *fakeStateSource {
	start := time.Unix(1_800_000_000, 0)
	end := start.Add(90 * time.Second)
	checkEnd := time.Unix(1_800_000_500, 0)
	return &fakeStateSource{
		policies: []repositories.PolicyMetrics{
			{ID: policyID, Name: "nightly", LastSuccess: &repositories.LastRun{StartedAt: &start, EndedAt: end},
				LastAddedBytes: 4096, Snapshots: 12},
			{ID: idleID, Name: "idle", Stale: true},
		},
		destinations: []repositories.DestinationMetrics{
			{ID: destID, Name: "nas", RepoSizeBytes: 1 << 30, Snapshots: 14,
				LastRetention: &repositories.LastRun{StartedAt: &start, EndedAt: end}, RetentionStale: true,
				LastCheck: &repositories.LastRun{EndedAt: checkEnd}},
		},
	}
}

func register(t *testing.T, source StateSource) *prometheus.Registry {
	t.Helper()
	reg := prometheus.NewRegistry()
	if err := RegisterStateCollector(reg, source, zap.NewNop()); err != nil {
		t.Fatalf("RegisterStateCollector: %v", err)
	}
	return reg
}

// TestStateCollector checks the exposition of the per-policy and
// per-destination gauges: names, labels, values, and which series are left
// out when there is nothing to report yet.
func TestStateCollector(t *testing.T) {
	const want = `
# HELP arkeep_destination_last_duration_seconds Wall-clock duration of the destination's most recent succeeded retention sweep or integrity check.
# TYPE arkeep_destination_last_duration_seconds gauge
arkeep_destination_last_duration_seconds{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas",operation="retention"} 90
# HELP arkeep_destination_last_success_timestamp_seconds Unix time at which the destination's most recent succeeded retention sweep or integrity check ended. Absent until its first success.
# TYPE arkeep_destination_last_success_timestamp_seconds gauge
arkeep_destination_last_success_timestamp_seconds{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas",operation="check"} 1.8000005e+09
arkeep_destination_last_success_timestamp_seconds{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas",operation="retention"} 1.80000009e+09
# HELP arkeep_destination_repo_size_bytes Deduplicated on-disk size of the destination's repository, as of its last measurement.
# TYPE arkeep_destination_repo_size_bytes gauge
arkeep_destination_repo_size_bytes{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas"} 1.073741824e+09
# HELP arkeep_destination_snapshots Number of snapshots in the destination's repository known to the server, imported ones included.
# TYPE arkeep_destination_snapshots gauge
arkeep_destination_snapshots{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas"} 14
# HELP arkeep_destination_stale 1 while the destination's retention sweeps or integrity checks are overdue (a destination_maintenance_stale alert is open), else 0.
# TYPE arkeep_destination_stale gauge
arkeep_destination_stale{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas",operation="check"} 0
arkeep_destination_stale{destination_id="01900000-0000-7000-8000-000000000003",destination_name="nas",operation="retention"} 1
# HELP arkeep_policy_last_backup_added_bytes Bytes the policy's most recent succeeded backup added to its repositories, over all its destinations.
# TYPE arkeep_policy_last_backup_added_bytes gauge
arkeep_policy_last_backup_added_bytes{policy_id="01900000-0000-7000-8000-000000000001",policy_name="nightly"} 4096
# HELP arkeep_policy_last_backup_duration_seconds Wall-clock duration of the policy's most recent succeeded backup.
# TYPE arkeep_policy_last_backup_duration_seconds gauge
arkeep_policy_last_backup_duration_seconds{policy_id="01900000-0000-7000-8000-000000000001",policy_name="nightly"} 90
# HELP arkeep_policy_last_success_timestamp_seconds Unix time at which the policy's most recent succeeded backup ended. Absent until its first success.
# TYPE arkeep_policy_last_success_timestamp_seconds gauge
arkeep_policy_last_success_timestamp_seconds{policy_id="01900000-0000-7000-8000-000000000001",policy_name="nightly"} 1.80000009e+09
# HELP arkeep_policy_snapshots Number of snapshots of the policy known to the server, over all its destinations.
# TYPE arkeep_policy_snapshots gauge
arkeep_policy_snapshots{policy_id="01900000-0000-7000-8000-000000000001",policy_name="nightly"} 12
arkeep_policy_snapshots{policy_id="01900000-0000-7000-8000-000000000002",policy_name="idle"} 0
# HELP arkeep_policy_stale 1 while the policy's backups are overdue (a policy_stale alert is open), else 0.
# TYPE arkeep_policy_stale gauge
arkeep_policy_stale{policy_id="01900000-0000-7000-8000-000000000001",policy_name="nightly"} 0
arkeep_policy_stale{policy_id="01900000-0000-7000-8000-000000000002",policy_name="idle"} 1
`
	reg := register(t, stateFixture())
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Error(err)
	}
	problems, err := testutil.GatherAndLint(reg)
	if err != nil || len(problems) > 0 {
		t.Errorf("lint: %v %v", problems, err)
	}
}

// TestStateCollector_ReadFailure checks that a failed read leaves out only
// the series it would have produced, without failing the scrape.
func TestStateCollector_ReadFailure(t *testing.T) {
	source := stateFixture()
	source.policyErr = errors.New("database is locked")
	reg := register(t, source)

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, f := range families {
		if strings.HasPrefix(f.GetName(), "arkeep_policy_") {
			t.Errorf("policy series %s exposed after a failed read", f.GetName())
		}
	}
	if n := testutil.CollectAndCount(&stateCollector{source: source, logger: zap.NewNop()}, "arkeep_destination_stale"); n != 2 {
		t.Errorf("arkeep_destination_stale series = %d, want 2", n)
	}
}
