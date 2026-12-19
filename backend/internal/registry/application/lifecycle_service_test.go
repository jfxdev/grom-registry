package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

type lifecycleExecutionStore struct {
	registrydomain.Store
	repository       *registrydomain.Repository
	preview          *registrydomain.LifecyclePreview
	inventory        []registrydomain.ManifestInventory
	marked           []string
	completeRunErr   error
	previewStatusErr error
}

func (s *lifecycleExecutionStore) ListLifecycleRunsPage(_ context.Context, _ foundation.ID, _ foundation.PageRequest) (foundation.PageResult[registrydomain.LifecycleRun], error) {
	return foundation.PageResult[registrydomain.LifecycleRun]{Items: []registrydomain.LifecycleRun{{ID: foundation.NewID(), RepositoryID: s.repository.ID}}}, nil
}

func (s *lifecycleExecutionStore) FindRepository(
	context.Context,
	foundation.ID,
	string,
) (*registrydomain.Repository, error) {
	return s.repository, nil
}

func (s *lifecycleExecutionStore) FindRepositoryByID(
	context.Context,
	foundation.ID,
) (*registrydomain.Repository, error) {
	return s.repository, nil
}

func (s *lifecycleExecutionStore) FindLifecyclePreview(
	context.Context,
	foundation.ID,
) (*registrydomain.LifecyclePreview, error) {
	return s.preview, nil
}

func (s *lifecycleExecutionStore) UpsertManifestObservation(
	context.Context,
	foundation.ID,
	registrydomain.ManifestObservation,
	time.Time,
) error {
	return nil
}

func (s *lifecycleExecutionStore) CompleteInventoryReconciliation(
	context.Context,
	foundation.ID,
	[]string,
	[]string,
	time.Time,
) error {
	return nil
}

func (s *lifecycleExecutionStore) ListManifestInventory(
	context.Context,
	foundation.ID,
) ([]registrydomain.ManifestInventory, error) {
	return s.inventory, nil
}

func (s *lifecycleExecutionStore) SaveRepositoryProfile(
	context.Context,
	*registrydomain.Repository,
) error {
	return nil
}

func (s *lifecycleExecutionStore) AcquireLifecycleLock(
	context.Context,
	foundation.ID,
	foundation.ID,
	time.Time,
) error {
	return nil
}

func (s *lifecycleExecutionStore) ReleaseLifecycleLock(
	context.Context,
	foundation.ID,
	foundation.ID,
) error {
	return nil
}

func (s *lifecycleExecutionStore) CreateLifecycleRunFromPreview(
	context.Context,
	*registrydomain.LifecycleRun,
) error {
	return nil
}

func (s *lifecycleExecutionStore) UpdateLifecycleRunItem(
	context.Context,
	*registrydomain.LifecycleRunItem,
) error {
	return nil
}

func (s *lifecycleExecutionStore) CompleteLifecycleRun(
	context.Context,
	foundation.ID,
	string,
	time.Time,
) error {
	return s.completeRunErr
}

func (s *lifecycleExecutionStore) SetLifecyclePreviewStatus(
	context.Context,
	foundation.ID,
	string,
) error {
	return s.previewStatusErr
}

func (s *lifecycleExecutionStore) MarkManifestDeleted(
	_ context.Context,
	_ foundation.ID,
	digest string,
	_ time.Time,
) error {
	s.marked = append(s.marked, digest)
	return nil
}

type lifecycleExecutionDistribution struct {
	manifests     map[string]*ManifestMetadata
	listTagsCalls int
	resolveCalls  int
	referrerCalls int
	deletionCalls int
	beforeDelete  func(context.Context)
}

type rejectingLifecycleAudit struct{}

func (rejectingLifecycleAudit) Record(
	context.Context,
	foundation.PrincipalRef,
	string,
	string,
	foundation.ID,
	map[string]any,
) error {
	return errors.New("audit unavailable")
}

func (d *lifecycleExecutionDistribution) ListRepositoryTags(
	context.Context,
	string,
) ([]string, error) {
	d.listTagsCalls++
	return []string{"release-one", "release-two"}, nil
}

func (d *lifecycleExecutionDistribution) ResolveManifest(
	_ context.Context,
	_, reference string,
) (string, bool, error) {
	d.resolveCalls++
	manifest, exists := d.manifests[reference]
	if !exists {
		return "", false, nil
	}
	return manifest.Digest, true, nil
}

func (d *lifecycleExecutionDistribution) FetchManifest(
	_ context.Context,
	_, reference string,
) (*ManifestMetadata, error) {
	return d.manifests[reference], nil
}

func (d *lifecycleExecutionDistribution) ListReferrers(
	context.Context,
	string,
	string,
) ([]ManifestDescriptor, error) {
	d.referrerCalls++
	return nil, nil
}

func (d *lifecycleExecutionDistribution) DeleteManifest(
	ctx context.Context,
	_ string,
	_ string,
) error {
	if d.beforeDelete != nil {
		d.beforeDelete(ctx)
	}
	d.deletionCalls++
	return nil
}

func TestEvaluateLifecycleProtectsAliasesAndReferrers(t *testing.T) {
	now := time.Date(2026, 7, 27, 12, 0, 0, 0, time.UTC)
	fourteen, one, two := 14, 1, 2
	policies := []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true,
		TagPatterns: []string{"pr-*"}, ExpireAfterDays: &fourteen,
		KeepLast: &one, UntaggedGraceDays: &two,
	}, {
		Type: constants.RepositoryPolicyTagProtection, Enabled: true,
		TagPatterns: []string{"prod"}, PreventDeletion: true, ExcludeFromLifecycle: true,
	}}
	at := func(days int) *time.Time {
		value := now.Add(-time.Duration(days) * 24 * time.Hour)
		return &value
	}
	untagged := now.Add(-3 * 24 * time.Hour)
	inventory := []registrydomain.ManifestInventory{
		{ID: foundation.NewID(), Digest: "sha256:new", Tags: []string{"pr-new"}, State: constants.InventoryStateActive, FirstSeenAt: *at(1), LastPushedAt: at(1)},
		{ID: foundation.NewID(), Digest: "sha256:old", Tags: []string{"pr-old"}, State: constants.InventoryStateActive, FirstSeenAt: *at(30), LastPushedAt: at(30)},
		{ID: foundation.NewID(), Digest: "sha256:protected", Tags: []string{"pr-prod", "prod"}, State: constants.InventoryStateActive, FirstSeenAt: *at(40), LastPushedAt: at(40)},
		{ID: foundation.NewID(), Digest: "sha256:untagged", Tags: []string{}, State: constants.InventoryStateUntagged, FirstSeenAt: *at(10), UntaggedAt: &untagged},
		{ID: foundation.NewID(), Digest: "sha256:subject", Tags: []string{"pr-subject"}, State: constants.InventoryStateActive, FirstSeenAt: *at(50), LastPushedAt: at(50)},
		{ID: foundation.NewID(), Digest: "sha256:sbom", SubjectDigest: "sha256:subject", Tags: []string{}, State: constants.InventoryStateUntagged, FirstSeenAt: *at(10), UntaggedAt: &untagged},
	}

	items, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	decisions := map[string]string{}
	for _, item := range items {
		decisions[item.Digest] = item.Decision
	}
	expected := map[string]string{
		"sha256:new":       constants.LifecycleDecisionRetained,
		"sha256:old":       constants.LifecycleDecisionEligible,
		"sha256:protected": constants.LifecycleDecisionBlocked,
		"sha256:untagged":  constants.LifecycleDecisionEligible,
		"sha256:subject":   constants.LifecycleDecisionBlocked,
		"sha256:sbom":      constants.LifecycleDecisionBlocked,
	}
	for digest, decision := range expected {
		if decisions[digest] != decision {
			t.Fatalf("%s: expected %s, got %s", digest, decision, decisions[digest])
		}
	}
}

func TestEvaluateLifecycleRequiresRetentionPolicy(t *testing.T) {
	if _, err := evaluateLifecycle(nil, nil, time.Now()); err == nil {
		t.Fatal("expected missing retention policy to fail")
	}
}

func TestEvaluateLifecycleHonorsIndependentRetentionCriteria(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	seven, thirty, three, two := 7, 30, 3, 2
	policies := []registrydomain.Policy{
		{
			Type: constants.RepositoryPolicyRetention, Enabled: true, TagPatterns: []string{"dev-*"},
			ExpireAfterDays: &seven, ExpireAfterDaysEnabled: boolPointer(true),
			KeepLast: &three, KeepLastEnabled: boolPointer(false),
			UntaggedGraceDays: &two, UntaggedGraceDaysEnabled: boolPointer(false),
		},
		{
			Type: constants.RepositoryPolicyRetention, Enabled: true, TagPatterns: []string{"prd-*"},
			ExpireAfterDays: &thirty, ExpireAfterDaysEnabled: boolPointer(false),
			KeepLast: &three, KeepLastEnabled: boolPointer(true),
			UntaggedGraceDays: &two, UntaggedGraceDaysEnabled: boolPointer(false),
		},
	}
	at := func(days int) *time.Time {
		value := now.Add(-time.Duration(days) * 24 * time.Hour)
		return &value
	}
	inventory := []registrydomain.ManifestInventory{
		{ID: foundation.NewID(), Digest: "sha256:dev-old", Tags: []string{"dev-old"}, State: constants.InventoryStateActive, FirstSeenAt: *at(8), LastPushedAt: at(8)},
		{ID: foundation.NewID(), Digest: "sha256:dev-new", Tags: []string{"dev-new"}, State: constants.InventoryStateActive, FirstSeenAt: *at(6), LastPushedAt: at(6)},
		{ID: foundation.NewID(), Digest: "sha256:prd-1", Tags: []string{"prd-1"}, State: constants.InventoryStateActive, FirstSeenAt: *at(40), LastPushedAt: at(40)},
		{ID: foundation.NewID(), Digest: "sha256:prd-2", Tags: []string{"prd-2"}, State: constants.InventoryStateActive, FirstSeenAt: *at(30), LastPushedAt: at(30)},
		{ID: foundation.NewID(), Digest: "sha256:prd-3", Tags: []string{"prd-3"}, State: constants.InventoryStateActive, FirstSeenAt: *at(20), LastPushedAt: at(20)},
		{ID: foundation.NewID(), Digest: "sha256:prd-4", Tags: []string{"prd-4"}, State: constants.InventoryStateActive, FirstSeenAt: *at(10), LastPushedAt: at(10)},
	}

	items, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	decisions := make(map[string]string, len(items))
	for _, item := range items {
		decisions[item.Digest] = item.Decision
	}
	expected := map[string]string{
		"sha256:dev-old": constants.LifecycleDecisionEligible,
		"sha256:dev-new": constants.LifecycleDecisionRetained,
		"sha256:prd-1":   constants.LifecycleDecisionEligible,
		"sha256:prd-2":   constants.LifecycleDecisionRetained,
		"sha256:prd-3":   constants.LifecycleDecisionRetained,
		"sha256:prd-4":   constants.LifecycleDecisionRetained,
	}
	for digest, want := range expected {
		if got := decisions[digest]; got != want {
			t.Errorf("%s: want %s, got %s", digest, want, got)
		}
	}
}

func TestEvaluateLifecycleDoesNotSelectTaggedArtifactsForUntaggedOnlyCriterion(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	two := 2
	policies := []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true,
		UntaggedGraceDays: &two, UntaggedGraceDaysEnabled: boolPointer(true),
		ExpireAfterDaysEnabled: boolPointer(false), KeepLastEnabled: boolPointer(false),
	}}
	old := now.Add(-3 * 24 * time.Hour)
	inventory := []registrydomain.ManifestInventory{
		{ID: foundation.NewID(), Digest: "sha256:tagged", Tags: []string{"stable"}, State: constants.InventoryStateActive, FirstSeenAt: old, LastPushedAt: &old},
		{ID: foundation.NewID(), Digest: "sha256:untagged", State: constants.InventoryStateUntagged, FirstSeenAt: old, UntaggedAt: &old},
	}

	items, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	decisions := map[string]string{}
	for _, item := range items {
		decisions[item.Digest] = item.Decision
	}
	if decisions["sha256:tagged"] != constants.LifecycleDecisionRetained {
		t.Fatalf("tagged artifact = %s, want retained", decisions["sha256:tagged"])
	}
	if decisions["sha256:untagged"] != constants.LifecycleDecisionEligible {
		t.Fatalf("untagged artifact = %s, want eligible", decisions["sha256:untagged"])
	}
}

func TestEvaluateLifecycleIgnoresProtectionWithoutTagPatterns(t *testing.T) {
	now := time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC)
	expireAfterDays := 1
	pushedAt := now.Add(-48 * time.Hour)
	policies := []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true,
		TagPatterns: []string{"release-*"}, ExpireAfterDays: &expireAfterDays,
	}, {
		Type: constants.RepositoryPolicyTagProtection, Enabled: true,
		PreventDeletion: true, ExcludeFromLifecycle: true,
	}}
	inventory := []registrydomain.ManifestInventory{{
		ID: foundation.NewID(), Digest: "sha256:release", Tags: []string{"release-old"},
		State: constants.InventoryStateActive, FirstSeenAt: pushedAt, LastPushedAt: &pushedAt,
	}}

	items, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Decision != constants.LifecycleDecisionEligible {
		t.Fatalf("expected empty protection patterns not to block the manifest: %#v", items)
	}
}

func TestLifecycleRetentionPrecedenceAndIndexChildren(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	old, young := now.Add(-10*24*time.Hour), now.Add(-24*time.Hour)
	one, two, five := 1, 2, 5
	policies := []registrydomain.Policy{
		{Type: constants.RepositoryPolicyRetention, Enabled: true, TagPatterns: []string{"dev-*"}, KeepLast: &two, ExpireAfterDays: &five, UntaggedGraceDays: &two},
		{Type: constants.RepositoryPolicyRetention, Enabled: true, TagPatterns: []string{"stable-*"}, KeepLast: &one, UntaggedGraceDays: &five},
		{Type: constants.RepositoryPolicyRetention, Enabled: true, TagPatterns: []string{"feature-*"}, KeepLast: &one, ExpireAfterDays: &five},
		{Type: constants.RepositoryPolicyTagProtection, Enabled: true, TagPatterns: []string{"prod"}, PreventDeletion: true},
	}
	inventory := []registrydomain.ManifestInventory{
		{Digest: "sha256:new", State: constants.InventoryStateActive, Tags: []string{"dev-new", "dev-alias"}, FirstSeenAt: young},
		{Digest: "sha256:c-stable", State: constants.InventoryStateActive, Tags: []string{"dev-old", "stable-1"}, FirstSeenAt: old},
		{Digest: "sha256:b-keep", State: constants.InventoryStateActive, Tags: []string{"dev-keep"}, FirstSeenAt: old},
		{Digest: "sha256:d-old", State: constants.InventoryStateActive, Tags: []string{"dev-stale"}, FirstSeenAt: old},
		{Digest: "sha256:e-protected", State: constants.InventoryStateActive, Tags: []string{"dev-old-2", "prod"}, FirstSeenAt: old},
		{Digest: "sha256:f-old", State: constants.InventoryStateUntagged, FirstSeenAt: old, UntaggedAt: &old},
		{Digest: "sha256:g-inside-grace", State: constants.InventoryStateUntagged, FirstSeenAt: old, UntaggedAt: &young},
		{Digest: "sha256:h-child", State: constants.InventoryStateUntagged, FirstSeenAt: old, UntaggedAt: &old},
		{Digest: "sha256:i-index", State: constants.InventoryStateActive, Tags: []string{"dev-index"}, FirstSeenAt: old,
			Platforms: []registrydomain.ManifestPlatform{{Digest: "sha256:g-inside-grace"}, {Digest: "sha256:h-child"}}},
		{Digest: "sha256:j-missing-referrer", State: constants.InventoryStateMissing, SubjectDigest: "sha256:d-old"},
		{Digest: "sha256:k-feature-newer", State: constants.InventoryStateActive, Tags: []string{"feature-2"}, FirstSeenAt: young},
		{Digest: "sha256:l-feature-young", State: constants.InventoryStateActive, Tags: []string{"feature-1"}, FirstSeenAt: young.Add(-time.Hour)},
	}
	items, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	expect := map[string]string{
		"sha256:new": constants.LifecycleDecisionRetained, "sha256:b-keep": constants.LifecycleDecisionRetained,
		"sha256:c-stable": constants.LifecycleDecisionRetained, "sha256:d-old": constants.LifecycleDecisionEligible,
		"sha256:e-protected": constants.LifecycleDecisionBlocked, "sha256:f-old": constants.LifecycleDecisionEligible,
		"sha256:g-inside-grace": constants.LifecycleDecisionBlocked, "sha256:h-child": constants.LifecycleDecisionBlocked,
		"sha256:i-index":         constants.LifecycleDecisionEligible,
		"sha256:k-feature-newer": constants.LifecycleDecisionRetained, "sha256:l-feature-young": constants.LifecycleDecisionRetained,
	}
	if len(items) != len(expect) {
		t.Fatalf("unexpected decisions: %#v", items)
	}
	for _, item := range items {
		if item.Decision != expect[item.Digest] {
			t.Errorf("%s = %s, want %s (%v)", item.Digest, item.Decision, expect[item.Digest], item.Reasons)
		}
		if item.Digest == "sha256:i-index" && !equalStrings(item.ChildDigests, []string{"sha256:h-child"}) {
			t.Errorf("index child preview = %v", item.ChildDigests)
		}
	}
}

type lifecycleNewAliasDistribution struct {
	lifecycleExecutionDistribution
}

func (d *lifecycleNewAliasDistribution) ListRepositoryTags(ctx context.Context, repository string) ([]string, error) {
	_, err := d.lifecycleExecutionDistribution.ListRepositoryTags(ctx, repository)
	if d.listTagsCalls == 1 {
		return []string{"dev-old"}, err
	}
	return []string{"dev-old", "prod"}, err
}

func TestLifecycleExecutionSkipsNewAliasAndStalePreview(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	one := 1
	repository := &registrydomain.Repository{
		ID: foundation.NewID(), ProjectID: foundation.NewID(), Name: "api", PolicyVersion: 2,
		Policies: []registrydomain.Policy{
			{Type: constants.RepositoryPolicyRetention, Enabled: true, TagPatterns: []string{"dev-*"}, ExpireAfterDays: &one},
			{Type: constants.RepositoryPolicyTagProtection, Enabled: true, TagPatterns: []string{"prod"}, PreventDeletion: true},
		},
	}
	inventory := []registrydomain.ManifestInventory{{
		Digest: "sha256:old", Tags: []string{"dev-old"}, State: constants.InventoryStateActive, FirstSeenAt: old,
	}}
	items, err := evaluateLifecycle(repository.Policies, inventory, now)
	if err != nil || len(items) != 1 || items[0].Decision != constants.LifecycleDecisionEligible {
		t.Fatalf("unexpected preview: %v, %v", items, err)
	}
	store := &lifecycleExecutionStore{
		repository: repository, inventory: inventory,
		preview: &registrydomain.LifecyclePreview{
			ID: foundation.NewID(), RepositoryID: repository.ID, PolicyVersion: 1, EvaluatorVersion: constants.LifecycleEvaluatorVersion,
			Status: constants.LifecyclePreviewReady, ExpiresAt: now.Add(time.Hour), Items: items,
		},
	}
	distribution := &lifecycleNewAliasDistribution{lifecycleExecutionDistribution{manifests: map[string]*ManifestMetadata{
		"dev-old": {Digest: "sha256:old"}, "prod": {Digest: "sha256:old"}, "sha256:old": {Digest: "sha256:old"},
	}}}
	inventoryService := NewInventoryService(store)
	inventoryService.SetDistribution(distribution)
	service := NewLifecycleService(store, inventoryService, distribution, nil, NewRepositoryService(store))
	service.now = func() time.Time { return now }
	actor := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}
	if _, err := service.Execute(context.Background(), repository.ProjectID, "demo", store.preview.ID, "test", actor); err == nil || distribution.listTagsCalls != 0 {
		t.Fatalf("stale policy versions must be rejected before reconciliation: %v", err)
	}
	store.preview.PolicyVersion = repository.PolicyVersion
	run, err := service.Execute(context.Background(), repository.ProjectID, "demo", store.preview.ID, "test", actor)
	if err != nil || len(run.Items) != 1 || run.Items[0].Status != constants.LifecycleItemSkipped || distribution.deletionCalls != 0 {
		t.Fatalf("new protected alias was not safely skipped: %#v, %v", run, err)
	}
}

func TestLifecycleExecutionReconcilesOnceAndRevalidatesEachCandidate(t *testing.T) {
	now := time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC)
	projectID := foundation.NewID()
	repositoryID := foundation.NewID()
	previewID := foundation.NewID()
	expireAfterDays := 1
	policies := []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true,
		TagPatterns: []string{"release-*"}, ExpireAfterDays: &expireAfterDays,
	}}
	inventory := []registrydomain.ManifestInventory{{
		ID: foundation.NewID(), RepositoryID: repositoryID,
		Digest: "sha256:one", Tags: []string{"release-one"},
		State: constants.InventoryStateActive, FirstSeenAt: now.Add(-48 * time.Hour),
	}, {
		ID: foundation.NewID(), RepositoryID: repositoryID,
		Digest: "sha256:two", Tags: []string{"release-two"},
		State: constants.InventoryStateActive, FirstSeenAt: now.Add(-72 * time.Hour),
	}}
	previewItems, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	store := &lifecycleExecutionStore{
		repository: &registrydomain.Repository{
			ID: repositoryID, ProjectID: projectID, Name: "api", Policies: policies,
		},
		preview: &registrydomain.LifecyclePreview{
			ID: previewID, RepositoryID: repositoryID,
			EvaluatorVersion: constants.LifecycleEvaluatorVersion,
			Status:           constants.LifecyclePreviewReady, ExpiresAt: now.Add(time.Hour),
			Items: previewItems,
		},
		inventory: inventory,
	}
	distribution := &lifecycleExecutionDistribution{manifests: map[string]*ManifestMetadata{
		"release-one": {Digest: "sha256:one"},
		"sha256:one":  {Digest: "sha256:one"},
		"release-two": {Digest: "sha256:two"},
		"sha256:two":  {Digest: "sha256:two"},
	}}
	inventoryService := NewInventoryService(store)
	inventoryService.SetDistribution(distribution)
	repositories := NewRepositoryService(store)
	repositories.SetRetentionPolicyTransaction(func(context.Context, func(context.Context, registrydomain.RetentionPolicyWriter, AuditRecorder) error) error {
		t.Error("MCP policy replacement started a transaction during deletion")
		return errors.New("unexpected policy replacement")
	})
	actor := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}
	distribution.beforeDelete = func(ctx context.Context) {
		if _, err := repositories.ReplacePolicies(ctx, projectID, repositoryID, 0, nil, nil, actor); !errors.Is(err, ErrRepositoryPolicyBusy) {
			t.Errorf("web policy replacement during deletion: %v", err)
		}
		if _, err := repositories.ReplaceRetentionRules(ctx, projectID, repositoryID, 0, nil, nil, actor, "key"); !errors.Is(err, ErrRepositoryPolicyBusy) {
			t.Errorf("MCP policy replacement during deletion: %v", err)
		}
	}
	service := NewLifecycleService(store, inventoryService, distribution, nil, repositories)
	service.now = func() time.Time { return now }
	metrics := &recordingMetrics{}
	service.SetMetrics(metrics)

	release, err := repositories.policyGate.acquire(repositoryID, false)
	if err != nil {
		t.Fatal(err)
	}
	_, blocked := service.Execute(context.Background(), projectID, "payments", previewID, "cleanup", actor)
	release()
	if !errors.Is(blocked, ErrRepositoryPolicyBusy) || distribution.deletionCalls != 0 {
		t.Fatalf("lifecycle reached deletion during a policy write: %v", blocked)
	}
	run, err := service.Execute(context.Background(), projectID, "payments", previewID, "cleanup", actor)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != constants.LifecycleRunCompleted || distribution.deletionCalls != 2 ||
		len(store.marked) != 2 {
		t.Fatalf("unexpected lifecycle execution: %#v", run)
	}
	if len(metrics.lifecycle) != 1 || metrics.lifecycle[0] != "manual/completed/2/0/0" {
		t.Fatalf("expected one completed manual run with two deletions in metrics, got %v", metrics.lifecycle)
	}
	if distribution.listTagsCalls != 3 {
		t.Fatalf("expected one reconciliation listing and one live-tag listing per deletion, got %d", distribution.listTagsCalls)
	}
	if distribution.resolveCalls != 10 {
		t.Fatalf("expected reconciliation, candidate revalidation, and immediate pre-delete checks, got %d calls", distribution.resolveCalls)
	}
	if distribution.referrerCalls != 4 {
		t.Fatalf("expected reconciliation and immediate referrer checks, got %d calls", distribution.referrerCalls)
	}

	for _, test := range []struct {
		name             string
		completeRunErr   error
		previewStatusErr error
	}{
		{name: "complete run", completeRunErr: errors.New("complete run")},
		{name: "set preview status", previewStatusErr: errors.New("set preview status")},
	} {
		t.Run("returns completed run when "+test.name+" fails", func(t *testing.T) {
			store.completeRunErr = test.completeRunErr
			store.previewStatusErr = test.previewStatusErr
			expectedErr := test.completeRunErr
			if expectedErr == nil {
				expectedErr = test.previewStatusErr
			}

			failedRun, executeErr := service.Execute(
				context.Background(), projectID, "payments", previewID, "cleanup",
				foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()},
			)

			if !errors.Is(executeErr, expectedErr) {
				t.Fatalf("expected %v, got %v", expectedErr, executeErr)
			}
			if failedRun == nil || failedRun.Status != constants.LifecycleRunCompleted ||
				failedRun.CompletedAt == nil {
				t.Fatalf("expected populated terminal run, got %#v", failedRun)
			}
			store.completeRunErr = nil
			store.previewStatusErr = nil
		})
	}
}

func TestLifecycleExecutionDoesNotReachDistributionWhenStartAuditFails(t *testing.T) {
	now := time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC)
	projectID := foundation.NewID()
	repositoryID := foundation.NewID()
	previewID := foundation.NewID()
	expireAfterDays := 1
	policies := []registrydomain.Policy{{
		Type: constants.RepositoryPolicyRetention, Enabled: true,
		TagPatterns: []string{"release-*"}, ExpireAfterDays: &expireAfterDays,
	}}
	inventory := []registrydomain.ManifestInventory{{
		ID: foundation.NewID(), RepositoryID: repositoryID,
		Digest: "sha256:one", Tags: []string{"release-one"},
		State: constants.InventoryStateActive, FirstSeenAt: now.Add(-48 * time.Hour),
	}}
	previewItems, err := evaluateLifecycle(policies, inventory, now)
	if err != nil {
		t.Fatal(err)
	}
	store := &lifecycleExecutionStore{
		repository: &registrydomain.Repository{
			ID: repositoryID, ProjectID: projectID, Name: "api", Policies: policies,
		},
		preview: &registrydomain.LifecyclePreview{
			ID: previewID, RepositoryID: repositoryID,
			EvaluatorVersion: constants.LifecycleEvaluatorVersion,
			Status:           constants.LifecyclePreviewReady, ExpiresAt: now.Add(time.Hour),
			Items: previewItems,
		},
		inventory: inventory,
	}
	distribution := &lifecycleExecutionDistribution{manifests: map[string]*ManifestMetadata{
		"release-one": {Digest: "sha256:one"},
		"sha256:one":  {Digest: "sha256:one"},
	}}
	inventoryService := NewInventoryService(store)
	inventoryService.SetDistribution(distribution)
	service := NewLifecycleService(store, inventoryService, distribution, rejectingLifecycleAudit{}, NewRepositoryService(store))
	service.now = func() time.Time { return now }

	run, err := service.Execute(
		context.Background(), projectID, "payments", previewID, "cleanup",
		foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()},
	)

	if err == nil {
		t.Fatal("expected audit failure")
	}
	if run != nil || distribution.deletionCalls != 0 {
		t.Fatalf("lifecycle execution reached Distribution despite audit failure: run=%#v deletions=%d", run, distribution.deletionCalls)
	}
}

func TestLifecycleListRunsPageAddsRepositoryName(t *testing.T) {
	repository := &registrydomain.Repository{ID: foundation.NewID(), ProjectID: foundation.NewID(), Name: "api"}
	store := &lifecycleExecutionStore{repository: repository}
	service := NewLifecycleService(store, nil, nil, nil, NewRepositoryService(store))
	page, err := service.ListRunsPage(context.Background(), repository.ProjectID, "api", foundation.PageRequest{Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Repository != "api" {
		t.Fatalf("unexpected page: %#v", page)
	}
}
