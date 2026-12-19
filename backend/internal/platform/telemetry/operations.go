package telemetry

import (
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/prometheus/client_golang/prometheus"
)

// operationMetrics covers maintenance and registry operations that run outside
// the request path: garbage collection, lifecycle (retention) runs, manual
// artifact deletions, and pull-through imports.
type operationMetrics struct {
	gcRuns        *prometheus.CounterVec
	gcDuration    *prometheus.HistogramVec
	gcReclaimed   prometheus.Counter
	gcLastSuccess prometheus.Gauge

	lifecycleRuns      *prometheus.CounterVec
	lifecycleManifests *prometheus.CounterVec
	lifecycleDuration  *prometheus.HistogramVec

	artifactDeletions        *prometheus.CounterVec
	artifactDeletedManifests prometheus.Counter

	pullThroughRequests       *prometheus.CounterVec
	pullThroughImports        *prometheus.CounterVec
	pullThroughImportDuration *prometheus.HistogramVec
	pullThroughInFlight       *funcGauge

	manifestRequests *prometheus.CounterVec
}

var maintenanceBuckets = []float64{1, 5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200}

func newOperationMetrics() operationMetrics {
	return operationMetrics{
		gcRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "gc", Name: "runs_total",
			Help: "Blob garbage collections by trigger and result (completed, failed, busy, not_started).",
		}, []string{"trigger", "result"}),
		gcDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "gc", Name: "duration_seconds",
			Help:    "Duration of completed and failed garbage collections.",
			Buckets: maintenanceBuckets,
		}, []string{"trigger"}),
		gcReclaimed: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "gc", Name: "reclaimed_bytes_total",
			Help: "Physical bytes reclaimed by completed garbage collections.",
		}),
		gcLastSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "gc", Name: "last_success_timestamp_seconds",
			Help: "Unix time of the latest completed garbage collection in this process.",
		}),
		lifecycleRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "lifecycle", Name: "runs_total",
			Help: "Retention executions by trigger and final status.",
		}, []string{"trigger", "status"}),
		lifecycleManifests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "lifecycle", Name: "manifests_total",
			Help: "Manifests processed by retention executions, by trigger and result.",
		}, []string{"trigger", "result"}),
		lifecycleDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "lifecycle", Name: "run_duration_seconds",
			Help:    "Duration of retention executions.",
			Buckets: maintenanceBuckets,
		}, []string{"trigger"}),
		artifactDeletions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "artifact_deletions_total",
			Help: "Manual artifact deletions by status.",
		}, []string{"status"}),
		artifactDeletedManifests: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "artifact_deleted_manifests_total",
			Help: "Manifests, including unreferenced index children, removed by manual artifact deletions.",
		}),
		pullThroughRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "pull_through", Name: "requests_total",
			Help: "Pull-through manifest resolutions by upstream and outcome (cache_hit, imported, stale, failed).",
		}, []string{"upstream", "outcome"}),
		pullThroughImports: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "pull_through", Name: "imports_total",
			Help: "Upstream copies into local storage by upstream and result.",
		}, []string{"upstream", "result"}),
		pullThroughImportDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "pull_through", Name: "import_duration_seconds",
			Help:    "Duration of upstream copies.",
			Buckets: []float64{0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 900},
		}, []string{"upstream"}),
		pullThroughInFlight: newFuncGauge(
			prometheus.BuildFQName(namespace, "pull_through", "imports_in_flight"),
			"Upstream copies currently holding an import slot.",
		),
		manifestRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "manifest_requests_total",
			Help: "Artifact-level manifest pulls (GET) and pushes (PUT) by project and outcome.",
		}, []string{"project", "action", "outcome"}),
	}
}

func (o operationMetrics) collectors() []prometheus.Collector {
	return []prometheus.Collector{
		o.gcRuns, o.gcDuration, o.gcReclaimed, o.gcLastSuccess,
		o.lifecycleRuns, o.lifecycleManifests, o.lifecycleDuration,
		o.artifactDeletions, o.artifactDeletedManifests,
		o.pullThroughRequests, o.pullThroughImports, o.pullThroughImportDuration, o.pullThroughInFlight,
		o.manifestRequests,
	}
}

// Garbage-collection results.
const (
	GCCompleted  = "completed"
	GCFailed     = "failed"
	GCBusy       = "busy"
	GCNotStarted = "not_started"
)

// GarbageCollection records one collection attempt. A completed collection
// also refreshes the physical storage gauge from its post-collection
// measurement.
func (m *Metrics) GarbageCollection(trigger, result string, duration time.Duration, reclaimedBytes, bytesAfter int64) {
	if m == nil {
		return
	}
	trigger = oneOf(trigger, constants.AutomationTriggerManual, constants.AutomationTriggerScheduled)
	result = oneOf(result, GCCompleted, GCFailed, GCBusy, GCNotStarted)
	m.ops.gcRuns.WithLabelValues(trigger, result).Inc()
	if result != GCCompleted && result != GCFailed {
		return
	}
	m.ops.gcDuration.WithLabelValues(trigger).Observe(duration.Seconds())
	if result == GCCompleted {
		if reclaimedBytes > 0 {
			m.ops.gcReclaimed.Add(float64(reclaimedBytes))
		}
		m.ops.gcLastSuccess.SetToCurrentTime()
		m.storage.setPhysical(bytesAfter)
	}
}

// LifecycleRun records one finished retention execution with its per-manifest
// results.
func (m *Metrics) LifecycleRun(trigger, status string, deleted, skipped, failed int, duration time.Duration) {
	if m == nil {
		return
	}
	trigger = oneOf(trigger, constants.AutomationTriggerManual, constants.AutomationTriggerScheduled)
	m.ops.lifecycleRuns.WithLabelValues(trigger, oneOf(status,
		constants.LifecycleRunCompleted, constants.LifecycleRunPartiallyCompleted, constants.LifecycleRunFailed,
	)).Inc()
	for result, count := range map[string]int{
		constants.LifecycleItemDeleted: deleted,
		constants.LifecycleItemSkipped: skipped,
		constants.LifecycleItemFailed:  failed,
	} {
		if count > 0 {
			m.ops.lifecycleManifests.WithLabelValues(trigger, result).Add(float64(count))
		}
	}
	m.ops.lifecycleDuration.WithLabelValues(trigger).Observe(duration.Seconds())
}

// ArtifactDeletion records one finished manual artifact deletion.
func (m *Metrics) ArtifactDeletion(status string, deletedManifests int) {
	if m == nil {
		return
	}
	m.ops.artifactDeletions.WithLabelValues(oneOf(status,
		constants.ArtifactDeletionCompleted, constants.ArtifactDeletionFailed,
	)).Inc()
	if deletedManifests > 0 {
		m.ops.artifactDeletedManifests.Add(float64(deletedManifests))
	}
}

// Pull-through outcomes and import results.
const (
	PullThroughCacheHit = "cache_hit"
	PullThroughImported = "imported"
	PullThroughStale    = "stale"
	PullThroughFailed   = "failed"

	ImportSuccess = "success"
	ImportFailed  = "failed"
)

// PullThroughResolution records how one authorized pull-through manifest
// request was satisfied.
func (m *Metrics) PullThroughResolution(upstream, outcome string) {
	if m == nil {
		return
	}
	m.ops.pullThroughRequests.WithLabelValues(pullThroughUpstream(upstream), oneOf(outcome,
		PullThroughCacheHit, PullThroughImported, PullThroughStale, PullThroughFailed,
	)).Inc()
}

// PullThroughImport records one upstream copy.
func (m *Metrics) PullThroughImport(upstream, result string, duration time.Duration) {
	if m == nil {
		return
	}
	upstream = pullThroughUpstream(upstream)
	m.ops.pullThroughImports.WithLabelValues(upstream, oneOf(result, ImportSuccess, ImportFailed)).Inc()
	m.ops.pullThroughImportDuration.WithLabelValues(upstream).Observe(duration.Seconds())
}

// RegisterPullThroughImports reports occupied import slots.
func (m *Metrics) RegisterPullThroughImports(inFlight func() int) {
	if m == nil {
		return
	}
	m.ops.pullThroughInFlight.set(inFlight)
}

func pullThroughUpstream(upstream string) string {
	return oneOf(upstream, constants.ProjectUpstreamDockerHub, constants.ProjectUpstreamGHCR)
}
