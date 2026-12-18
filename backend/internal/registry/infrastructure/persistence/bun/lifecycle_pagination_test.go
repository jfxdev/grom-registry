package bunstore

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	"github.com/uptrace/bun"
)

func TestRetentionWritesPreserveNonEditedPoliciesAndPreviewChildren(t *testing.T) {
	forStorageDatabases(t, func(t *testing.T, db *bun.DB) {
		ctx := context.Background()
		now := time.Now().UTC()
		store := New(db)
		projectID, repositoryID := seedProjectWithRepository(t, ctx, db, store, now)
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM projects WHERE id = ?", projectID.String()) })
		protected := registrydomain.Policy{ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyTagProtection, Version: 1, CreatedAt: now, UpdatedAt: now}
		oldRule := registrydomain.Policy{ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyRetention, Version: 1, CreatedAt: now, UpdatedAt: now}
		if _, err := store.ReplaceRepositoryPolicies(ctx, repositoryID, 0, []registrydomain.Policy{protected, oldRule}, nil, now); err != nil {
			t.Fatal(err)
		}
		// Capture the repository row before another request commits new policies.
		previous, err := store.FindRepositoryByID(ctx, repositoryID)
		if err != nil || previous.PolicyVersion != 1 {
			t.Fatalf("initial policy version: %#v, %v", previous, err)
		}
		newRule := registrydomain.Policy{ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyRetention, Version: 2, CreatedAt: now, UpdatedAt: now}
		version, err := store.ReplaceRetentionPolicies(ctx, repositoryID, 1, []foundation.ID{oldRule.ID}, []registrydomain.Policy{newRule}, nil, now)
		if err != nil || version != 2 {
			t.Fatalf("replacement version %d, error %v", version, err)
		}
		if _, err := store.ReplaceRetentionPolicies(ctx, repositoryID, 1, []foundation.ID{newRule.ID}, nil, nil, now); !errors.Is(err, registrydomain.ErrPolicyVersionChanged) {
			t.Fatalf("stale replacement error = %v", err)
		}
		if err := store.loadRepositoryPolicies(ctx, previous); err != nil || previous.PolicyVersion != version ||
			!slices.ContainsFunc(previous.Policies, func(policy registrydomain.Policy) bool { return policy.ID == newRule.ID }) {
			t.Fatalf("policy read combined the new rules with an old version: %#v, %v", previous, err)
		}
		saved, err := store.FindRepositoryByID(ctx, repositoryID)
		if err != nil || len(saved.Policies) != 2 ||
			!slices.ContainsFunc(saved.Policies, func(policy registrydomain.Policy) bool { return policy.ID == protected.ID }) ||
			!slices.ContainsFunc(saved.Policies, func(policy registrydomain.Policy) bool { return policy.ID == newRule.ID }) {
			t.Fatalf("unexpected stored policies: %#v, %v", saved, err)
		}
		child := "sha256:child"
		preview := &registrydomain.LifecyclePreview{
			ID: foundation.NewID(), RepositoryID: repositoryID,
			PolicyVersion: version, EvaluatorVersion: constants.LifecycleEvaluatorVersion, Status: constants.LifecyclePreviewReady,
			CreatedBy: foundation.NewID(), CreatedAt: now, ExpiresAt: now.Add(time.Hour), InventoryAt: now,
			PolicySnapshot: "[]",
			Items: []registrydomain.LifecyclePreviewItem{{
				ID: foundation.NewID(), ManifestID: foundation.NewID(), Digest: "sha256:index",
				Decision: constants.LifecycleDecisionEligible, ChildDigests: []string{child}, CreatedAt: now,
			}},
		}
		if err := store.CreateLifecyclePreview(ctx, preview); err != nil {
			t.Fatal(err)
		}
		loaded, err := store.FindLifecyclePreview(ctx, preview.ID)
		if err != nil || len(loaded.Items) != 1 || !slices.Equal(loaded.Items[0].ChildDigests, []string{child}) {
			t.Fatalf("stored child plan = %#v, error %v", loaded, err)
		}
		if _, err := store.ReplaceRepositoryPolicies(ctx, repositoryID, version, nil, nil, now); err != nil {
			t.Fatal(err)
		}
		if err := store.loadRepositoryPolicies(ctx, previous); err != nil || previous.PolicyVersion != version+1 || len(previous.Policies) != 0 {
			t.Fatalf("policy read lost the cleared version: %#v, %v", previous, err)
		}
	})
}

func TestUntaggedGraceRestartsWhenRemovedDigestReappears(t *testing.T) {
	forStorageDatabases(t, func(t *testing.T, db *bun.DB) {
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Second)
		store := New(db)
		projectID, repositoryID := seedProjectWithRepository(t, ctx, db, store, now)
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM projects WHERE id = ?", projectID.String()) })
		created := now.Add(-30 * 24 * time.Hour)
		for _, state := range []string{constants.InventoryStateDeleted, constants.InventoryStateMissing} {
			observation := registrydomain.ManifestObservation{Digest: "sha256:" + state}
			if err := store.UpsertManifestObservation(ctx, repositoryID, observation, created); err != nil {
				t.Fatal(err)
			}
			if state == constants.InventoryStateDeleted {
				if err := store.MarkManifestDeleted(ctx, repositoryID, observation.Digest, now.Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
			} else if err := store.CompleteInventoryReconciliation(ctx, repositoryID, nil, nil, now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertManifestObservation(ctx, repositoryID, observation, now); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertManifestObservation(ctx, repositoryID, observation, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			item, err := store.FindManifestInventory(ctx, repositoryID, observation.Digest)
			if err != nil || item.State != constants.InventoryStateUntagged || item.UntaggedAt == nil || !item.UntaggedAt.Equal(now) {
				t.Fatalf("reappearing %s digest has wrong grace timestamp: %#v, %v", state, item, err)
			}
		}
	})
}

func TestManifestPlatformBulkInsertAndOrderingAcrossDatabases(t *testing.T) {
	ctx := context.Background()
	for _, testCase := range []struct {
		name string
		url  func(*testing.T) string
	}{
		{name: "sqlite", url: func(t *testing.T) string { return "sqlite://" + filepath.Join(t.TempDir(), "platforms.db") }},
		{name: "postgres", url: func(t *testing.T) string {
			url := os.Getenv("GROM_TEST_POSTGRES_URL")
			if url == "" {
				t.Skip("GROM_TEST_POSTGRES_URL is not configured")
			}
			return url
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			db, kind, err := database.Open(ctx, testCase.url(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := database.Migrate(ctx, db, kind, 5*time.Second, slog.Default()); err != nil {
				t.Fatal(err)
			}
			store := New(db)
			projectID, repositoryID := foundation.NewID(), foundation.NewID()
			now := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
			if _, err := db.ExecContext(ctx, "INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (?, ?, ?, ?, ?)", projectID.String(), "platforms-"+projectID.String(), "Platforms", "test", now); err != nil {
				t.Fatal(err)
			}
			if err := store.CreateRepository(ctx, &registrydomain.Repository{ID: repositoryID, ProjectID: projectID, Name: "api", Status: constants.RepositoryStatusActive, CreationSource: constants.RepositoryCreationManual, Profile: constants.RepositoryProfileUnknown, Policies: []registrydomain.Policy{}, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = db.ExecContext(context.Background(), "DELETE FROM registry_manifest_platforms WHERE manifest_id IN (SELECT id FROM registry_manifests WHERE repository_id = ?)", repositoryID.String())
				_, _ = db.ExecContext(context.Background(), "DELETE FROM registry_manifests WHERE repository_id = ?", repositoryID.String())
				_, _ = db.ExecContext(context.Background(), "DELETE FROM registry_repositories WHERE id = ?", repositoryID.String())
				_, _ = db.ExecContext(context.Background(), "DELETE FROM projects WHERE id = ?", projectID.String())
			})
			observation := registrydomain.ManifestObservation{
				Digest: "sha256:index",
				Platforms: []registrydomain.ManifestPlatform{
					{OS: "linux", Architecture: "amd64", Digest: "sha256:two", CompressedSize: 2},
					{OS: "linux", Architecture: "amd64", Digest: "sha256:one", CompressedSize: 1},
				},
			}
			if err := store.UpsertManifestObservation(ctx, repositoryID, observation, now); err != nil {
				t.Fatal(err)
			}
			inventory, err := store.ListManifestInventory(ctx, repositoryID)
			if err != nil {
				t.Fatal(err)
			}
			if len(inventory) != 1 || len(inventory[0].Platforms) != 2 ||
				inventory[0].Platforms[0].Digest != "sha256:one" || inventory[0].Platforms[1].Digest != "sha256:two" {
				t.Fatalf("unexpected platform bulk insert or ordering: %#v", inventory)
			}
		})
	}
}

func TestRegistryHistoryKeysetPages(t *testing.T) {
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://file:registry-page-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	store := New(db)
	repositoryID, projectID := foundation.NewID(), foundation.NewID()
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(ctx, "INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (?, ?, ?, ?, ?)", projectID.String(), "pagination", "Pagination", "test", now); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRepository(ctx, &registrydomain.Repository{ID: repositoryID, ProjectID: projectID, Name: "api", Status: constants.RepositoryStatusActive, CreationSource: constants.RepositoryCreationManual, Profile: constants.RepositoryProfileUnknown, Policies: []registrydomain.Policy{}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for i, digest := range []string{"sha256:one", "sha256:two", "sha256:three"} {
		at := now
		if i == 2 {
			at = now.Add(time.Minute)
		}
		if err := store.UpsertManifestObservation(ctx, repositoryID, registrydomain.ManifestObservation{Digest: digest, MediaType: "application/vnd.oci.image.manifest.v1+json", Tag: "v" + string(rune('1'+i))}, at); err != nil {
			t.Fatal(err)
		}
		deletion := &registrydomain.ArtifactDeletion{ID: foundation.NewID(), RepositoryID: repositoryID, Digest: digest, AffectedTags: []string{"v" + string(rune('1'+i))}, ActorID: foundation.NewID(), Status: constants.ArtifactDeletionCompleted, StartedAt: at}
		if err := store.CreateArtifactDeletion(ctx, deletion); err != nil {
			t.Fatal(err)
		}
		previewID := foundation.NewID()
		if _, err := db.NewInsert().Model(&lifecyclePreviewModel{ID: previewID.String(), RepositoryID: repositoryID.String(), PolicySnapshotJSON: "[]", Status: constants.LifecyclePreviewReady, PolicyVersion: 0, EvaluatorVersion: 1, InventoryAt: at, CreatedBy: foundation.NewID().String(), CreatedAt: at, ExpiresAt: at.Add(time.Hour)}).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := db.NewInsert().Model(&lifecycleRunModel{ID: foundation.NewID().String(), PreviewID: previewID.String(), RepositoryID: repositoryID.String(), ActorID: foundation.NewID().String(), Reason: "test", Trigger: constants.AutomationTriggerManual, Status: constants.LifecycleRunCompleted, StartedAt: at}).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}

	assertKeysetPage(t, func(request foundation.PageRequest) ([]string, string, error) {
		page, err := store.ListManifestInventoryPage(ctx, repositoryID, "", request)
		return manifestIDs(page.Items), page.NextCursor, err
	}, "inventory:"+repositoryID.String())
	assertKeysetPage(t, func(request foundation.PageRequest) ([]string, string, error) {
		page, err := store.ListArtifactDeletionsPage(ctx, repositoryID, request)
		return deletionIDs(page.Items), page.NextCursor, err
	}, "deletions:"+repositoryID.String())
	assertKeysetPage(t, func(request foundation.PageRequest) ([]string, string, error) {
		page, err := store.ListLifecycleRunsPage(ctx, repositoryID, request)
		return lifecycleRunIDs(page.Items), page.NextCursor, err
	}, "runs:"+repositoryID.String())
}

func TestListManifestInventoryPageUsesEmptyTagsArrayForUntaggedManifest(t *testing.T) {
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://file:untagged-inventory-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	store := New(db)
	repositoryID, projectID := foundation.NewID(), foundation.NewID()
	now := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	if _, err := db.ExecContext(ctx, "INSERT INTO projects (id, slug, name, created_by, created_at) VALUES (?, ?, ?, ?, ?)", projectID.String(), "untagged", "Untagged", "test", now); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRepository(ctx, &registrydomain.Repository{ID: repositoryID, ProjectID: projectID, Name: "api", Status: constants.RepositoryStatusActive, CreationSource: constants.RepositoryCreationManual, Profile: constants.RepositoryProfileUnknown, Policies: []registrydomain.Policy{}, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertManifestObservation(ctx, repositoryID, registrydomain.ManifestObservation{Digest: "sha256:untagged", Tag: "latest"}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkManifestDeleted(ctx, repositoryID, "sha256:untagged", now); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListManifestInventoryPage(ctx, repositoryID, "", foundation.PageRequest{Limit: 20, Scope: "inventory:untagged"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Tags == nil || len(page.Items[0].Tags) != 0 {
		t.Fatalf("untagged manifest must expose an empty tags array: %#v", page.Items)
	}
}

func assertKeysetPage(t *testing.T, list func(foundation.PageRequest) ([]string, string, error), scope string) {
	t.Helper()
	expected, _, err := list(foundation.PageRequest{Limit: 10, Scope: scope})
	if err != nil || len(expected) != 3 {
		t.Fatalf("unexpected complete page: ids=%v err=%v", expected, err)
	}
	first, cursor, err := list(foundation.PageRequest{Limit: 2, Scope: scope})
	if err != nil || len(first) != 2 || cursor == "" {
		t.Fatalf("unexpected first page: ids=%v cursor=%q err=%v", first, cursor, err)
	}
	second, next, err := list(foundation.PageRequest{Limit: 2, Scope: scope, Cursor: cursor})
	if err != nil || len(second) != 1 || next != "" {
		t.Fatalf("unexpected second page: ids=%v cursor=%q err=%v", second, next, err)
	}
	seen := make(map[string]bool, len(expected))
	for _, id := range append(first, second...) {
		if seen[id] {
			t.Fatalf("duplicate item %q across pages", id)
		}
		seen[id] = true
	}
	for _, id := range expected {
		if !seen[id] {
			t.Fatalf("missing item %q across pages", id)
		}
	}
	if _, _, err := list(foundation.PageRequest{Limit: 2, Scope: scope, Cursor: "not-a-cursor"}); err == nil {
		t.Fatal("expected invalid cursor rejection")
	}
}

func manifestIDs(items []registrydomain.ManifestInventory) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID.String()
	}
	return ids
}
func deletionIDs(items []registrydomain.ArtifactDeletion) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID.String()
	}
	return ids
}
func lifecycleRunIDs(items []registrydomain.LifecycleRun) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID.String()
	}
	return ids
}
