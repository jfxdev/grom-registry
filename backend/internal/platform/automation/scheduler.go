package automation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
)

// RetentionTarget is a repository that opted into scheduled retention.
type RetentionTarget struct {
	RepositoryID foundation.ID
	ProjectID    foundation.ID
}

// RetentionResult is the safe, displayable outcome of one scheduled run.
// Retry asks the scheduler to attempt the repository again in this window.
type RetentionResult struct {
	Status  string
	Message string
	RunID   string
	Retry   bool
}

// RetentionJobs is the narrow Registry capability the scheduler drives.
type RetentionJobs interface {
	ScheduledRetentionTargets(ctx context.Context) ([]RetentionTarget, error)
	RunScheduledRetention(ctx context.Context, target RetentionTarget, installationLimit int, window time.Time) (RetentionResult, error)
	ExecutionActive(ctx context.Context) (bool, error)
	LatestManifestDeletion(ctx context.Context) (*time.Time, error)
}

type Options struct {
	Window           Window
	RetentionEnabled bool
	GCEnabled        bool
	RetentionLimit   int
	Logger           *slog.Logger
}

// Scheduler runs due background jobs once per maintenance window: every
// opted-in repository's retention, then one garbage collection.
type Scheduler struct {
	options   Options
	store     *Store
	retention RetentionJobs
	collector *GarbageCollector
	gate      MaintenanceGate
	logger    *slog.Logger
	now       func() time.Time
	// gcRetryAfter delays the next scheduled collection attempt after one
	// that could not drain or begin maintenance.
	gcRetryAfter time.Time
}

func NewScheduler(options Options, store *Store, retention RetentionJobs, collector *GarbageCollector, gate MaintenanceGate) *Scheduler {
	logger := options.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if options.RetentionLimit <= 0 {
		options.RetentionLimit = constants.DefaultScheduledRetentionMaxDeletions
	}
	return &Scheduler{
		options: options, store: store, retention: retention, collector: collector, gate: gate,
		logger: logger, now: func() time.Time { return time.Now().UTC() },
	}
}

// Enabled reports whether any background job is enabled.
func (s *Scheduler) Enabled() bool {
	return s.options.RetentionEnabled || s.options.GCEnabled
}

// Run ticks until ctx is cancelled. A job that already started keeps its own
// context so shutdown does not interrupt a deletion or collection midway.
func (s *Scheduler) Run(ctx context.Context) {
	if !s.Enabled() {
		return
	}
	s.logger.Info("background maintenance scheduler started",
		"window_start", s.options.Window.Start(), "window_duration", s.options.Window.Duration.String(),
		"timezone", s.options.Window.Location.String(),
		"scheduled_retention", s.options.RetentionEnabled, "scheduled_garbage_collection", s.options.GCEnabled)
	ticker := time.NewTicker(constants.AutomationTickInterval)
	defer ticker.Stop()
	for {
		s.Tick(ctx, s.now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Tick runs the work due at now. It is safe to call repeatedly: database
// claims prevent a job from running twice in one window.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) {
	window, inside := s.options.Window.Active(now)
	if !inside || ctx.Err() != nil {
		return
	}
	pending := false
	if s.options.RetentionEnabled {
		pending = s.runRetention(ctx, window)
	}
	if s.options.GCEnabled && ctx.Err() == nil {
		s.runGarbageCollection(ctx, window, now, pending)
	}
}

// runRetention reports whether any repository is still pending in window.
func (s *Scheduler) runRetention(ctx context.Context, window time.Time) bool {
	targets, err := s.retention.ScheduledRetentionTargets(ctx)
	if err != nil {
		s.logger.Error("list scheduled retention repositories", "error", err)
		return true
	}
	pending := false
	for _, target := range targets {
		if ctx.Err() != nil {
			return true
		}
		key := RetentionJobKey(target.RepositoryID)
		state, err := s.store.Job(ctx, key)
		if err != nil {
			s.logger.Error("read scheduled retention state", "repository_id", target.RepositoryID, "error", err)
			pending = true
			continue
		}
		if state != nil && state.WindowAt != nil && !state.WindowAt.Before(window) {
			continue
		}
		leave, allowed := s.gate.Enter()
		if !allowed {
			s.note(ctx, key, window, "A backup or garbage collection is in progress; retrying in this window.")
			pending = true
			continue
		}
		if s.runRetentionTarget(ctx, key, target, window) {
			pending = true
		}
		leave()
	}
	return pending
}

func (s *Scheduler) runRetentionTarget(ctx context.Context, key string, target RetentionTarget, window time.Time) bool {
	claimed, previous, err := s.store.Claim(ctx, key, window, s.now())
	if err != nil {
		s.logger.Error("claim scheduled retention", "repository_id", target.RepositoryID, "error", err)
		return true
	}
	if !claimed {
		return false
	}
	jobCtx := context.WithoutCancel(ctx)
	result, err := s.retention.RunScheduledRetention(jobCtx, target, s.options.RetentionLimit, window)
	if err != nil {
		s.logger.Error("scheduled retention failed", "repository_id", target.RepositoryID, "error", err)
		if result.Status == "" || result.Status == constants.AutomationStatusWaiting {
			result.Status = constants.AutomationStatusFailed
		}
		if result.Message == "" {
			result.Message = "Scheduled retention failed; see the server log."
		}
		result.Retry = false
	}
	if result.Retry {
		if err := s.store.Release(jobCtx, key, window, previous, constants.AutomationStatusWaiting, result.Message, s.now()); err != nil {
			s.logger.Error("release scheduled retention claim", "repository_id", target.RepositoryID, "error", err)
		}
		return true
	}
	s.logger.Info("scheduled retention finished", "repository_id", target.RepositoryID, "status", result.Status, "run_id", result.RunID)
	if err := s.store.Finish(jobCtx, key, window, result.Status, result.Message, result.RunID, s.now()); err != nil {
		s.logger.Error("record scheduled retention outcome", "repository_id", target.RepositoryID, "error", err)
	}
	return false
}

func (s *Scheduler) runGarbageCollection(ctx context.Context, window, now time.Time, retentionPending bool) {
	key := constants.AutomationJobGarbageCollection
	state, err := s.store.Job(ctx, key)
	if err != nil {
		s.logger.Error("read scheduled garbage collection state", "error", err)
		return
	}
	if state != nil && state.WindowAt != nil && !state.WindowAt.Before(window) {
		return
	}
	if s.collector == nil {
		s.note(ctx, key, window, "The registry maintenance agent is not configured.")
		return
	}
	if retentionPending {
		s.note(ctx, key, window, "Waiting for scheduled retention to finish in this window.")
		return
	}
	if active, err := s.retention.ExecutionActive(ctx); err != nil || active {
		if err != nil {
			s.logger.Error("check active lifecycle executions", "error", err)
		}
		s.note(ctx, key, window, "A lifecycle execution is in progress; retrying in this window.")
		return
	}
	if s.gate.Active() {
		s.note(ctx, key, window, "Another maintenance operation is in progress; retrying in this window.")
		return
	}
	if now.Before(s.gcRetryAfter) {
		return
	}
	needed, err := s.collectionNeeded(ctx)
	if err != nil {
		s.logger.Error("check deletions since the last garbage collection", "error", err)
		return
	}
	claimed, previous, err := s.store.Claim(ctx, key, window, s.now())
	if err != nil || !claimed {
		if err != nil {
			s.logger.Error("claim scheduled garbage collection", "error", err)
		}
		return
	}
	jobCtx := context.WithoutCancel(ctx)
	if !needed {
		_ = s.store.Finish(jobCtx, key, window, constants.AutomationStatusSkipped,
			"No manifest was deleted since the last completed collection.", "", s.now())
		return
	}
	actor := foundation.PrincipalRef{Kind: constants.SystemPrincipalKind, ID: foundation.ID(constants.SystemPrincipalID)}
	run, err := s.collector.Run(jobCtx, constants.AutomationTriggerScheduled, actor, constants.AutomationDrainTimeout)
	if errors.Is(err, ErrCollectionNotRecorded) {
		s.logger.Error("scheduled garbage collection completed but was not fully recorded", "run_id", run.ID, "error", err)
		err = nil
	}
	switch {
	case errors.Is(err, ErrMaintenanceActive) || (run == nil && errors.Is(err, context.DeadlineExceeded)):
		s.gcRetryAfter = now.Add(constants.AutomationDrainRetryDelay)
		message := "Another maintenance operation is in progress; retrying in this window."
		if errors.Is(err, context.DeadlineExceeded) {
			message = "In-flight registry requests did not finish in time; retrying later in this window."
		}
		_ = s.store.Release(jobCtx, key, window, previous, constants.AutomationStatusWaiting, message, s.now())
	case err != nil:
		s.logger.Error("scheduled garbage collection failed", "error", err)
		runID := ""
		if run != nil {
			runID = run.ID
		}
		_ = s.store.Finish(jobCtx, key, window, constants.AutomationStatusFailed,
			"Garbage collection failed; see the server log.", runID, s.now())
	default:
		message := "Collection completed."
		if run.ReclaimedBytes != nil && run.DurationMs != nil {
			message = fmt.Sprintf("Reclaimed %s in %s.", FormatBytes(*run.ReclaimedBytes),
				(time.Duration(*run.DurationMs) * time.Millisecond).Round(time.Second))
		}
		s.logger.Info("scheduled garbage collection finished", "run_id", run.ID, "reclaimed_bytes", run.ReclaimedBytes)
		_ = s.store.Finish(jobCtx, key, window, constants.AutomationStatusCompleted, message, run.ID, s.now())
	}
}

// collectionNeeded skips a collection, and its brief registry pause, when no
// manifest was deleted after the last completed collection started.
func (s *Scheduler) collectionNeeded(ctx context.Context) (bool, error) {
	last, err := s.store.LastCompletedGarbageCollection(ctx)
	if err != nil || last == nil {
		return true, err
	}
	deleted, err := s.retention.LatestManifestDeletion(ctx)
	if err != nil {
		return false, err
	}
	return deleted != nil && !deleted.Before(last.StartedAt), nil
}

func (s *Scheduler) note(ctx context.Context, key string, window time.Time, message string) {
	if err := s.store.Note(ctx, key, window, constants.AutomationStatusWaiting, message, s.now()); err != nil {
		s.logger.Error("record background job state", "job", key, "error", err)
	}
}

// RetentionJobKey names a repository's scheduled retention job.
func RetentionJobKey(repositoryID foundation.ID) string {
	return constants.AutomationJobRetentionPrefix + repositoryID.String()
}

// Status describes one background job for display.
type Status struct {
	Enabled     bool
	Window      Window
	NextRunAt   *time.Time
	LastAttempt *JobState
}

// RetentionStatus reports scheduled retention for a repository. A repository
// that has not opted in has no next run.
func (s *Scheduler) RetentionStatus(ctx context.Context, repositoryID foundation.ID, repositoryEnabled bool) (Status, error) {
	return s.status(ctx, RetentionJobKey(repositoryID), s.options.RetentionEnabled && repositoryEnabled, s.options.RetentionEnabled)
}

// GarbageCollectionStatus reports the scheduled collection job.
func (s *Scheduler) GarbageCollectionStatus(ctx context.Context) (Status, error) {
	return s.status(ctx, constants.AutomationJobGarbageCollection, s.options.GCEnabled, s.options.GCEnabled)
}

func (s *Scheduler) status(ctx context.Context, key string, due, enabled bool) (Status, error) {
	state, err := s.store.Job(ctx, key)
	if err != nil {
		return Status{}, err
	}
	status := Status{Enabled: enabled, Window: s.options.Window, LastAttempt: state}
	if !due {
		return status, nil
	}
	now := s.now()
	next := s.options.Window.NextStart(now)
	if window, inside := s.options.Window.Active(now); inside && (state == nil || state.WindowAt == nil || state.WindowAt.Before(window)) {
		next = window
	}
	status.NextRunAt = &next
	return status, nil
}

// RetentionLimit is the installation-wide ceiling for one scheduled run.
func (s *Scheduler) RetentionLimit() int {
	return s.options.RetentionLimit
}

// RetentionScheduleInfo reports the installation scheduler and a
// repository's next due window to MCP tools, using the same per-repository
// state as RetentionStatus so a window that already ran is never reported.
func (s *Scheduler) RetentionScheduleInfo(ctx context.Context, repositoryID foundation.ID, repositoryEnabled bool) (bool, int, *time.Time, error) {
	status, err := s.RetentionStatus(ctx, repositoryID, repositoryEnabled)
	if err != nil {
		return false, 0, nil, err
	}
	return status.Enabled, s.options.RetentionLimit, status.NextRunAt, nil
}

// GarbageCollections returns recent collections for display.
func (s *Scheduler) GarbageCollections(ctx context.Context, limit int) ([]GarbageCollectionRun, error) {
	return s.store.GarbageCollections(ctx, limit)
}

// FormatBytes renders a byte count with decimal size units.
func FormatBytes(bytes int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	value := float64(bytes)
	unit := 0
	for value >= 1000 && unit < len(units)-1 {
		value /= 1000
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
