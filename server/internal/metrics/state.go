package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

// stateScrapeTimeout bounds the database reads of one scrape.
const stateScrapeTimeout = 10 * time.Second

var (
	policyLabels      = []string{"policy_id", "policy_name"}
	destinationLabels = []string{"destination_id", "destination_name"}
	// operation is "retention" or "check", as in the
	// destination_maintenance_stale event payload.
	maintenanceLabels = []string{"destination_id", "destination_name", "operation"}

	policyLastSuccessDesc = prometheus.NewDesc("arkeep_policy_last_success_timestamp_seconds",
		"Unix time at which the policy's most recent succeeded backup ended. Absent until its first success.",
		policyLabels, nil)
	policyLastDurationDesc = prometheus.NewDesc("arkeep_policy_last_backup_duration_seconds",
		"Wall-clock duration of the policy's most recent succeeded backup.",
		policyLabels, nil)
	policyLastAddedDesc = prometheus.NewDesc("arkeep_policy_last_backup_added_bytes",
		"Bytes the policy's most recent succeeded backup added to its repositories, over all its destinations.",
		policyLabels, nil)
	policySnapshotsDesc = prometheus.NewDesc("arkeep_policy_snapshots",
		"Number of snapshots of the policy known to the server, over all its destinations.",
		policyLabels, nil)
	policyStaleDesc = prometheus.NewDesc("arkeep_policy_stale",
		"1 while the policy's backups are overdue (a policy_stale alert is open), else 0.",
		policyLabels, nil)

	destinationSnapshotsDesc = prometheus.NewDesc("arkeep_destination_snapshots",
		"Number of snapshots in the destination's repository known to the server, imported ones included.",
		destinationLabels, nil)
	destinationRepoSizeDesc = prometheus.NewDesc("arkeep_destination_repo_size_bytes",
		"Deduplicated on-disk size of the destination's repository, as of its last measurement.",
		destinationLabels, nil)
	destinationLastSuccessDesc = prometheus.NewDesc("arkeep_destination_last_success_timestamp_seconds",
		"Unix time at which the destination's most recent succeeded retention sweep or integrity check ended. Absent until its first success.",
		maintenanceLabels, nil)
	destinationLastDurationDesc = prometheus.NewDesc("arkeep_destination_last_duration_seconds",
		"Wall-clock duration of the destination's most recent succeeded retention sweep or integrity check.",
		maintenanceLabels, nil)
	destinationStaleDesc = prometheus.NewDesc("arkeep_destination_stale",
		"1 while the destination's retention sweeps or integrity checks are overdue (a destination_maintenance_stale alert is open), else 0.",
		maintenanceLabels, nil)
)

// StateSource reads the state the collector exposes.
type StateSource interface {
	PolicyMetrics(ctx context.Context) ([]repositories.PolicyMetrics, error)
	DestinationMetrics(ctx context.Context) ([]repositories.DestinationMetrics, error)
}

// stateCollector exposes per-policy and per-destination gauges read from the
// database on every scrape, so they are right after a restart and never
// drift from what the GUI shows.
type stateCollector struct {
	source StateSource
	logger *zap.Logger
}

// RegisterStateCollector registers the per-policy and per-destination
// gauges. A failed read is logged and leaves out that scrape's policy or
// destination series, rather than failing the whole /metrics response.
func RegisterStateCollector(reg prometheus.Registerer, source StateSource, logger *zap.Logger) error {
	return reg.Register(&stateCollector{source: source, logger: logger.Named("metrics")})
}

// Describe implements prometheus.Collector.
func (c *stateCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{
		policyLastSuccessDesc, policyLastDurationDesc, policyLastAddedDesc, policySnapshotsDesc, policyStaleDesc,
		destinationSnapshotsDesc, destinationRepoSizeDesc, destinationLastSuccessDesc, destinationLastDurationDesc,
		destinationStaleDesc,
	} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *stateCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), stateScrapeTimeout)
	defer cancel()

	if policies, err := c.source.PolicyMetrics(ctx); err != nil {
		c.logger.Warn("per-policy metrics unavailable", zap.Error(err))
	} else {
		for _, p := range policies {
			labels := []string{p.ID.String(), p.Name}
			if run := p.LastSuccess; run != nil {
				gauge(ch, policyLastSuccessDesc, unixSeconds(run.EndedAt), labels...)
				if d, ok := duration(run); ok {
					gauge(ch, policyLastDurationDesc, d, labels...)
				}
				gauge(ch, policyLastAddedDesc, float64(p.LastAddedBytes), labels...)
			}
			gauge(ch, policySnapshotsDesc, float64(p.Snapshots), labels...)
			gauge(ch, policyStaleDesc, boolValue(p.Stale), labels...)
		}
	}

	if destinations, err := c.source.DestinationMetrics(ctx); err != nil {
		c.logger.Warn("per-destination metrics unavailable", zap.Error(err))
	} else {
		for _, d := range destinations {
			labels := []string{d.ID.String(), d.Name}
			gauge(ch, destinationSnapshotsDesc, float64(d.Snapshots), labels...)
			gauge(ch, destinationRepoSizeDesc, float64(d.RepoSizeBytes), labels...)
			for _, op := range []struct {
				name  string
				last  *repositories.LastRun
				stale bool
			}{
				{"retention", d.LastRetention, d.RetentionStale},
				{"check", d.LastCheck, d.CheckStale},
			} {
				opLabels := append(append([]string{}, labels...), op.name)
				if op.last != nil {
					gauge(ch, destinationLastSuccessDesc, unixSeconds(op.last.EndedAt), opLabels...)
					if secs, ok := duration(op.last); ok {
						gauge(ch, destinationLastDurationDesc, secs, opLabels...)
					}
				}
				gauge(ch, destinationStaleDesc, boolValue(op.stale), opLabels...)
			}
		}
	}
}

func gauge(ch chan<- prometheus.Metric, desc *prometheus.Desc, v float64, labels ...string) {
	ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, v, labels...)
}

func unixSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}

// duration returns the run's wall-clock duration in seconds, if its start is
// known.
func duration(run *repositories.LastRun) (float64, bool) {
	if run.StartedAt == nil || run.EndedAt.Before(*run.StartedAt) {
		return 0, false
	}
	return run.EndedAt.Sub(*run.StartedAt).Seconds(), true
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
