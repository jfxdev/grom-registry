package automation

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	"github.com/jfxdev/grom/backend/internal/platform/registrymaintenance"
)

// ErrMaintenanceActive reports that a backup or another collection holds
// global maintenance.
var ErrMaintenanceActive = maintenance.ErrActive

// ErrCollectionNotRecorded reports that the collection itself completed but
// its completion could not be stored or audited. The returned run describes
// the completed collection; callers must not report it as failed.
var ErrCollectionNotRecorded = errors.New("garbage collection completed but was not fully recorded")

// Collector is the private registry maintenance agent.
type Collector interface {
	Collect(ctx context.Context) (registrymaintenance.GarbageCollection, error)
}

// MaintenanceGate is the process-wide quiescence controller shared with
// backups and request tracking.
type MaintenanceGate interface {
	Begin(ctx context.Context) (func(), error)
	Enter() (func(), bool)
	Active() bool
}

type AuditRecorder interface {
	Record(ctx context.Context, actor foundation.PrincipalRef, action, resourceKind string, resourceID foundation.ID, metadata map[string]any) error
}

// GarbageCollector is the single path for manual and scheduled blob
// collection: it enters global maintenance, which drains and blocks
// mutations and registry traffic, asks the agent to stop Distribution, run
// its collector, and start a fresh process, then records and audits the run.
type GarbageCollector struct {
	store     *Store
	collector Collector
	gate      MaintenanceGate
	audit     AuditRecorder
	metrics   GarbageCollectionMetrics
	now       func() time.Time
}

// GarbageCollectionMetrics receives the bounded outcome of every collection
// attempt: completed, failed, busy (another maintenance operation was active),
// or not_started (the drain or the run record failed). It must not block.
type GarbageCollectionMetrics interface {
	GarbageCollection(trigger, result string, duration time.Duration, reclaimedBytes, bytesAfter int64)
}

// Garbage-collection attempt results reported to GarbageCollectionMetrics.
const (
	CollectionCompleted  = "completed"
	CollectionFailed     = "failed"
	CollectionBusy       = "busy"
	CollectionNotStarted = "not_started"
)

// SetMetrics installs an optional metrics sink. Call it during startup.
func (g *GarbageCollector) SetMetrics(metrics GarbageCollectionMetrics) {
	g.metrics = metrics
}

func NewGarbageCollector(store *Store, collector Collector, gate MaintenanceGate, audit AuditRecorder) *GarbageCollector {
	return &GarbageCollector{store: store, collector: collector, gate: gate, audit: audit, now: func() time.Time { return time.Now().UTC() }}
}

// Run collects unreferenced blobs. It returns ErrMaintenanceActive without a
// recorded run when another maintenance operation is active. A positive
// drainTimeout bounds only the wait for in-flight requests to finish, never
// the collection itself. When the collection fails, the returned run has been
// recorded as failed. When the collection succeeds but its completion cannot
// be stored or audited, Run returns the completed run with an error wrapping
// ErrCollectionNotRecorded.
func (g *GarbageCollector) Run(ctx context.Context, trigger string, actor foundation.PrincipalRef, drainTimeout time.Duration) (*GarbageCollectionRun, error) {
	run, err := g.run(ctx, trigger, actor, drainTimeout)
	if g.metrics != nil {
		g.observe(trigger, run, err)
	}
	return run, err
}

func (g *GarbageCollector) observe(trigger string, run *GarbageCollectionRun, err error) {
	switch {
	case run == nil && errors.Is(err, ErrMaintenanceActive):
		g.metrics.GarbageCollection(trigger, CollectionBusy, 0, 0, 0)
	case run == nil || run.Status == constants.GarbageCollectionRunning:
		g.metrics.GarbageCollection(trigger, CollectionNotStarted, 0, 0, 0)
	default:
		var duration time.Duration
		if run.DurationMs != nil {
			duration = time.Duration(*run.DurationMs) * time.Millisecond
		}
		if run.Status != constants.GarbageCollectionCompleted {
			g.metrics.GarbageCollection(trigger, CollectionFailed, duration, 0, 0)
			return
		}
		var reclaimed, after int64 = 0, -1
		if run.ReclaimedBytes != nil {
			reclaimed = *run.ReclaimedBytes
		}
		if run.BytesAfter != nil {
			after = *run.BytesAfter
		}
		g.metrics.GarbageCollection(trigger, CollectionCompleted, duration, reclaimed, after)
	}
}

func (g *GarbageCollector) run(ctx context.Context, trigger string, actor foundation.PrincipalRef, drainTimeout time.Duration) (*GarbageCollectionRun, error) {
	drainCtx := ctx
	if drainTimeout > 0 {
		var cancel context.CancelFunc
		drainCtx, cancel = context.WithTimeout(ctx, drainTimeout)
		defer cancel()
	}
	end, err := g.gate.Begin(drainCtx)
	if err != nil {
		if errors.Is(err, maintenance.ErrActive) {
			return nil, ErrMaintenanceActive
		}
		return nil, err
	}
	defer end()
	run := &GarbageCollectionRun{
		ID: uuid.NewString(), Trigger: trigger, ActorID: actor.ID.String(),
		Status: constants.GarbageCollectionRunning, StartedAt: g.now(),
	}
	if err := g.store.createGarbageCollection(ctx, run); err != nil {
		return nil, err
	}
	runID := foundation.ID(run.ID)
	if err := g.record(ctx, actor, constants.AuditGarbageCollectionStarted, runID, map[string]any{"trigger": trigger}); err != nil {
		return run, g.fail(ctx, run, "Could not record the collection start.", err)
	}
	result, err := g.collector.Collect(ctx)
	if err != nil {
		_ = g.record(context.WithoutCancel(ctx), actor, constants.AuditGarbageCollectionFailed, runID,
			map[string]any{"message": "registry garbage collection failed", "trigger": trigger})
		return run, g.fail(ctx, run, "Registry garbage collection failed; see the maintenance agent log.", err)
	}
	completedAt := g.now()
	run.Status = constants.GarbageCollectionCompleted
	run.Message = "Collection completed."
	run.StartedAt = result.StartedAt.UTC()
	if !result.CompletedAt.IsZero() {
		completedAt = result.CompletedAt.UTC()
	}
	run.CompletedAt = &completedAt
	run.BytesBefore, run.BytesAfter, run.ReclaimedBytes = &result.BytesBefore, &result.BytesAfter, &result.ReclaimedBytes
	duration := max(completedAt.Sub(run.StartedAt).Milliseconds(), 0)
	run.DurationMs = &duration
	var recordErr error
	if err := g.store.completeGarbageCollection(context.WithoutCancel(ctx), run); err != nil {
		recordErr = err
	}
	if err := g.record(context.WithoutCancel(ctx), actor, constants.AuditGarbageCollectionCompleted, runID, map[string]any{
		"startedAt": run.StartedAt, "completedAt": completedAt, "reclaimedBytes": result.ReclaimedBytes,
		"durationMs": duration, "trigger": trigger,
	}); err != nil {
		recordErr = errors.Join(recordErr, err)
	}
	if recordErr != nil {
		return run, errors.Join(ErrCollectionNotRecorded, recordErr)
	}
	return run, nil
}

func (g *GarbageCollector) fail(ctx context.Context, run *GarbageCollectionRun, message string, cause error) error {
	completedAt := g.now()
	run.Status = constants.GarbageCollectionFailed
	run.Message = message
	run.CompletedAt = &completedAt
	duration := max(completedAt.Sub(run.StartedAt).Milliseconds(), 0)
	run.DurationMs = &duration
	if err := g.store.completeGarbageCollection(context.WithoutCancel(ctx), run); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func (g *GarbageCollector) record(ctx context.Context, actor foundation.PrincipalRef, action string, id foundation.ID, metadata map[string]any) error {
	if g.audit == nil {
		return nil
	}
	return g.audit.Record(ctx, actor, action, constants.AuditResourceGarbageCollection, id, metadata)
}

// Runs returns recent manual and scheduled collections, newest first.
func (g *GarbageCollector) Runs(ctx context.Context, limit int) ([]GarbageCollectionRun, error) {
	return g.store.GarbageCollections(ctx, limit)
}
