package restic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/arkeep-io/arkeep/shared/retention"
)

// ForgetGroup is one group of snapshots that `restic forget --json` applied
// the keep rules to. Host, Paths and Tags are empty when the grouping does not
// include them.
type ForgetGroup struct {
	Host   string         `json:"host"`
	Paths  []string       `json:"paths"`
	Tags   []string       `json:"tags"`
	Keep   []SnapshotInfo `json:"keep"`
	Remove []SnapshotInfo `json:"remove"`
}

// ForgetRepository runs the repository-wide retention pass of a destination
// whose retention scope is the whole repository (issue #559): one
// `restic forget --prune` over every snapshot of the repository, grouped by
// sweep.GroupBy and narrowed by its host and tag filters, unlike Forget,
// which is always scoped to one policy's tag. The caller opted in to this
// scope explicitly, after a preview (ForgetPreview).
func (w *Wrapper) ForgetRepository(ctx context.Context, dest Destination, policy RetentionPolicy, sweep retention.RepositorySweep) error {
	args, err := buildRepositoryForgetArgs(policy, sweep, false)
	if err != nil {
		return err
	}
	return w.run(ctx, dest, args)
}

// ForgetPreview returns what ForgetRepository would keep and remove now,
// from `restic forget --dry-run --no-lock --json`. It changes nothing and
// takes no lock, so it can run while a backup holds the repository.
func (w *Wrapper) ForgetPreview(ctx context.Context, dest Destination, policy RetentionPolicy, sweep retention.RepositorySweep) ([]ForgetGroup, error) {
	args, err := buildRepositoryForgetArgs(policy, sweep, true)
	if err != nil {
		return nil, err
	}
	out, err := w.output(ctx, dest, args)
	if err != nil {
		return nil, err
	}
	return parseForgetGroups(out)
}

// buildRepositoryForgetArgs assembles the restic forget arguments of the
// repository-wide pass. It validates the settings again, since they come
// from the user through the server, and refuses a policy without any keep
// rule. dryRun builds the preview: --dry-run --no-lock, without --prune,
// whose own dry run would read the whole repository index for nothing.
func buildRepositoryForgetArgs(policy RetentionPolicy, sweep retention.RepositorySweep, dryRun bool) ([]string, error) {
	if !policy.IsEnabled() {
		return nil, errors.New("restic: refusing to run a repository-wide forget without a keep rule")
	}
	if err := sweep.Validate(); err != nil {
		return nil, fmt.Errorf("restic: %w", err)
	}
	args := []string{"forget", "--json", "--group-by", sweep.GroupBy}
	if dryRun {
		args = append(args, "--dry-run", "--no-lock")
	} else {
		// See buildForgetArgs for --cleanup-cache.
		args = append(args, "--prune", "--cleanup-cache")
	}
	for _, host := range sweep.Hosts {
		args = append(args, "--host", host)
	}
	for _, tag := range sweep.Tags {
		args = append(args, "--tag", tag)
	}
	return appendKeepArgs(args, policy), nil
}

// parseForgetGroups decodes the output of `restic forget --json`. restic
// prints nothing at all when no snapshot matched the filters.
func parseForgetGroups(out []byte) ([]ForgetGroup, error) {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil, nil
	}
	var groups []ForgetGroup
	if err := json.Unmarshal(out, &groups); err != nil {
		return nil, fmt.Errorf("restic: failed to parse forget output: %w", err)
	}
	return groups, nil
}
