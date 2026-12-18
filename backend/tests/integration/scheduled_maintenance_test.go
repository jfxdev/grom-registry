package integration

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	auditapp "github.com/jfxdev/grom/backend/internal/audit/application"
	auditstore "github.com/jfxdev/grom/backend/internal/audit/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	"github.com/jfxdev/grom/backend/internal/platform/registrymaintenance"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	registrystore "github.com/jfxdev/grom/backend/internal/registry/infrastructure/persistence/bun"
	"github.com/uptrace/bun"
)

// fakeDistribution is an in-memory registry holding single-manifest images.
type fakeDistribution struct {
	mu      sync.Mutex
	tags    map[string]string
	digests map[string]bool
}

func newFakeDistribution(tags map[string]string) *fakeDistribution {
	distribution := &fakeDistribution{tags: map[string]string{}, digests: map[string]bool{}}
	for tag, digest := range tags {
		distribution.tags[tag] = digest
		distribution.digests[digest] = true
	}
	return distribution
}

func (d *fakeDistribution) ListRepositoryTags(context.Context, string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	tags := make([]string, 0, len(d.tags))
	for tag := range d.tags {
		tags = append(tags, tag)
	}
	return tags, nil
}

func (d *fakeDistribution) ResolveManifest(_ context.Context, _ string, reference string) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if digest, ok := d.tags[reference]; ok {
		return digest, true, nil
	}
	return reference, d.digests[reference], nil
}

func (d *fakeDistribution) FetchManifest(ctx context.Context, repository, reference string) (*registryapp.ManifestMetadata, error) {
	digest, _, _ := d.ResolveManifest(ctx, repository, reference)
	return &registryapp.ManifestMetadata{
		Digest: digest, MediaType: "application/vnd.oci.image.manifest.v1+json", ManifestSize: 200,
		ConfigMediaType: "application/vnd.oci.image.config.v1+json",
		Descriptors:     []registrydomain.Descriptor{{Digest: digest, SizeBytes: 200, MediaType: "application/vnd.oci.image.manifest.v1+json", Role: "manifest"}},
	}, nil
}

func (d *fakeDistribution) ListReferrers(context.Context, string, string) ([]registryapp.ManifestDescriptor, error) {
	return nil, nil
}

func (d *fakeDistribution) DeleteManifest(_ context.Context, _ string, digest string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.digests, digest)
	for tag, target := range d.tags {
		if target == digest {
			delete(d.tags, tag)
		}
	}
	return nil
}

func (d *fakeDistribution) liveDigests() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.digests)
}

type countingCollector struct {
	mu    sync.Mutex
	calls int
}

func (c *countingCollector) Collect(context.Context) (registrymaintenance.GarbageCollection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	now := time.Now().UTC()
	return registrymaintenance.GarbageCollection{StartedAt: now, CompletedAt: now.Add(time.Second), BytesBefore: 3_000_000_000, BytesAfter: 1_000_000_000, ReclaimedBytes: 2_000_000_000}, nil
}

func (c *countingCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type scheduledRetentionAdapter struct {
	lifecycle *registryapp.LifecycleService
	slug      string
}

func (a scheduledRetentionAdapter) ScheduledRetentionTargets(ctx context.Context) ([]automation.RetentionTarget, error) {
	repositories, err := a.lifecycle.ListScheduledRetention(ctx)
	if err != nil {
		return nil, err
	}
	targets := make([]automation.RetentionTarget, 0, len(repositories))
	for _, repository := range repositories {
		targets = append(targets, automation.RetentionTarget{RepositoryID: repository.ID, ProjectID: repository.ProjectID})
	}
	return targets, nil
}

func (a scheduledRetentionAdapter) RunScheduledRetention(ctx context.Context, target automation.RetentionTarget, limit int, window time.Time) (automation.RetentionResult, error) {
	outcome, err := a.lifecycle.RunScheduledRetention(ctx, target.RepositoryID, a.slug, limit, window)
	return automation.RetentionResult{Status: outcome.Status, Message: outcome.Message, RunID: outcome.RunID.String(), Retry: outcome.Retry}, err
}

func (a scheduledRetentionAdapter) ExecutionActive(ctx context.Context) (bool, error) {
	return a.lifecycle.ExecutionActive(ctx)
}

func (a scheduledRetentionAdapter) LatestManifestDeletion(ctx context.Context) (*time.Time, error) {
	return a.lifecycle.LatestManifestDeletion(ctx)
}

func TestScheduledMaintenanceSQLite(t *testing.T) {
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "grom.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, 5*time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	runScheduledMaintenanceFlow(t, ctx, db)
	runScheduledPolicyChangeGuard(t, ctx, db)
}

func TestScheduledMaintenancePostgres(t *testing.T) {
	databaseURL := os.Getenv("GROM_TEST_POSTGRES_URL")
	if databaseURL == "" {
		t.Skip("GROM_TEST_POSTGRES_URL is not configured")
	}
	ctx := context.Background()
	setupDB, kind, err := database.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setupDB.Close() })
	// The scheduler lists every opted-in repository and the newest global
	// deletion, so it runs in a private schema rather than shared tables.
	schema := "test_automation_" + strings.ReplaceAll(foundation.NewID().String(), "-", "_")
	if _, err := setupDB.ExecContext(ctx, `CREATE SCHEMA "`+schema+`"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = setupDB.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS "`+schema+`" CASCADE`) })
	scopedURL, err := withSearchPath(databaseURL, schema)
	if err != nil {
		t.Fatal(err)
	}
	db, _, err := database.Open(ctx, scopedURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, 5*time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	runScheduledMaintenanceFlow(t, ctx, db)
	runScheduledPolicyChangeGuard(t, ctx, db)
}

func runScheduledMaintenanceFlow(t *testing.T, ctx context.Context, db *bun.DB) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	projectID, repositoryID := foundation.NewID(), foundation.NewID()
	if _, err := db.ExecContext(ctx, "INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (?, 'homelab', 'Homelab', 'admin', ?)", projectID.String(), now); err != nil {
		t.Fatal(err)
	}
	registryStore := registrystore.New(db)
	if err := registryStore.CreateRepository(ctx, &registrydomain.Repository{
		ID: repositoryID, ProjectID: projectID, Name: "api", Status: constants.RepositoryStatusActive,
		CreationSource: constants.RepositoryCreationManual, Policies: []registrydomain.Policy{}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	audit := auditapp.New(auditstore.New(db))
	repositories := registryapp.NewRepositoryService(registryStore)
	repositories.SetAuditRecorder(audit)
	inventory := registryapp.NewInventoryService(registryStore)
	distribution := newFakeDistribution(map[string]string{
		"v1": "sha256:" + strings.Repeat("1", 64),
		"v2": "sha256:" + strings.Repeat("2", 64),
		"v3": "sha256:" + strings.Repeat("3", 64),
	})
	inventory.SetDistribution(distribution)
	lifecycle := registryapp.NewLifecycleService(registryStore, inventory, distribution, audit, repositories)
	if _, err := inventory.Reconcile(ctx, projectID, "homelab", "api"); err != nil {
		t.Fatal(err)
	}

	keep := 1
	admin := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}
	saved, err := repositories.ReplacePolicies(ctx, projectID, repositoryID, 0, []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true, KeepLast: &keep,
	}}, &registrydomain.RetentionSchedule{Enabled: true, MaxDeletionsPerRun: 1}, admin)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := registryStore.FindRepositoryByID(ctx, repositoryID)
	if err != nil || !reloaded.RetentionSchedule.Enabled || reloaded.RetentionSchedule.MaxDeletionsPerRun != 1 || reloaded.PolicyVersion != saved.PolicyVersion {
		t.Fatalf("persisted schedule = %+v, %v", reloaded, err)
	}
	// Omitting the schedule keeps it, so clients that predate it are safe.
	if saved, err = repositories.ReplacePolicies(ctx, projectID, repositoryID, saved.PolicyVersion, []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true, KeepLast: &keep,
	}}, nil, admin); err != nil || !saved.RetentionSchedule.Enabled {
		t.Fatalf("legacy policy replacement dropped the schedule: %+v, %v", saved, err)
	}

	gate := maintenance.New()
	store := automation.NewStore(db)
	collector := &countingCollector{}
	window := automation.Window{Hour: now.Hour(), Minute: now.Minute(), Duration: time.Hour, Location: time.UTC}
	newScheduler := func() *automation.Scheduler {
		return automation.NewScheduler(automation.Options{Window: window, RetentionEnabled: true, GCEnabled: true, RetentionLimit: 100},
			store, scheduledRetentionAdapter{lifecycle: lifecycle, slug: "homelab"},
			automation.NewGarbageCollector(store, collector, gate, audit), gate)
	}
	scheduler := newScheduler()
	tick := now.Add(time.Minute)

	// A backup holding global maintenance defers both jobs without claiming.
	endBackup, err := gate.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	scheduler.Tick(ctx, tick)
	state, err := store.Job(ctx, automation.RetentionJobKey(repositoryID))
	if err != nil || state == nil || state.Status != constants.AutomationStatusWaiting || state.WindowAt != nil {
		t.Fatalf("retention during backup = %+v, %v", state, err)
	}
	endBackup()

	// Another lifecycle execution holding the repository lock also defers.
	otherRun := foundation.NewID()
	if err := registryStore.AcquireLifecycleLock(ctx, repositoryID, otherRun, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	scheduler.Tick(ctx, tick)
	if state, _ = store.Job(ctx, automation.RetentionJobKey(repositoryID)); state.Status != constants.AutomationStatusWaiting || state.WindowAt != nil {
		t.Fatalf("retention during another run = %+v", state)
	}
	if gcState, _ := store.Job(ctx, constants.AutomationJobGarbageCollection); gcState == nil || gcState.WindowAt != nil || collector.count() != 0 {
		t.Fatalf("garbage collection ran while retention was pending: %+v", gcState)
	}
	if err := registryStore.ReleaseLifecycleLock(ctx, repositoryID, otherRun); err != nil {
		t.Fatal(err)
	}

	// The scheduled run deletes only up to the per-run limit, oldest first,
	// then garbage collection runs once after it in the same window.
	scheduler.Tick(ctx, tick)
	state, _ = store.Job(ctx, automation.RetentionJobKey(repositoryID))
	if state.Status != constants.AutomationStatusCompleted || state.RunID == "" || state.WindowAt == nil || !strings.Contains(state.Message, "1 deferred") {
		t.Fatalf("scheduled retention = %+v", state)
	}
	if distribution.liveDigests() != 2 || collector.count() != 1 {
		t.Fatalf("live digests = %d, collections = %d", distribution.liveDigests(), collector.count())
	}
	run, err := lifecycle.FindRun(ctx, foundation.ID(state.RunID))
	if err != nil || run.Trigger != constants.AutomationTriggerScheduled || run.ActorID != constants.SystemPrincipalID ||
		len(run.Items) != 1 || run.Items[0].Status != constants.LifecycleItemDeleted || !strings.Contains(run.Reason, "Scheduled retention") {
		t.Fatalf("scheduled run = %+v, %v", run, err)
	}
	var systemEvents int
	if err := db.NewRaw("SELECT COUNT(*) FROM audit_events WHERE actor_kind = 'system' AND actor_id = 'grom' AND action IN (?, ?, ?, ?)",
		constants.AuditLifecycleRunStarted, constants.AuditLifecycleItemDeleted, constants.AuditLifecycleRunCompleted,
		constants.AuditGarbageCollectionCompleted).Scan(ctx, &systemEvents); err != nil || systemEvents != 4 {
		t.Fatalf("system audit events = %d, %v", systemEvents, err)
	}

	// Repeated ticks, another process, or a restart never repeat a window.
	scheduler.Tick(ctx, tick.Add(time.Minute))
	newScheduler().Tick(ctx, tick.Add(2*time.Minute))
	if distribution.liveDigests() != 2 || collector.count() != 1 {
		t.Fatalf("a window ran twice: digests %d, collections %d", distribution.liveDigests(), collector.count())
	}
	gcStatus, err := scheduler.GarbageCollectionStatus(ctx)
	if err != nil || gcStatus.LastAttempt == nil || gcStatus.LastAttempt.Status != constants.AutomationStatusCompleted ||
		gcStatus.NextRunAt == nil || !gcStatus.NextRunAt.After(tick) || !strings.Contains(gcStatus.LastAttempt.Message, "2.0 GB") {
		t.Fatalf("garbage collection status = %+v, %v", gcStatus, err)
	}

	// The next window deletes the deferred digest; with a deletion since the
	// last collection, it collects again.
	nextWindow := now.Add(24*time.Hour + time.Minute)
	newScheduler().Tick(ctx, nextWindow)
	if distribution.liveDigests() != 1 || collector.count() != 2 {
		t.Fatalf("second window: digests %d, collections %d", distribution.liveDigests(), collector.count())
	}
	// Nothing is eligible or deleted in the third window, so the collection
	// and its registry pause are skipped.
	newScheduler().Tick(ctx, now.Add(48*time.Hour+time.Minute))
	gcState, _ := store.Job(ctx, constants.AutomationJobGarbageCollection)
	if collector.count() != 2 || gcState.Status != constants.AutomationStatusSkipped {
		t.Fatalf("third window collection = %+v, calls %d", gcState, collector.count())
	}
	if state, _ = store.Job(ctx, automation.RetentionJobKey(repositoryID)); state.Status != constants.AutomationStatusCompleted || state.Message != "No digest was eligible for deletion." {
		t.Fatalf("third window retention = %+v", state)
	}
	runs, err := scheduler.GarbageCollections(ctx, 10)
	if err != nil || len(runs) != 2 || runs[0].Trigger != constants.AutomationTriggerScheduled || runs[0].ReclaimedBytes == nil || runs[0].DurationMs == nil {
		t.Fatalf("garbage collection history = %+v, %v", runs, err)
	}

	// A process that stopped mid-run leaves its job marked interrupted.
	if _, _, err := store.Claim(ctx, constants.AutomationJobGarbageCollection, now.Add(72*time.Hour), now.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.InterruptRunning(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if gcState, _ = store.Job(ctx, constants.AutomationJobGarbageCollection); gcState.Status != constants.AutomationStatusInterrupted {
		t.Fatalf("interrupted job = %+v", gcState)
	}

	// Disabling the schedule removes the repository from later windows.
	if _, err := repositories.ReplacePolicies(ctx, projectID, repositoryID, saved.PolicyVersion, nil, &registrydomain.RetentionSchedule{Enabled: false}, admin); err != nil {
		t.Fatal(err)
	}
	targets, err := lifecycle.ListScheduledRetention(ctx)
	if err != nil || len(targets) != 0 {
		t.Fatalf("disabled schedule still listed: %+v, %v", targets, err)
	}
}

// concurrentPolicyStore changes the policy set, as another process would,
// right when the scheduled run starts evaluating the repository.
type concurrentPolicyStore struct {
	*registrystore.Store
	change func()
}

func (s *concurrentPolicyStore) FindRepository(ctx context.Context, projectID foundation.ID, name string) (*registrydomain.Repository, error) {
	if s.change != nil {
		change := s.change
		s.change = nil
		change()
	}
	return s.Store.FindRepository(ctx, projectID, name)
}

func runScheduledPolicyChangeGuard(t *testing.T, ctx context.Context, db *bun.DB) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	projectID, repositoryID := foundation.NewID(), foundation.NewID()
	if _, err := db.ExecContext(ctx, "INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (?, 'guard', 'Guard', 'admin', ?)", projectID.String(), now); err != nil {
		t.Fatal(err)
	}
	registryStore := registrystore.New(db)
	if err := registryStore.CreateRepository(ctx, &registrydomain.Repository{
		ID: repositoryID, ProjectID: projectID, Name: "web", Status: constants.RepositoryStatusActive,
		CreationSource: constants.RepositoryCreationManual, Policies: []registrydomain.Policy{}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	audit := auditapp.New(auditstore.New(db))
	repositories := registryapp.NewRepositoryService(registryStore)
	inventory := registryapp.NewInventoryService(registryStore)
	distribution := newFakeDistribution(map[string]string{
		"v1": "sha256:" + strings.Repeat("4", 64),
		"v2": "sha256:" + strings.Repeat("5", 64),
	})
	inventory.SetDistribution(distribution)
	keep := 1
	rules := []registrydomain.Policy{{Type: constants.RepositoryPolicyRetention, Enabled: true, KeepLast: &keep}}
	saved, err := repositories.ReplacePolicies(ctx, projectID, repositoryID, 0, rules,
		&registrydomain.RetentionSchedule{Enabled: true, MaxDeletionsPerRun: 10}, foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	guarded := &concurrentPolicyStore{Store: registryStore}
	guarded.change = func() {
		keepTwo := 2
		if _, err := registryStore.ReplaceRepositoryPolicies(ctx, repositoryID, saved.PolicyVersion, []registrydomain.Policy{{
			ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyRetention, Enabled: true,
			KeepLast: &keepTwo, Version: saved.PolicyVersion + 1, CreatedAt: now, UpdatedAt: now,
		}}, nil, time.Now().UTC()); err != nil {
			t.Error(err)
		}
	}
	lifecycle := registryapp.NewLifecycleService(guarded, inventory, distribution, audit, repositories)
	gate := maintenance.New()
	store := automation.NewStore(db)
	window := automation.Window{Hour: now.Hour(), Minute: now.Minute(), Duration: time.Hour, Location: time.UTC}
	scheduler := automation.NewScheduler(automation.Options{Window: window, RetentionEnabled: true},
		store, scheduledRetentionAdapter{lifecycle: lifecycle, slug: "guard"}, nil, gate)

	scheduler.Tick(ctx, now.Add(time.Minute))
	state, err := store.Job(ctx, automation.RetentionJobKey(repositoryID))
	if err != nil || state == nil || state.Status != constants.AutomationStatusWaiting || state.WindowAt != nil ||
		!strings.Contains(state.Message, "changed during evaluation") || distribution.liveDigests() != 2 {
		t.Fatalf("run after a concurrent policy change = %+v, %v (live %d)", state, err, distribution.liveDigests())
	}
	runs, err := lifecycle.ListRuns(ctx, projectID, "web")
	if err != nil || len(runs) != 0 {
		t.Fatalf("a lifecycle run was created for a stale policy: %+v, %v", runs, err)
	}
	// The next tick evaluates the new version, which keeps both digests.
	scheduler.Tick(ctx, now.Add(2*time.Minute))
	if state, _ = store.Job(ctx, automation.RetentionJobKey(repositoryID)); state.Status != constants.AutomationStatusCompleted || distribution.liveDigests() != 2 {
		t.Fatalf("retry with the new version = %+v (live %d)", state, distribution.liveDigests())
	}
}
