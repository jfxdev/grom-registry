package application

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	registrystore "github.com/jfxdev/grom/backend/internal/registry/infrastructure/persistence/bun"
	"github.com/uptrace/bun"
)

// scheduledDistribution is an in-memory registry of single-manifest images.
type scheduledDistribution struct {
	mu   sync.Mutex
	tags map[string]string
	live map[string]bool
}

func newScheduledDistribution(tags map[string]string) *scheduledDistribution {
	distribution := &scheduledDistribution{tags: map[string]string{}, live: map[string]bool{}}
	for tag, digest := range tags {
		distribution.tags[tag], distribution.live[digest] = digest, true
	}
	return distribution
}

func (d *scheduledDistribution) ListRepositoryTags(context.Context, string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	tags := make([]string, 0, len(d.tags))
	for tag := range d.tags {
		tags = append(tags, tag)
	}
	return tags, nil
}

func (d *scheduledDistribution) ResolveManifest(_ context.Context, _ string, reference string) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if digest, ok := d.tags[reference]; ok {
		return digest, true, nil
	}
	return reference, d.live[reference], nil
}

func (d *scheduledDistribution) FetchManifest(ctx context.Context, repository, reference string) (*ManifestMetadata, error) {
	digest, _, _ := d.ResolveManifest(ctx, repository, reference)
	return &ManifestMetadata{
		Digest: digest, MediaType: "application/vnd.oci.image.manifest.v1+json", ManifestSize: 200,
		ConfigMediaType: "application/vnd.oci.image.config.v1+json",
		Descriptors:     []registrydomain.Descriptor{{Digest: digest, SizeBytes: 200, MediaType: "application/vnd.oci.image.manifest.v1+json", Role: "manifest"}},
	}, nil
}

func (d *scheduledDistribution) ListReferrers(context.Context, string, string) ([]ManifestDescriptor, error) {
	return nil, nil
}

func (d *scheduledDistribution) DeleteManifest(_ context.Context, _ string, digest string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.live, digest)
	for tag, target := range d.tags {
		if target == digest {
			delete(d.tags, tag)
		}
	}
	return nil
}

func (d *scheduledDistribution) liveCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.live)
}

type scheduledAudit struct {
	mu     sync.Mutex
	events []string
	actors []foundation.PrincipalRef
	meta   []map[string]any
}

func (a *scheduledAudit) Record(_ context.Context, actor foundation.PrincipalRef, action, _ string, _ foundation.ID, metadata map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, action)
	a.actors = append(a.actors, actor)
	a.meta = append(a.meta, metadata)
	return nil
}

// versionBumpingStore saves a new policy version while the scheduled run is
// evaluating, as a concurrent administrator save would.
type versionBumpingStore struct {
	*registrystore.Store
	change func()
}

func (s *versionBumpingStore) FindRepository(ctx context.Context, projectID foundation.ID, name string) (*registrydomain.Repository, error) {
	if change := s.change; change != nil {
		s.change = nil
		change()
	}
	return s.Store.FindRepository(ctx, projectID, name)
}

type scheduledFixture struct {
	db           *bun.DB
	store        *registrystore.Store
	repositories *RepositoryService
	inventory    *InventoryService
	distribution *scheduledDistribution
	audit        *scheduledAudit
	projectID    foundation.ID
	repositoryID foundation.ID
	admin        foundation.PrincipalRef
}

func newScheduledFixture(t *testing.T, digests int) *scheduledFixture {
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
	now := time.Now().UTC()
	fixture := &scheduledFixture{
		db: db, store: registrystore.New(db), audit: &scheduledAudit{},
		projectID: foundation.NewID(), repositoryID: foundation.NewID(),
		admin: foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()},
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (?, 'homelab', 'Homelab', 'admin', ?)", fixture.projectID.String(), now); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.CreateRepository(ctx, &registrydomain.Repository{
		ID: fixture.repositoryID, ProjectID: fixture.projectID, Name: "api", Status: constants.RepositoryStatusActive,
		CreationSource: constants.RepositoryCreationManual, Policies: []registrydomain.Policy{}, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	tags := map[string]string{}
	for index := range digests {
		tags["v"+string(rune('1'+index))] = "sha256:" + strings.Repeat(string(rune('1'+index)), 64)
	}
	fixture.repositories = NewRepositoryService(fixture.store)
	fixture.inventory = NewInventoryService(fixture.store)
	fixture.distribution = newScheduledDistribution(tags)
	fixture.inventory.SetDistribution(fixture.distribution)
	if _, err := fixture.inventory.Reconcile(ctx, fixture.projectID, "homelab", "api"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f *scheduledFixture) lifecycle(store registrydomain.Store) *LifecycleService {
	if store == nil {
		store = f.store
	}
	return NewLifecycleService(store, f.inventory, f.distribution, f.audit, f.repositories)
}

func (f *scheduledFixture) save(t *testing.T, keepLast int, enabled bool, schedule *registrydomain.RetentionSchedule) *registrydomain.Repository {
	t.Helper()
	repository, err := f.store.FindRepositoryByID(context.Background(), f.repositoryID)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := f.repositories.ReplacePolicies(context.Background(), f.projectID, f.repositoryID, repository.PolicyVersion, []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: enabled, KeepLast: &keepLast,
	}}, schedule, f.admin)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestScheduledRetentionDeletesOldestEligibleDigestsUpToTheLimit(t *testing.T) {
	ctx := context.Background()
	fixture := newScheduledFixture(t, 3)
	fixture.save(t, 1, true, &registrydomain.RetentionSchedule{Enabled: true, MaxDeletionsPerRun: 5})
	lifecycle := fixture.lifecycle(nil)
	window := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)

	scheduled, err := lifecycle.ListScheduledRetention(ctx)
	if err != nil || len(scheduled) != 1 || scheduled[0].ID != fixture.repositoryID {
		t.Fatalf("scheduled repositories = %+v, %v", scheduled, err)
	}
	if deleted, err := lifecycle.LatestManifestDeletion(ctx); err != nil || deleted != nil {
		t.Fatalf("latest deletion before any run = %v, %v", deleted, err)
	}

	// The installation cap of 1 is lower than the repository's 5.
	outcome, err := lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 1, window)
	if err != nil || outcome.Status != constants.LifecycleRunCompleted || outcome.Deleted != 1 || outcome.Deferred != 1 ||
		outcome.Message != "1 deleted, 0 skipped, 0 failed, 1 deferred to a later window." || outcome.Retry {
		t.Fatalf("scheduled outcome = %+v, %v", outcome, err)
	}
	if fixture.distribution.liveCount() != 2 {
		t.Fatalf("live digests = %d", fixture.distribution.liveCount())
	}
	run, err := lifecycle.FindRun(ctx, outcome.RunID)
	if err != nil || run.Trigger != constants.AutomationTriggerScheduled || run.ActorID != constants.SystemPrincipalID ||
		!strings.Contains(run.Reason, "2026-12-18T03:00:00Z") {
		t.Fatalf("scheduled run = %+v, %v", run, err)
	}
	fixture.audit.mu.Lock()
	started := -1
	for index, event := range fixture.audit.events {
		if event == constants.AuditLifecycleRunStarted {
			started = index
		}
	}
	if started < 0 || fixture.audit.actors[started].Kind != constants.SystemPrincipalKind ||
		fixture.audit.meta[started]["trigger"] != constants.AutomationTriggerScheduled || fixture.audit.meta[started]["deferred"] != 1 {
		t.Fatalf("scheduled audit = %v", fixture.audit.meta)
	}
	fixture.audit.mu.Unlock()
	if deleted, err := lifecycle.LatestManifestDeletion(ctx); err != nil || deleted == nil {
		t.Fatalf("latest deletion after a run = %v, %v", deleted, err)
	}
	if active, err := lifecycle.ExecutionActive(ctx); err != nil || active {
		t.Fatalf("lock left after the run: %v, %v", active, err)
	}

	// The next window deletes the deferred digest, then nothing is eligible.
	if outcome, err = lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, window.Add(24*time.Hour)); err != nil || outcome.Deleted != 1 || outcome.Deferred != 0 {
		t.Fatalf("second window = %+v, %v", outcome, err)
	}
	if outcome, err = lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, window.Add(48*time.Hour)); err != nil ||
		outcome.Status != constants.AutomationStatusCompleted || outcome.Message != "No digest was eligible for deletion." {
		t.Fatalf("third window = %+v, %v", outcome, err)
	}
}

func TestScheduledRetentionSkipsRepositoriesThatCannotRun(t *testing.T) {
	ctx := context.Background()
	fixture := newScheduledFixture(t, 2)
	lifecycle := fixture.lifecycle(nil)
	window := time.Now().UTC()

	outcome, err := lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, window)
	if err != nil || outcome.Status != constants.AutomationStatusSkipped || !strings.Contains(outcome.Message, "disabled") {
		t.Fatalf("opted-out repository = %+v, %v", outcome, err)
	}
	fixture.save(t, 1, false, &registrydomain.RetentionSchedule{Enabled: true})
	outcome, err = lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, window)
	if err != nil || outcome.Status != constants.AutomationStatusSkipped || !strings.Contains(outcome.Message, "no enabled retention rule") {
		t.Fatalf("repository without an enabled rule = %+v, %v", outcome, err)
	}

	// Another execution holding the repository lock makes the run wait.
	fixture.save(t, 1, true, nil)
	other := foundation.NewID()
	if err := fixture.store.AcquireLifecycleLock(ctx, fixture.repositoryID, other, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if active, err := lifecycle.ExecutionActive(ctx); err != nil || !active {
		t.Fatalf("held lock not reported: %v, %v", active, err)
	}
	outcome, err = lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, window)
	if err != nil || outcome.Status != constants.AutomationStatusWaiting || !outcome.Retry || fixture.distribution.liveCount() != 2 {
		t.Fatalf("run during another execution = %+v, %v", outcome, err)
	}
	if err := fixture.store.ReleaseLifecycleLock(ctx, fixture.repositoryID, other); err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.RunScheduledRetention(ctx, foundation.NewID(), "homelab", 100, window); err == nil {
		t.Fatal("missing repository did not fail")
	}
}

func TestScheduledRetentionRetriesWhenPoliciesChangeDuringEvaluation(t *testing.T) {
	ctx := context.Background()
	fixture := newScheduledFixture(t, 2)
	saved := fixture.save(t, 1, true, &registrydomain.RetentionSchedule{Enabled: true, MaxDeletionsPerRun: 10})
	guarded := &versionBumpingStore{Store: fixture.store}
	guarded.change = func() {
		keepTwo := 2
		now := time.Now().UTC()
		if _, err := fixture.store.ReplaceRepositoryPolicies(ctx, fixture.repositoryID, saved.PolicyVersion, []registrydomain.Policy{{
			ID: foundation.NewID(), RepositoryID: fixture.repositoryID, Type: constants.RepositoryPolicyRetention, Enabled: true,
			KeepLast: &keepTwo, Version: saved.PolicyVersion + 1, CreatedAt: now, UpdatedAt: now,
		}}, nil, now); err != nil {
			t.Error(err)
		}
	}
	lifecycle := fixture.lifecycle(guarded)
	outcome, err := lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, time.Now().UTC())
	if err != nil || !outcome.Retry || !strings.Contains(outcome.Message, "changed during evaluation") || fixture.distribution.liveCount() != 2 {
		t.Fatalf("run after a concurrent policy change = %+v, %v", outcome, err)
	}
	runs, err := lifecycle.ListRuns(ctx, fixture.projectID, "api")
	if err != nil || len(runs) != 0 {
		t.Fatalf("a run was recorded for a stale policy: %+v, %v", runs, err)
	}
	// The retry evaluates the new version, which keeps both digests.
	outcome, err = lifecycle.RunScheduledRetention(ctx, fixture.repositoryID, "homelab", 100, time.Now().UTC())
	if err != nil || outcome.Retry || outcome.Status != constants.AutomationStatusCompleted || fixture.distribution.liveCount() != 2 {
		t.Fatalf("retry with the new version = %+v, %v", outcome, err)
	}
}
