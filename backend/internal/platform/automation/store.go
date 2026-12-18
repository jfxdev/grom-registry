package automation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/uptrace/bun"
)

// JobState is the latest scheduled attempt of one background job.
type JobState struct {
	Key         string
	WindowAt    *time.Time
	Status      string
	Message     string
	RunID       string
	StartedAt   *time.Time
	CompletedAt *time.Time
	UpdatedAt   time.Time
}

// GarbageCollectionRun records one manual or scheduled blob collection.
type GarbageCollectionRun struct {
	ID             string     `json:"id"`
	Trigger        string     `json:"trigger"`
	ActorID        string     `json:"-"`
	Status         string     `json:"status"`
	Message        string     `json:"message"`
	StartedAt      time.Time  `json:"startedAt"`
	CompletedAt    *time.Time `json:"completedAt"`
	DurationMs     *int64     `json:"durationMs"`
	BytesBefore    *int64     `json:"bytesBefore"`
	BytesAfter     *int64     `json:"bytesAfter"`
	ReclaimedBytes *int64     `json:"reclaimedBytes"`
}

type jobModel struct {
	bun.BaseModel `bun:"table:automation_jobs,alias:aj"`
	Key           string     `bun:"job_key,pk"`
	WindowAt      *time.Time `bun:"window_at"`
	Status        string     `bun:"status,notnull"`
	Message       string     `bun:"message,notnull"`
	RunID         string     `bun:"run_id,notnull"`
	StartedAt     *time.Time `bun:"started_at"`
	CompletedAt   *time.Time `bun:"completed_at"`
	UpdatedAt     time.Time  `bun:"updated_at,notnull"`
}

type garbageCollectionRunModel struct {
	bun.BaseModel  `bun:"table:garbage_collection_runs,alias:gcr"`
	ID             string     `bun:"id,pk"`
	Trigger        string     `bun:"trigger_kind,notnull"`
	ActorID        string     `bun:"actor_id,notnull"`
	Status         string     `bun:"status,notnull"`
	Message        string     `bun:"message,notnull"`
	StartedAt      time.Time  `bun:"started_at,notnull"`
	CompletedAt    *time.Time `bun:"completed_at"`
	BytesBefore    *int64     `bun:"bytes_before"`
	BytesAfter     *int64     `bun:"bytes_after"`
	ReclaimedBytes *int64     `bun:"reclaimed_bytes"`
}

// Store persists background job claims and garbage-collection history.
type Store struct{ db bun.IDB }

func NewStore(db bun.IDB) *Store { return &Store{db: db} }

// Job returns a job's latest attempt, or nil when it never ran.
func (s *Store) Job(ctx context.Context, key string) (*JobState, error) {
	var model jobModel
	if err := s.db.NewSelect().Model(&model).Where("job_key = ?", key).Scan(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &JobState{
		Key: model.Key, WindowAt: model.WindowAt, Status: model.Status, Message: model.Message,
		RunID: model.RunID, StartedAt: model.StartedAt, CompletedAt: model.CompletedAt, UpdatedAt: model.UpdatedAt,
	}, nil
}

func (s *Store) ensureJob(ctx context.Context, key string, now time.Time) error {
	_, err := s.db.NewInsert().Model(&jobModel{Key: key, Status: constants.AutomationStatusWaiting, UpdatedAt: now}).
		On("CONFLICT (job_key) DO NOTHING").Exec(ctx)
	return err
}

// Claim atomically marks a job as running for window. It succeeds at most
// once per window, whichever process or restart attempts it, and returns the
// previously claimed window so a transient conflict can release the claim.
func (s *Store) Claim(ctx context.Context, key string, window, now time.Time) (bool, *time.Time, error) {
	if err := s.ensureJob(ctx, key, now); err != nil {
		return false, nil, err
	}
	current, err := s.Job(ctx, key)
	if err != nil || current == nil {
		return false, nil, err
	}
	if current.WindowAt != nil && !current.WindowAt.Before(window) {
		return false, nil, nil
	}
	update := s.db.NewUpdate().Model((*jobModel)(nil)).
		Set("window_at = ?", window).Set("status = ?", constants.AutomationStatusRunning).
		Set("message = ?", "").Set("run_id = ?", "").Set("started_at = ?", now).
		Set("completed_at = NULL").Set("updated_at = ?", now).
		Where("job_key = ?", key)
	if current.WindowAt == nil {
		update = update.Where("window_at IS NULL")
	} else {
		update = update.Where("window_at = ?", *current.WindowAt)
	}
	result, err := update.Exec(ctx)
	if err != nil {
		return false, nil, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, nil, err
	}
	return rows == 1, current.WindowAt, nil
}

// Release returns a claimed window to the previous value so a job blocked by
// a transient conflict is attempted again in the same window.
func (s *Store) Release(ctx context.Context, key string, window time.Time, previous *time.Time, status, message string, now time.Time) error {
	_, err := s.db.NewUpdate().Model((*jobModel)(nil)).
		Set("window_at = ?", previous).Set("status = ?", status).Set("message = ?", message).
		Set("completed_at = NULL").Set("updated_at = ?", now).
		Where("job_key = ?", key).Where("window_at = ?", window).Exec(ctx)
	return err
}

// Finish records the outcome of a claimed window.
func (s *Store) Finish(ctx context.Context, key string, window time.Time, status, message, runID string, now time.Time) error {
	_, err := s.db.NewUpdate().Model((*jobModel)(nil)).
		Set("status = ?", status).Set("message = ?", message).Set("run_id = ?", runID).
		Set("completed_at = ?", now).Set("updated_at = ?", now).
		Where("job_key = ?", key).Where("window_at = ?", window).Exec(ctx)
	return err
}

// Note records why a due job is waiting without claiming its window. It never
// overwrites the outcome of the current or a later window.
func (s *Store) Note(ctx context.Context, key string, window time.Time, status, message string, now time.Time) error {
	if err := s.ensureJob(ctx, key, now); err != nil {
		return err
	}
	_, err := s.db.NewUpdate().Model((*jobModel)(nil)).
		Set("status = ?", status).Set("message = ?", message).Set("updated_at = ?", now).
		Where("job_key = ?", key).Where("window_at IS NULL OR window_at < ?", window).Exec(ctx)
	return err
}

// InterruptRunning marks jobs and collections left running by a stopped
// process. Grom supports one active process, so at boot nothing else can be
// running them.
func (s *Store) InterruptRunning(ctx context.Context, now time.Time) error {
	if _, err := s.db.NewUpdate().Model((*jobModel)(nil)).
		Set("status = ?", constants.AutomationStatusInterrupted).
		Set("message = ?", "Grom stopped while this job was running.").
		Set("completed_at = ?", now).Set("updated_at = ?", now).
		Where("status = ?", constants.AutomationStatusRunning).Exec(ctx); err != nil {
		return err
	}
	_, err := s.db.NewUpdate().Model((*garbageCollectionRunModel)(nil)).
		Set("status = ?", constants.GarbageCollectionInterrupted).
		Set("message = ?", "Grom stopped while this collection was running.").
		Set("completed_at = ?", now).
		Where("status = ?", constants.GarbageCollectionRunning).Exec(ctx)
	return err
}

func (s *Store) createGarbageCollection(ctx context.Context, run *GarbageCollectionRun) error {
	_, err := s.db.NewInsert().Model(&garbageCollectionRunModel{
		ID: run.ID, Trigger: run.Trigger, ActorID: run.ActorID, Status: run.Status,
		Message: run.Message, StartedAt: run.StartedAt,
	}).Exec(ctx)
	return err
}

func (s *Store) completeGarbageCollection(ctx context.Context, run *GarbageCollectionRun) error {
	_, err := s.db.NewUpdate().Model((*garbageCollectionRunModel)(nil)).
		Set("status = ?", run.Status).Set("message = ?", run.Message).
		Set("started_at = ?", run.StartedAt).Set("completed_at = ?", run.CompletedAt).Set("bytes_before = ?", run.BytesBefore).
		Set("bytes_after = ?", run.BytesAfter).Set("reclaimed_bytes = ?", run.ReclaimedBytes).
		Where("id = ?", run.ID).Exec(ctx)
	return err
}

// GarbageCollections returns the newest collections first.
func (s *Store) GarbageCollections(ctx context.Context, limit int) ([]GarbageCollectionRun, error) {
	var models []garbageCollectionRunModel
	if err := s.db.NewSelect().Model(&models).OrderExpr("started_at DESC, id DESC").Limit(limit).Scan(ctx); err != nil {
		return nil, err
	}
	runs := make([]GarbageCollectionRun, 0, len(models))
	for i := range models {
		runs = append(runs, toGarbageCollectionRun(&models[i]))
	}
	return runs, nil
}

// LastCompletedGarbageCollection returns the newest successful collection.
func (s *Store) LastCompletedGarbageCollection(ctx context.Context) (*GarbageCollectionRun, error) {
	var model garbageCollectionRunModel
	if err := s.db.NewSelect().Model(&model).Where("status = ?", constants.GarbageCollectionCompleted).
		OrderExpr("started_at DESC").Limit(1).Scan(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	run := toGarbageCollectionRun(&model)
	return &run, nil
}

func toGarbageCollectionRun(model *garbageCollectionRunModel) GarbageCollectionRun {
	run := GarbageCollectionRun{
		ID: model.ID, Trigger: model.Trigger, ActorID: model.ActorID, Status: model.Status,
		Message: model.Message, StartedAt: model.StartedAt.UTC(), CompletedAt: model.CompletedAt,
		BytesBefore: model.BytesBefore, BytesAfter: model.BytesAfter, ReclaimedBytes: model.ReclaimedBytes,
	}
	if model.CompletedAt != nil {
		duration := model.CompletedAt.Sub(model.StartedAt).Milliseconds()
		duration = max(duration, 0)
		run.DurationMs = &duration
	}
	return run
}
