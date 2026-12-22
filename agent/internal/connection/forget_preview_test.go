package connection

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
)

// TestForgetPreviewPayloadContract decodes the golden payload the server test
// pins (shared/testdata/contract/forget_preview.json), refusing fields the
// agent would ignore.
func TestForgetPreviewPayloadContract(t *testing.T) {
	raw, err := os.ReadFile("../../../shared/testdata/contract/forget_preview.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p forgetPreviewPayload
	if err := dec.Decode(&p); err != nil {
		t.Fatalf("agent cannot decode the server forget preview payload: %v", err)
	}
	if p.Type == "" || p.RepoURL == "" || p.RepoPassword == "" || len(p.Env) == 0 {
		t.Errorf("destination not decoded: %+v", p)
	}
	if got := p.Retention.policy(); got != (restic.RetentionPolicy{Last: 1, Hourly: 2, Daily: 7, Weekly: 4, Monthly: 6, Yearly: 1}) {
		t.Errorf("keep rules = %+v", got)
	}
	if err := p.Repository.Validate(); err != nil || len(p.Repository.Hosts) == 0 || len(p.Repository.Tags) == 0 {
		t.Errorf("repository pass = %+v (%v), want valid with filters", p.Repository, err)
	}
}

func TestForgetPreviewGroups(t *testing.T) {
	groups := []restic.ForgetGroup{
		{
			Host: "old", Paths: []string{"/srv"},
			Keep: []restic.SnapshotInfo{{ID: "k1"}},
			// restic lists newest first: the report lists oldest first.
			Remove: []restic.SnapshotInfo{
				{ID: "r3", Time: "2024-03-01T00:00:00+01:00"},
				{ID: "r1", Time: "2024-01-01T00:00:00Z"},
				{ID: "r2", Time: "2024-02-01T00:00:00Z", Tags: []string{"policy:abc"}},
			},
		},
		{
			Host: "new", Paths: []string{"/srv"}, Tags: []string{"policy:abc"},
			Keep:   []restic.SnapshotInfo{{ID: "k2"}, {ID: "k3"}},
			Remove: []restic.SnapshotInfo{{ID: "r4", Time: "2026-01-01T00:00:00Z", Tags: []string{"policy:abc"}}},
		},
		{Host: "idle", Keep: []restic.SnapshotInfo{{ID: "k4"}}},
	}

	out, truncated := forgetPreviewGroups(groups, 10)
	if truncated || len(out) != 3 {
		t.Fatalf("groups = %d, truncated %v; want 3, not truncated", len(out), truncated)
	}
	ids := func(i int) []string {
		var got []string
		for _, s := range out[i].Remove {
			got = append(got, s.ResticSnapshotId)
		}
		return got
	}
	if got := ids(0); len(got) != 3 || got[0] != "r1" || got[1] != "r2" || got[2] != "r3" {
		t.Errorf("first group removes %v, want r1 r2 r3 (oldest first)", got)
	}
	if out[0].KeepCount != 1 || out[0].RemoveCount != 3 || out[0].RemovePolicyCount != 1 {
		t.Errorf("first group counts = keep %d, remove %d, policy %d", out[0].KeepCount, out[0].RemoveCount, out[0].RemovePolicyCount)
	}
	if out[1].KeepCount != 2 || out[1].RemovePolicyCount != 1 || out[2].RemoveCount != 0 || len(out[2].Remove) != 0 {
		t.Errorf("other groups = %+v, %+v", out[1], out[2])
	}

	// Capped at 2 listed snapshots: the counts stay complete.
	out, truncated = forgetPreviewGroups(groups, 2)
	if !truncated || len(out[0].Remove) != 2 || len(out[1].Remove) != 0 {
		t.Fatalf("capped report: truncated %v, listed %d + %d; want truncated, 2 + 0", truncated, len(out[0].Remove), len(out[1].Remove))
	}
	if out[0].RemoveCount != 3 || out[1].RemoveCount != 1 || out[1].RemovePolicyCount != 1 {
		t.Errorf("capped counts = %d, %d (policy %d); want 3, 1 (1)", out[0].RemoveCount, out[1].RemoveCount, out[1].RemovePolicyCount)
	}
}
