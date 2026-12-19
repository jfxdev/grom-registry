package automation

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	"github.com/jfxdev/grom/backend/internal/platform/registrymaintenance"
	"github.com/uptrace/bun"
)

func openStore(t *testing.T) (*Store, *bun.DB) {
	t.Helper()
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "grom.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, 5*time.Second, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	return NewStore(db), db
}

type fakeJobs struct {
	mu         sync.Mutex
	targets    []RetentionTarget
	listErr    error
	results    []RetentionResult
	runErr     error
	runs       int
	limits     []int
	active     bool
	activeErr  error
	deleted    *time.Time
	deletedErr error
}

func (f *fakeJobs) ScheduledRetentionTargets(context.Context) ([]RetentionTarget, error) {
	return f.targets, f.listErr
}

func (f *fakeJobs) RunScheduledRetention(_ context.Context, _ RetentionTarget, limit int, _ time.Time) (RetentionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	f.limits = append(f.limits, limit)
	result := RetentionResult{Status: constants.AutomationStatusCompleted, Message: "1 deleted, 0 skipped, 0 failed, 0 deferred to a later window.", RunID: "run-1"}
	if len(f.results) > 0 {
		result, f.results = f.results[0], f.results[1:]
	}
	return result, f.runErr
}

func (f *fakeJobs) ExecutionActive(context.Context) (bool, error) { return f.active, f.activeErr }

func (f *fakeJobs) LatestManifestDeletion(context.Context) (*time.Time, error) {
	return f.deleted, f.deletedErr
}

type fakeCollector struct {
	calls int
	err   error
}

func (c *fakeCollector) Collect(context.Context) (registrymaintenance.GarbageCollection, error) {
	c.calls++
	if c.err != nil {
		return registrymaintenance.GarbageCollection{}, c.err
	}
	started := time.Date(2026, 12, 18, 3, 1, 0, 0, time.UTC)
	return registrymaintenance.GarbageCollection{
		StartedAt: started, CompletedAt: started.Add(90 * time.Second),
		BytesBefore: 3_000_000_000, BytesAfter: 1_980_000_000, ReclaimedBytes: 1_020_000_000,
	}, nil
}

type recordedAudit struct {
	actor    foundation.PrincipalRef
	action   string
	metadata map[string]any
}

type fakeAudit struct {
	events []recordedAudit
	failOn string
}

func (a *fakeAudit) Record(_ context.Context, actor foundation.PrincipalRef, action, _ string, _ foundation.ID, metadata map[string]any) error {
	if action == a.failOn {
		return errors.New("audit unavailable")
	}
	a.events = append(a.events, recordedAudit{actor: actor, action: action, metadata: metadata})
	return nil
}

// busyGate reports no active maintenance but refuses to begin, as when a
// backup starts between the scheduler's check and the collection.
type busyGate struct{}

func (busyGate) Begin(context.Context) (func(), error) { return nil, maintenance.ErrActive }
func (busyGate) Enter() (func(), bool)                 { return func() {}, true }
func (busyGate) Active() bool                          { return false }

var windowStart = time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)

func testWindow() Window {
	return Window{Hour: 3, Minute: 0, Duration: 2 * time.Hour, Location: time.UTC}
}

func jobState(t *testing.T, store *Store, key string) *JobState {
	t.Helper()
	state, err := store.Job(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestSchedulerRunsRetentionThenCollectsOncePerWindow(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	repository := foundation.NewID()
	jobs := &fakeJobs{targets: []RetentionTarget{{RepositoryID: repository, ProjectID: foundation.NewID()}}}
	collector := &fakeCollector{}
	audit := &fakeAudit{}
	gate := maintenance.New()
	scheduler := NewScheduler(Options{Window: testWindow(), RetentionEnabled: true, GCEnabled: true, RetentionLimit: 7},
		store, jobs, NewGarbageCollector(store, collector, gate, audit), gate)

	scheduler.Tick(ctx, windowStart.Add(-time.Minute))
	if jobs.runs != 0 || collector.calls != 0 {
		t.Fatal("jobs ran outside the maintenance window")
	}

	scheduler.Tick(ctx, windowStart.Add(time.Minute))
	retention := jobState(t, store, RetentionJobKey(repository))
	if retention == nil || retention.Status != constants.AutomationStatusCompleted || retention.RunID != "run-1" ||
		retention.WindowAt == nil || !retention.WindowAt.Equal(windowStart) || retention.CompletedAt == nil {
		t.Fatalf("retention state = %+v", retention)
	}
	if len(jobs.limits) != 1 || jobs.limits[0] != 7 {
		t.Fatalf("installation limit passed = %v", jobs.limits)
	}
	collection := jobState(t, store, constants.AutomationJobGarbageCollection)
	if collection == nil || collection.Status != constants.AutomationStatusCompleted || collection.Message != "Reclaimed 1.0 GB in 1m30s." {
		t.Fatalf("collection state = %+v", collection)
	}
	if collector.calls != 1 || len(audit.events) != 2 || audit.events[0].action != constants.AuditGarbageCollectionStarted ||
		audit.events[1].action != constants.AuditGarbageCollectionCompleted || audit.events[1].metadata["trigger"] != constants.AutomationTriggerScheduled ||
		audit.events[0].actor.Kind != constants.SystemPrincipalKind {
		t.Fatalf("collector calls = %d, audit = %+v", collector.calls, audit.events)
	}
	runs, err := scheduler.GarbageCollections(ctx, 10)
	if err != nil || len(runs) != 1 || runs[0].Trigger != constants.AutomationTriggerScheduled ||
		runs[0].DurationMs == nil || *runs[0].DurationMs != 90_000 || runs[0].ReclaimedBytes == nil || *runs[0].ReclaimedBytes != 1_020_000_000 {
		t.Fatalf("runs = %+v, %v", runs, err)
	}

	// Later ticks and a fresh scheduler (a restart) never repeat the window.
	scheduler.Tick(ctx, windowStart.Add(5*time.Minute))
	NewScheduler(Options{Window: testWindow(), RetentionEnabled: true, GCEnabled: true}, store, jobs,
		NewGarbageCollector(store, collector, gate, audit), gate).Tick(ctx, windowStart.Add(6*time.Minute))
	if jobs.runs != 1 || collector.calls != 1 {
		t.Fatalf("window repeated: retention %d, collection %d", jobs.runs, collector.calls)
	}

	// Nothing was deleted since the collection, so the next window skips it.
	next := windowStart.Add(24 * time.Hour)
	scheduler.Tick(ctx, next.Add(time.Minute))
	collection = jobState(t, store, constants.AutomationJobGarbageCollection)
	if collector.calls != 1 || collection.Status != constants.AutomationStatusSkipped || !collection.WindowAt.Equal(next) {
		t.Fatalf("collection without deletions = %+v, calls %d", collection, collector.calls)
	}

	// A deletion after the last collection makes the following window collect.
	deleted := windowStart.Add(time.Hour)
	jobs.deleted = &deleted
	scheduler.Tick(ctx, next.Add(24*time.Hour+time.Minute))
	if collector.calls != 2 || jobs.runs != 3 {
		t.Fatalf("third window: retention %d, collection %d", jobs.runs, collector.calls)
	}
}

func TestSchedulerRetriesTransientRetentionConflictsInTheSameWindow(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	repository := foundation.NewID()
	jobs := &fakeJobs{
		targets: []RetentionTarget{{RepositoryID: repository}},
		results: []RetentionResult{{Status: constants.AutomationStatusWaiting, Message: "busy", Retry: true}},
	}
	collector := &fakeCollector{}
	gate := maintenance.New()
	scheduler := NewScheduler(Options{Window: testWindow(), RetentionEnabled: true, GCEnabled: true}, store, jobs,
		NewGarbageCollector(store, collector, gate, nil), gate)

	scheduler.Tick(ctx, windowStart.Add(time.Minute))
	state := jobState(t, store, RetentionJobKey(repository))
	if state.Status != constants.AutomationStatusWaiting || state.Message != "busy" || state.WindowAt != nil {
		t.Fatalf("released retention = %+v", state)
	}
	collection := jobState(t, store, constants.AutomationJobGarbageCollection)
	if collector.calls != 0 || collection.Status != constants.AutomationStatusWaiting ||
		collection.Message != "Waiting for scheduled retention to finish in this window." {
		t.Fatalf("collection while retention pending = %+v", collection)
	}

	scheduler.Tick(ctx, windowStart.Add(2*time.Minute))
	if state = jobState(t, store, RetentionJobKey(repository)); state.Status != constants.AutomationStatusCompleted || jobs.runs != 2 {
		t.Fatalf("retried retention = %+v after %d runs", state, jobs.runs)
	}
	if collector.calls != 1 {
		t.Fatalf("collection did not follow the retried retention: %d", collector.calls)
	}
}

func TestSchedulerRecordsRetentionFailuresWithoutRetrying(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	repository := foundation.NewID()
	jobs := &fakeJobs{
		targets: []RetentionTarget{{RepositoryID: repository}},
		results: []RetentionResult{{Status: constants.AutomationStatusWaiting, Retry: true}},
		runErr:  errors.New("boom"),
	}
	gate := maintenance.New()
	scheduler := NewScheduler(Options{Window: testWindow(), RetentionEnabled: true}, store, jobs, nil, gate)
	scheduler.Tick(ctx, windowStart.Add(time.Minute))
	scheduler.Tick(ctx, windowStart.Add(2*time.Minute))
	state := jobState(t, store, RetentionJobKey(repository))
	if jobs.runs != 1 || state.Status != constants.AutomationStatusFailed || state.Message != "Scheduled retention failed; see the server log." {
		t.Fatalf("failed retention = %+v after %d runs", state, jobs.runs)
	}
}

func TestSchedulerDefersJobsDuringMaintenanceAndLifecycleRuns(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	repository := foundation.NewID()
	jobs := &fakeJobs{targets: []RetentionTarget{{RepositoryID: repository}}}
	collector := &fakeCollector{}
	gate := maintenance.New()
	scheduler := NewScheduler(Options{Window: testWindow(), RetentionEnabled: true, GCEnabled: true}, store, jobs,
		NewGarbageCollector(store, collector, gate, nil), gate)

	endBackup, err := gate.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	scheduler.Tick(ctx, windowStart.Add(time.Minute))
	if state := jobState(t, store, RetentionJobKey(repository)); jobs.runs != 0 || state.WindowAt != nil ||
		state.Message != "A backup or garbage collection is in progress; retrying in this window." {
		t.Fatalf("retention during backup = %+v", state)
	}
	endBackup()

	// With retention done, collection still waits for lifecycle locks, failed
	// lock checks, and other maintenance.
	scheduler.Tick(ctx, windowStart.Add(2*time.Minute))
	jobs.deleted = nil
	collectionOnly := NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, jobs,
		NewGarbageCollector(store, collector, gate, nil), gate)
	if err := store.Release(ctx, constants.AutomationJobGarbageCollection, windowStart, nil, constants.AutomationStatusWaiting, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	calls := collector.calls
	jobs.active = true
	collectionOnly.Tick(ctx, windowStart.Add(3*time.Minute))
	if state := jobState(t, store, constants.AutomationJobGarbageCollection); state.Message != "A lifecycle execution is in progress; retrying in this window." {
		t.Fatalf("collection during lifecycle run = %+v", state)
	}
	jobs.active, jobs.activeErr = false, errors.New("database unavailable")
	collectionOnly.Tick(ctx, windowStart.Add(4*time.Minute))
	jobs.activeErr = nil
	endBackup, err = gate.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	collectionOnly.Tick(ctx, windowStart.Add(5*time.Minute))
	if state := jobState(t, store, constants.AutomationJobGarbageCollection); state.Message != "Another maintenance operation is in progress; retrying in this window." {
		t.Fatalf("collection during maintenance = %+v", state)
	}
	endBackup()
	if collector.calls != calls {
		t.Fatalf("collection ran while blocked: %d", collector.calls)
	}

	// A maintenance operation that starts after the checks releases the claim.
	deleted := windowStart.Add(time.Hour)
	jobs.deleted = &deleted
	busy := NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, jobs,
		NewGarbageCollector(store, collector, busyGate{}, nil), busyGate{})
	busy.Tick(ctx, windowStart.Add(6*time.Minute))
	if state := jobState(t, store, constants.AutomationJobGarbageCollection); state.WindowAt != nil || state.Status != constants.AutomationStatusWaiting {
		t.Fatalf("collection racing maintenance = %+v", state)
	}
}

func TestSchedulerWaitsWhenRetentionCannotBeListedOrCollectorIsMissing(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	jobs := &fakeJobs{listErr: errors.New("database unavailable")}
	gate := maintenance.New()
	NewScheduler(Options{Window: testWindow(), RetentionEnabled: true, GCEnabled: true}, store, jobs,
		NewGarbageCollector(store, &fakeCollector{}, gate, nil), gate).Tick(ctx, windowStart.Add(time.Minute))
	if state := jobState(t, store, constants.AutomationJobGarbageCollection); state.Message != "Waiting for scheduled retention to finish in this window." {
		t.Fatalf("collection after failed listing = %+v", state)
	}
	NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, &fakeJobs{}, nil, gate).Tick(ctx, windowStart.Add(time.Minute))
	if state := jobState(t, store, constants.AutomationJobGarbageCollection); state.Message != "The registry maintenance agent is not configured." {
		t.Fatalf("collection without agent = %+v", state)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	NewScheduler(Options{Window: testWindow(), RetentionEnabled: true}, store, &fakeJobs{targets: []RetentionTarget{{RepositoryID: foundation.NewID()}}}, nil, gate).
		Tick(cancelled, windowStart.Add(time.Minute))
}

func TestSchedulerRecordsFailedCollections(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	gate := maintenance.New()
	audit := &fakeAudit{}
	collector := &fakeCollector{err: errors.New("agent unavailable")}
	scheduler := NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, &fakeJobs{}, NewGarbageCollector(store, collector, gate, audit), gate)
	scheduler.Tick(ctx, windowStart.Add(time.Minute))
	state := jobState(t, store, constants.AutomationJobGarbageCollection)
	if state.Status != constants.AutomationStatusFailed || state.RunID == "" {
		t.Fatalf("failed collection job = %+v", state)
	}
	runs, err := store.GarbageCollections(ctx, 10)
	if err != nil || len(runs) != 1 || runs[0].Status != constants.GarbageCollectionFailed || runs[0].CompletedAt == nil {
		t.Fatalf("failed collection run = %+v, %v", runs, err)
	}
	if last, err := store.LastCompletedGarbageCollection(ctx); err != nil || last != nil {
		t.Fatalf("failed run counted as completed: %+v, %v", last, err)
	}
	if len(audit.events) != 2 || audit.events[1].action != constants.AuditGarbageCollectionFailed {
		t.Fatalf("audit = %+v", audit.events)
	}

	// A collection whose start cannot be audited never reaches the agent.
	collector.err = nil
	failing := NewGarbageCollector(store, collector, gate, &fakeAudit{failOn: constants.AuditGarbageCollectionStarted})
	run, err := failing.Run(ctx, constants.AutomationTriggerManual, foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}, 0)
	if err == nil || run == nil || run.Status != constants.GarbageCollectionFailed || collector.calls != 1 {
		t.Fatalf("unaudited collection = %+v, %v, calls %d", run, err, collector.calls)
	}
	history, err := failing.Runs(ctx, 1)
	if err != nil || len(history) != 1 || history[0].ID != run.ID {
		t.Fatalf("latest run = %+v, %v", history, err)
	}
	if _, err := NewGarbageCollector(store, collector, busyGate{}, nil).Run(ctx, constants.AutomationTriggerManual, foundation.PrincipalRef{}, time.Second); !errors.Is(err, ErrMaintenanceActive) {
		t.Fatalf("collection during maintenance = %v", err)
	}
}

func TestSchedulerStatusAndInterruptedRuns(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	gate := maintenance.New()
	repository := foundation.NewID()
	scheduler := NewScheduler(Options{Window: testWindow(), RetentionEnabled: true, GCEnabled: true}, store, &fakeJobs{}, nil, gate)
	scheduler.now = func() time.Time { return windowStart.Add(time.Minute) }

	if !scheduler.Enabled() || scheduler.RetentionLimit() != constants.DefaultScheduledRetentionMaxDeletions {
		t.Fatalf("enabled = %v, limit = %d", scheduler.Enabled(), scheduler.RetentionLimit())
	}
	status, err := scheduler.RetentionStatus(ctx, repository, true)
	if err != nil || !status.Enabled || status.NextRunAt == nil || !status.NextRunAt.Equal(windowStart) || status.LastAttempt != nil {
		t.Fatalf("due retention status = %+v, %v", status, err)
	}
	if status, err = scheduler.RetentionStatus(ctx, repository, false); err != nil || !status.Enabled || status.NextRunAt != nil {
		t.Fatalf("opted-out retention status = %+v, %v", status, err)
	}
	enabled, limit, next, err := scheduler.RetentionScheduleInfo(ctx, repository, true)
	if err != nil || !enabled || limit != constants.DefaultScheduledRetentionMaxDeletions || next == nil || !next.Equal(windowStart) {
		t.Fatalf("schedule info = %v, %d, %v, %v", enabled, limit, next, err)
	}
	if enabled, _, next, err = scheduler.RetentionScheduleInfo(ctx, repository, false); err != nil || !enabled || next != nil {
		t.Fatalf("opted-out schedule info = %v, %v, %v", enabled, next, err)
	}
	// Once this repository ran in the current window, the next run is the
	// following window, matching the web status.
	if claimed, _, err := store.Claim(ctx, RetentionJobKey(repository), windowStart, windowStart); err != nil || !claimed {
		t.Fatalf("claim retention = %v, %v", claimed, err)
	}
	if _, _, next, err = scheduler.RetentionScheduleInfo(ctx, repository, true); err != nil || next == nil || !next.Equal(windowStart.Add(24*time.Hour)) {
		t.Fatalf("schedule info after this window ran = %v, %v", next, err)
	}
	scheduler.now = func() time.Time { return windowStart.Add(3 * time.Hour) }
	if _, _, next, err = scheduler.RetentionScheduleInfo(ctx, foundation.NewID(), true); err != nil || !next.Equal(windowStart.Add(24*time.Hour)) {
		t.Fatalf("schedule info after window = %v, %v", next, err)
	}
	scheduler.now = func() time.Time { return windowStart.Add(time.Minute) }

	// A claimed window is no longer the next run; the next window is.
	if claimed, _, err := store.Claim(ctx, constants.AutomationJobGarbageCollection, windowStart, windowStart); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if claimed, _, err := store.Claim(ctx, constants.AutomationJobGarbageCollection, windowStart, windowStart); err != nil || claimed {
		t.Fatalf("second claim in one window = %v, %v", claimed, err)
	}
	status, err = scheduler.GarbageCollectionStatus(ctx)
	if err != nil || status.NextRunAt == nil || !status.NextRunAt.Equal(windowStart.Add(24*time.Hour)) || status.LastAttempt.Status != constants.AutomationStatusRunning {
		t.Fatalf("collection status = %+v, %v", status, err)
	}
	if err := store.createGarbageCollection(ctx, &GarbageCollectionRun{
		ID: foundation.NewID().String(), Trigger: constants.AutomationTriggerScheduled, ActorID: constants.SystemPrincipalID,
		Status: constants.GarbageCollectionRunning, StartedAt: windowStart,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InterruptRunning(ctx, windowStart.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	state := jobState(t, store, constants.AutomationJobGarbageCollection)
	runs, err := store.GarbageCollections(ctx, 10)
	if err != nil || state.Status != constants.AutomationStatusInterrupted || len(runs) != 1 ||
		runs[0].Status != constants.GarbageCollectionInterrupted || !strings.Contains(runs[0].Message, "stopped") {
		t.Fatalf("interrupted state = %+v, runs = %+v, %v", state, runs, err)
	}

	disabled := NewScheduler(Options{Window: testWindow(), RetentionLimit: 3}, store, &fakeJobs{}, nil, gate)
	if enabled, limit, next, err := disabled.RetentionScheduleInfo(ctx, repository, true); err != nil || enabled || limit != 3 || next != nil || disabled.Enabled() {
		t.Fatalf("disabled schedule info = %v, %d, %v, %v", enabled, limit, next, err)
	}
	if status, err := disabled.GarbageCollectionStatus(ctx); err != nil || status.Enabled || status.NextRunAt != nil {
		t.Fatalf("disabled collection status = %+v, %v", status, err)
	}
}

func TestSchedulerRunStopsWithItsContext(t *testing.T) {
	store, _ := openStore(t)
	gate := maintenance.New()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, &fakeJobs{}, nil, gate).Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not stop")
	}
	// A disabled scheduler returns immediately.
	NewScheduler(Options{Window: testWindow()}, store, &fakeJobs{}, nil, gate).Run(context.Background())
}

// drainingGate never drains in time, as when a long upload is in flight.
type drainingGate struct{ begins int }

func (g *drainingGate) Begin(context.Context) (func(), error) {
	g.begins++
	return nil, context.DeadlineExceeded
}
func (*drainingGate) Enter() (func(), bool) { return func() {}, true }
func (*drainingGate) Active() bool          { return false }

func TestSchedulerBacksOffAfterADrainTimeout(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	gate := &drainingGate{}
	collector := &fakeCollector{}
	scheduler := NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, &fakeJobs{},
		NewGarbageCollector(store, collector, gate, nil), gate)

	scheduler.Tick(ctx, windowStart.Add(time.Minute))
	state := jobState(t, store, constants.AutomationJobGarbageCollection)
	if gate.begins != 1 || state.WindowAt != nil || state.Status != constants.AutomationStatusWaiting ||
		state.Message != "In-flight registry requests did not finish in time; retrying later in this window." {
		t.Fatalf("drain timeout = %+v after %d attempts", state, gate.begins)
	}
	// Traffic is not paused again on every tick while the upload continues.
	for minute := 2; minute <= 10; minute++ {
		scheduler.Tick(ctx, windowStart.Add(time.Duration(minute)*time.Minute))
	}
	if gate.begins != 1 {
		t.Fatalf("collection retried without backoff: %d attempts", gate.begins)
	}
	scheduler.Tick(ctx, windowStart.Add(time.Minute+constants.AutomationDrainRetryDelay))
	if gate.begins != 2 || collector.calls != 0 {
		t.Fatalf("collection did not retry after the delay: %d attempts", gate.begins)
	}
}

func TestCompletedCollectionIsNotReportedAsFailedWhenItsAuditFails(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	gate := maintenance.New()
	collector := &fakeCollector{}
	garbageCollector := NewGarbageCollector(store, collector, gate, &fakeAudit{failOn: constants.AuditGarbageCollectionCompleted})

	run, err := garbageCollector.Run(ctx, constants.AutomationTriggerManual, foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}, 0)
	if !errors.Is(err, ErrCollectionNotRecorded) || run == nil || run.Status != constants.GarbageCollectionCompleted {
		t.Fatalf("unaudited completion = %+v, %v", run, err)
	}
	if last, err := store.LastCompletedGarbageCollection(ctx); err != nil || last == nil || last.ID != run.ID {
		t.Fatalf("completed run not stored: %+v, %v", last, err)
	}

	scheduler := NewScheduler(Options{Window: testWindow(), GCEnabled: true}, store, &fakeJobs{}, garbageCollector, gate)
	deleted := windowStart.Add(time.Hour)
	scheduler.retention.(*fakeJobs).deleted = &deleted
	scheduler.Tick(ctx, windowStart.Add(2*time.Hour-time.Minute))
	if state := jobState(t, store, constants.AutomationJobGarbageCollection); state.Status != constants.AutomationStatusCompleted || collector.calls != 2 {
		t.Fatalf("scheduled unaudited completion = %+v, calls %d", state, collector.calls)
	}
}

type recordedCollection struct {
	trigger, result string
	duration        time.Duration
	reclaimed       int64
	after           int64
}

type fakeCollectionMetrics struct{ events []recordedCollection }

func (m *fakeCollectionMetrics) GarbageCollection(trigger, result string, duration time.Duration, reclaimed, after int64) {
	m.events = append(m.events, recordedCollection{trigger, result, duration, reclaimed, after})
}

func TestGarbageCollectorReportsEveryOutcomeToMetrics(t *testing.T) {
	ctx := context.Background()
	store, _ := openStore(t)
	gate := maintenance.New()
	collector := &fakeCollector{}
	metrics := &fakeCollectionMetrics{}
	actor := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}

	completed := NewGarbageCollector(store, collector, gate, nil)
	completed.SetMetrics(metrics)
	if _, err := completed.Run(ctx, constants.AutomationTriggerManual, actor, 0); err != nil {
		t.Fatal(err)
	}
	collector.err = errors.New("agent unavailable")
	_, _ = completed.Run(ctx, constants.AutomationTriggerScheduled, actor, 0)
	busy := NewGarbageCollector(store, collector, busyGate{}, nil)
	busy.SetMetrics(metrics)
	_, _ = busy.Run(ctx, constants.AutomationTriggerScheduled, actor, time.Second)

	expected := []recordedCollection{
		{constants.AutomationTriggerManual, CollectionCompleted, 90 * time.Second, 1_020_000_000, 1_980_000_000},
		{constants.AutomationTriggerScheduled, CollectionFailed, metrics.events[1].duration, 0, 0},
		{constants.AutomationTriggerScheduled, CollectionBusy, 0, 0, 0},
	}
	if len(metrics.events) != len(expected) {
		t.Fatalf("metrics events = %+v", metrics.events)
	}
	for index, event := range expected {
		if metrics.events[index] != event {
			t.Fatalf("event %d = %+v, expected %+v", index, metrics.events[index], event)
		}
	}
}
