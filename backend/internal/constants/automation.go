package constants

import "time"

const (
	AutomationTriggerManual    = "manual"
	AutomationTriggerScheduled = "scheduled"

	// DefaultRetentionScheduleMaxDeletions applies to repositories that
	// enable scheduled retention without choosing their own limit.
	DefaultRetentionScheduleMaxDeletions = 50
	// MaxRetentionScheduleDeletions bounds both the per-repository and the
	// installation-wide limit of digests deleted by one scheduled run.
	MaxRetentionScheduleDeletions = 1000
	// DefaultScheduledRetentionMaxDeletions is the installation-wide ceiling
	// applied on top of each repository's own limit.
	DefaultScheduledRetentionMaxDeletions = 100

	// LifecycleLockStaleAfter is how long a lifecycle lock left by an
	// interrupted process blocks another execution of the same repository.
	LifecycleLockStaleAfter = 30 * time.Minute

	// AutomationTickInterval is how often the background scheduler checks
	// whether a maintenance window has due work.
	AutomationTickInterval = time.Minute
	// AutomationDrainTimeout bounds how long a scheduled collection waits for
	// in-flight requests before it gives up and lets traffic resume.
	AutomationDrainTimeout = 2 * time.Minute
	// AutomationDrainRetryDelay is how long a scheduled collection waits
	// after a drain timeout or a maintenance conflict before it tries again,
	// so a long upload is not repeatedly blocked for most of the window.
	AutomationDrainRetryDelay = 10 * time.Minute

	AutomationJobGarbageCollection = "garbage_collection"
	AutomationJobRetentionPrefix   = "retention:"

	AutomationStatusRunning            = "running"
	AutomationStatusCompleted          = "completed"
	AutomationStatusPartiallyCompleted = "partially_completed"
	AutomationStatusFailed             = "failed"
	AutomationStatusSkipped            = "skipped"
	AutomationStatusWaiting            = "waiting"
	AutomationStatusInterrupted        = "interrupted"

	GarbageCollectionRunning     = "running"
	GarbageCollectionCompleted   = "completed"
	GarbageCollectionFailed      = "failed"
	GarbageCollectionInterrupted = "interrupted"

	SystemPrincipalKind = "system"
	SystemPrincipalID   = "grom"
)
