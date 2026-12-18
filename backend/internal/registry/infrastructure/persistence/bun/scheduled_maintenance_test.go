package bunstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	"github.com/uptrace/bun"
)

func TestScheduledMaintenanceQueries(t *testing.T) {
	forStorageDatabases(t, func(t *testing.T, db *bun.DB) {
		ctx := context.Background()
		store := New(db)
		now := time.Now().UTC().Truncate(time.Second)
		projectID, repositoryID := seedProjectWithRepository(t, ctx, db, store, now)

		// The schedule is saved with the policy set and read back with it.
		keep := 1
		version, err := store.ReplaceRepositoryPolicies(ctx, repositoryID, 0, []registrydomain.Policy{{
			ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyRetention, Enabled: true,
			KeepLast: &keep, Version: 1, CreatedAt: now, UpdatedAt: now,
		}}, &registrydomain.RetentionSchedule{Enabled: true, MaxDeletionsPerRun: 7}, now)
		if err != nil || version != 1 {
			t.Fatalf("replace policies = %d, %v", version, err)
		}
		repository, err := store.FindRepository(ctx, projectID, "api")
		if err != nil || !repository.RetentionSchedule.Enabled || repository.RetentionSchedule.MaxDeletionsPerRun != 7 {
			t.Fatalf("saved schedule = %+v, %v", repository, err)
		}
		scheduled, err := store.ListScheduledRetentionRepositories(ctx)
		if err != nil || !containsRepository(scheduled, repositoryID) {
			t.Fatalf("scheduled repositories = %+v, %v", scheduled, err)
		}
		for _, item := range scheduled {
			if !item.RetentionSchedule.Enabled {
				t.Fatalf("listed a repository that did not opt in: %+v", item)
			}
		}

		// A held lock is active until it is released or becomes stale.
		runID := foundation.NewID()
		if err := store.AcquireLifecycleLock(ctx, repositoryID, runID, now); err != nil {
			t.Fatal(err)
		}
		if err := store.AcquireLifecycleLock(ctx, repositoryID, foundation.NewID(), now); !errors.Is(err, registrydomain.ErrLifecycleRunActive) {
			t.Fatalf("second lock = %v", err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := store.AcquireLifecycleLock(cancelled, repositoryID, foundation.NewID(), now); err == nil || errors.Is(err, registrydomain.ErrLifecycleRunActive) {
			t.Fatalf("a database failure was reported as contention: %v", err)
		}
		if active, err := store.LifecycleLockActive(ctx, now.Add(-time.Minute)); err != nil || !active {
			t.Fatalf("held lock = %v, %v", active, err)
		}
		if active, err := store.LifecycleLockActive(ctx, now.Add(24*time.Hour)); err != nil || active {
			t.Fatalf("stale lock reported active = %v, %v", active, err)
		}
		if err := store.ReleaseLifecycleLock(ctx, repositoryID, runID); err != nil {
			t.Fatal(err)
		}

		if err := store.UpsertManifestObservation(ctx, repositoryID, registrydomain.ManifestObservation{Digest: "sha256:scheduled", ManifestSize: 10, Tag: "v1"}, now); err != nil {
			t.Fatal(err)
		}
		deletedAt := now.Add(time.Minute)
		if err := store.MarkManifestDeleted(ctx, repositoryID, "sha256:scheduled", deletedAt); err != nil {
			t.Fatal(err)
		}
		latest, err := store.LatestManifestDeletion(ctx)
		if err != nil || latest == nil || latest.Before(deletedAt) {
			t.Fatalf("latest deletion = %v, %v", latest, err)
		}

		// Saving without a schedule keeps it; turning it off removes the
		// repository from the scheduled list.
		if _, err := store.ReplaceRepositoryPolicies(ctx, repositoryID, 1, []registrydomain.Policy{}, nil, now); err != nil {
			t.Fatal(err)
		}
		if repository, err = store.FindRepositoryByID(ctx, repositoryID); err != nil || !repository.RetentionSchedule.Enabled {
			t.Fatalf("schedule after a legacy save = %+v, %v", repository, err)
		}
		if _, err := store.ReplaceRepositoryPolicies(ctx, repositoryID, 2, []registrydomain.Policy{}, &registrydomain.RetentionSchedule{MaxDeletionsPerRun: 7}, now); err != nil {
			t.Fatal(err)
		}
		if scheduled, err = store.ListScheduledRetentionRepositories(ctx); err != nil || containsRepository(scheduled, repositoryID) {
			t.Fatalf("disabled repository still scheduled: %v", err)
		}
	})
}

func containsRepository(repositories []registrydomain.Repository, id foundation.ID) bool {
	for _, repository := range repositories {
		if repository.ID == id {
			return true
		}
	}
	return false
}
