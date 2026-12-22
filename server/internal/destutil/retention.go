package destutil

import (
	"encoding/json"
	"fmt"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// RetentionFilters decodes a destination's stored retention host and tag
// filters (JSON arrays). An empty column reads as no filter.
func RetentionFilters(dest *db.Destination) (hosts, tags []string, err error) {
	if hosts, err = decodeStringList(dest.RetentionHosts); err != nil {
		return nil, nil, fmt.Errorf("retention_hosts: %w", err)
	}
	if tags, err = decodeStringList(dest.RetentionTags); err != nil {
		return nil, nil, fmt.Errorf("retention_tags: %w", err)
	}
	return hosts, tags, nil
}

// RepositorySweep returns the repository-wide retention pass of dest (issue
// #559), or nil when its scope only covers the attached policies. The stored
// settings are validated again: a sweep never runs with settings the API
// would refuse.
func RepositorySweep(dest *db.Destination) (*retention.RepositorySweep, error) {
	switch dest.RetentionScope {
	case retention.ScopePolicies, "":
		return nil, nil
	case retention.ScopeRepository:
	default:
		return nil, fmt.Errorf("unknown retention scope %q", dest.RetentionScope)
	}
	hosts, tags, err := RetentionFilters(dest)
	if err != nil {
		return nil, err
	}
	sweep := &retention.RepositorySweep{GroupBy: dest.RetentionGroupBy, Hosts: hosts, Tags: tags}
	if err := sweep.Validate(); err != nil {
		return nil, err
	}
	return sweep, nil
}

// EncodeStringList encodes a host or tag filter for storage, "[]" when empty.
func EncodeStringList(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(values) // a []string always marshals
	return string(b)
}

func decodeStringList(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return nil, nil
	}
	return values, nil
}
