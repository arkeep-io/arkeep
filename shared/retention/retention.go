// Package retention defines the retention scope of a destination: which
// snapshots of its repository a retention sweep may forget. It is shared by
// the server, which validates and stores the settings and builds the sweep
// payload, and the agent, which validates them again and turns them into
// restic arguments.
package retention

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Scopes of a destination's retention.
const (
	// ScopePolicies sweeps the snapshots of the policies attached to the
	// destination only, one "policy:<id>" tag at a time. The default.
	ScopePolicies = "policies"
	// ScopeRepository also sweeps every other snapshot of the repository
	// (imported ones, those of detached or deleted policies) in one more
	// forget pass, grouped by GroupBy and narrowed by Hosts and Tags.
	ScopeRepository = "repository"
)

// Groupings of the repository-wide pass, passed to restic forget --group-by.
const (
	// GroupByHostPathsTags keeps every tag set in its own group. Each group of
	// an Arkeep policy's snapshots is then a subset of a group the per-policy
	// pass already applied the same keep rules to, so the repository-wide
	// pass never removes a policy snapshot that pass keeps. The default.
	GroupByHostPathsTags = "host,paths,tags"
	// GroupByHostPaths merges snapshots of the same host and paths whatever
	// their tags: an imported history joins the timeline of the policy that
	// now backs up the same paths, and ages out as new snapshots arrive.
	GroupByHostPaths = "host,paths"
)

// maxFilters caps the host and tag filters of the repository-wide pass.
const maxFilters = 20

var (
	// Host names as restic records them: no spaces, nothing restic's flag
	// parser would read differently. Same rule as shared/repair.
	hostRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)
	// Tags such as "policy:<id>". No comma: restic reads "a,b" in one --tag
	// as "a and b". Same rule as shared/repair.
	tagRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+=-]{0,254}$`)
)

// RepositorySweep is the repository-wide forget pass of a destination whose
// scope is ScopeRepository. Its JSON form is the "repository" field of the
// retention sweep and preview payloads. It holds no secret.
type RepositorySweep struct {
	GroupBy string `json:"group_by"`
	// Hosts and Tags restrict the pass to the snapshots of these hosts, and
	// carrying one of these tags. Empty means every snapshot.
	Hosts []string `json:"hosts,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}

// Validate checks the grouping and every filter, which come from the user.
func (s RepositorySweep) Validate() error {
	switch s.GroupBy {
	case GroupByHostPathsTags, GroupByHostPaths:
	case "":
		return errors.New("retention group_by is required")
	default:
		return fmt.Errorf("unknown retention group_by %q: expected %q or %q", s.GroupBy, GroupByHostPathsTags, GroupByHostPaths)
	}
	if err := checkAll("host", s.Hosts, hostRe, "letters, digits, '.', '_' and '-', starting with a letter or digit"); err != nil {
		return err
	}
	return checkAll("tag", s.Tags, tagRe, "letters, digits and '.', '_', ':', '@', '+', '=', '-', starting with a letter or digit")
}

// Label names the repository-wide pass in a retention job's per-tag results,
// next to the "policy:<id>" tags of the per-policy pass, e.g.
// "repository:host,paths,tags".
func (s RepositorySweep) Label() string {
	return "repository:" + s.GroupBy
}

// Describe summarises the pass for logs, e.g.
// "group by host,paths,tags, hosts a b, tags x".
func (s RepositorySweep) Describe() string {
	parts := []string{"group by " + s.GroupBy}
	if len(s.Hosts) > 0 {
		parts = append(parts, "hosts "+strings.Join(s.Hosts, " "))
	}
	if len(s.Tags) > 0 {
		parts = append(parts, "tags "+strings.Join(s.Tags, " "))
	}
	return strings.Join(parts, ", ")
}

// PolicySnapshot reports whether a snapshot with these tags was made by an
// Arkeep policy: it carries a "policy:<id>" tag (or one of its command
// source tags).
func PolicySnapshot(tags []string) bool {
	for _, t := range tags {
		if strings.HasPrefix(t, "policy:") {
			return true
		}
	}
	return false
}

func checkAll(what string, values []string, re *regexp.Regexp, rule string) error {
	if len(values) > maxFilters {
		return fmt.Errorf("at most %d %s filters", maxFilters, what)
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if !re.MatchString(v) {
			return fmt.Errorf("invalid %s %q: expected %s", what, v, rule)
		}
		if seen[v] {
			return fmt.Errorf("duplicate %s %q", what, v)
		}
		seen[v] = true
	}
	return nil
}
