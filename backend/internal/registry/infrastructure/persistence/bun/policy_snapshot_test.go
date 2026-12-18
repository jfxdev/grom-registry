package bunstore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	"github.com/uptrace/bun"
)

// Every policy written at version N carries Version N, so a lookup that mixes
// one version with another version's policies is observable.
func TestRepositoryLookupsReadPoliciesAndVersionFromOneSnapshotUnderConcurrentWrites(t *testing.T) {
	forStorageDatabases(t, func(t *testing.T, db *bun.DB) {
		ctx := context.Background()
		now := time.Now().UTC()
		store := New(db)
		projectID, repositoryID := seedProjectWithRepository(t, ctx, db, store, now)
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM projects WHERE id = ?", projectID.String()) })

		const writes = 60
		done := make(chan struct{})
		writerErr := make(chan error, 1)
		go func() {
			defer close(done)
			for version := 0; version < writes; version++ {
				next := version + 1
				policies := []registrydomain.Policy{
					{ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyTagProtection, Version: next, CreatedAt: now, UpdatedAt: now},
					{ID: foundation.NewID(), RepositoryID: repositoryID, Type: constants.RepositoryPolicyRetention, Version: next, CreatedAt: now, UpdatedAt: now},
				}
				// Clear every third version so the empty-set read path also races.
				if next%3 == 0 {
					policies = nil
				}
				if _, err := store.ReplaceRepositoryPolicies(ctx, repositoryID, version, policies, nil, now); err != nil {
					writerErr <- err
					return
				}
			}
		}()

		check := func(source string, repository *registrydomain.Repository) bool {
			for _, policy := range repository.Policies {
				if policy.Version != repository.PolicyVersion {
					t.Errorf("%s returned policy version %d with repository version %d", source, policy.Version, repository.PolicyVersion)
					return false
				}
			}
			return true
		}
		var wg sync.WaitGroup
		for reader := 0; reader < 3; reader++ {
			wg.Add(1)
			go func(reader int) {
				defer wg.Done()
				for {
					select {
					case <-done:
						return
					default:
					}
					var repository *registrydomain.Repository
					var err error
					source := "FindRepositoryByID"
					switch reader {
					case 0:
						repository, err = store.FindRepositoryByID(ctx, repositoryID)
					case 1:
						source = "FindRepository"
						repository, err = store.FindRepository(ctx, projectID, "api")
					default:
						source = "ListRepositories"
						var repositories []registrydomain.Repository
						repositories, err = store.ListRepositories(ctx, projectID)
						if err == nil && len(repositories) == 1 {
							repository = &repositories[0]
						}
					}
					if err != nil {
						t.Errorf("%s: %v", source, err)
						return
					}
					if repository == nil || !check(source, repository) {
						return
					}
				}
			}(reader)
		}
		wg.Wait()
		select {
		case err := <-writerErr:
			t.Fatal(err)
		default:
		}
		final, err := store.FindRepositoryByID(ctx, repositoryID)
		if err != nil || final.PolicyVersion != writes || len(final.Policies) != 0 {
			t.Fatalf("final repository = %#v, %v", final, err)
		}
	})
}
