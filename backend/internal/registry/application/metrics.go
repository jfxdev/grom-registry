package application

import (
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

// OperationMetrics receives bounded outcomes of registry operations for
// operational telemetry. Implementations must be cheap and must not block;
// the application layer never depends on a metrics library.
type OperationMetrics interface {
	LifecycleRun(trigger, status string, deleted, skipped, failed int, duration time.Duration)
	ArtifactDeletion(status string, deletedManifests int)
	PullThroughResolution(upstream, outcome string)
	PullThroughImport(upstream, result string, duration time.Duration)
}

// Pull-through outcomes reported to OperationMetrics.
const (
	PullThroughOutcomeCacheHit = "cache_hit"
	PullThroughOutcomeImported = "imported"
	PullThroughOutcomeStale    = "stale"
	PullThroughOutcomeFailed   = "failed"

	PullThroughImportSucceeded = "success"
	PullThroughImportFailed    = "failed"
)

// SetMetrics installs an optional metrics sink. Call it during startup.
func (s *LifecycleService) SetMetrics(metrics OperationMetrics) { s.metrics = metrics }

// SetMetrics installs an optional metrics sink. Call it during startup.
func (s *ArtifactDeletionService) SetMetrics(metrics OperationMetrics) { s.metrics = metrics }

// SetMetrics installs an optional metrics sink and must be called during
// startup, after SetMaxConcurrentImports.
func (s *PullThroughService) SetMetrics(metrics OperationMetrics) { s.metrics = metrics }

// ImportsInFlight reports how many upstream copies hold an import slot.
func (s *PullThroughService) ImportsInFlight() int { return len(s.imports) }

func (s *LifecycleService) observeRun(run *registrydomain.LifecycleRun) {
	if s.metrics == nil || run == nil {
		return
	}
	var deleted, skipped, failed int
	for _, item := range run.Items {
		switch item.Status {
		case constants.LifecycleItemDeleted:
			deleted++
		case constants.LifecycleItemFailed:
			failed++
		default:
			skipped++
		}
	}
	var duration time.Duration
	if run.CompletedAt != nil {
		duration = max(run.CompletedAt.Sub(run.StartedAt), 0)
	}
	s.metrics.LifecycleRun(run.Trigger, run.Status, deleted, skipped, failed, duration)
}
