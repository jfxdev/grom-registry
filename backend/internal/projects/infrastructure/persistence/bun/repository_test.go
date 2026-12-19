package bunstore

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	projectdomain "github.com/jfxdev/grom/backend/internal/projects/domain"
	"github.com/uptrace/bun"
)

func forEachProjectRepositoryDatabase(t *testing.T, run func(*testing.T, context.Context, *bun.DB)) {
	t.Helper()
	ctx := context.Background()
	open := func(t *testing.T, url string) *bun.DB {
		db, kind, err := database.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := database.Migrate(ctx, db, kind, 5*time.Second, slog.Default()); err != nil {
			t.Fatal(err)
		}
		return db
	}
	t.Run("sqlite", func(t *testing.T) {
		run(t, ctx, open(t, "sqlite://"+filepath.Join(t.TempDir(), "projects.db")))
	})
	t.Run("postgres", func(t *testing.T) {
		url := os.Getenv("GROM_TEST_POSTGRES_URL")
		if url == "" {
			t.Skip("GROM_TEST_POSTGRES_URL is not configured")
		}
		run(t, ctx, open(t, url))
	})
}

func TestSyncGroupMembershipsTouchesOnlyGroupGrants(t *testing.T) {
	forEachProjectRepositoryDatabase(t, func(t *testing.T, ctx context.Context, db *bun.DB) {
		repository := New(db)
		owner := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}
		user := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}
		newProject := func(name string) *projectdomain.Project {
			project := &projectdomain.Project{
				ID: foundation.NewID(), Slug: name + "-" + foundation.NewID().String()[:8], Name: name,
				Mode: constants.ProjectModeStandard, CreatedBy: owner.ID, CreatedAt: time.Now().UTC(),
			}
			if err := repository.CreateProject(ctx, project, &projectdomain.Membership{
				ProjectID: project.ID, PrincipalKind: owner.Kind, PrincipalID: owner.ID,
				Role: constants.RoleAdmin, Source: constants.GrantSourceManual, CreatedAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cleanup := context.Background()
				_, _ = db.NewDelete().Model((*membershipModel)(nil)).Where("project_id = ?", project.ID.String()).Exec(cleanup)
				_, _ = db.NewDelete().Model((*projectModel)(nil)).Where("id = ?", project.ID.String()).Exec(cleanup)
			})
			return project
		}
		grouped, manual := newProject("grouped"), newProject("manual")
		if err := repository.UpsertMembership(ctx, &projectdomain.Membership{
			ProjectID: manual.ID, PrincipalKind: user.Kind, PrincipalID: user.ID,
			Role: constants.RoleReader, Source: constants.GrantSourceManual, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}

		result, err := repository.SyncGroupMemberships(ctx, user, []foundation.ProjectRoleGrant{
			{ProjectID: grouped.ID, Role: constants.RoleWriter},
			{ProjectID: manual.ID, Role: constants.RoleAdmin},
			{ProjectID: foundation.NewID(), Role: constants.RoleAdmin},
		})
		if err != nil || len(result.Granted) != 1 || len(result.Changed) != 0 || len(result.Revoked) != 0 {
			t.Fatalf("first sync = %#v, %v", result, err)
		}
		assertProjectMembership(t, ctx, repository, grouped.ID, user, constants.RoleWriter, constants.GrantSourceOIDCGroup)
		assertProjectMembership(t, ctx, repository, manual.ID, user, constants.RoleReader, constants.GrantSourceManual)

		result, err = repository.SyncGroupMemberships(ctx, user, []foundation.ProjectRoleGrant{{ProjectID: grouped.ID, Role: constants.RoleReader}})
		if err != nil || len(result.Changed) != 1 {
			t.Fatalf("role change sync = %#v, %v", result, err)
		}
		assertProjectMembership(t, ctx, repository, grouped.ID, user, constants.RoleReader, constants.GrantSourceOIDCGroup)

		result, err = repository.SyncGroupMemberships(ctx, user, nil)
		if err != nil || len(result.Revoked) != 1 || result.Revoked[0].ProjectID != grouped.ID {
			t.Fatalf("revoking sync = %#v, %v", result, err)
		}
		if _, err := repository.FindMembership(ctx, grouped.ID, user); err == nil {
			t.Fatal("the group membership survived")
		}
		assertProjectMembership(t, ctx, repository, manual.ID, user, constants.RoleReader, constants.GrantSourceManual)

		// Editing a group membership manually takes it out of group control.
		if _, err := repository.SyncGroupMemberships(ctx, user, []foundation.ProjectRoleGrant{{ProjectID: grouped.ID, Role: constants.RoleWriter}}); err != nil {
			t.Fatal(err)
		}
		if err := repository.UpsertMembership(ctx, &projectdomain.Membership{
			ProjectID: grouped.ID, PrincipalKind: user.Kind, PrincipalID: user.ID,
			Role: constants.RoleAdmin, Source: constants.GrantSourceManual, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := repository.SyncGroupMemberships(ctx, user, nil); err != nil {
			t.Fatal(err)
		}
		assertProjectMembership(t, ctx, repository, grouped.ID, user, constants.RoleAdmin, constants.GrantSourceManual)

		found, err := repository.FindProjectByID(ctx, grouped.ID)
		if err != nil || found.Slug != grouped.Slug {
			t.Fatalf("FindProjectByID = %#v, %v", found, err)
		}
	})
}

func assertProjectMembership(t *testing.T, ctx context.Context, repository *Repository, projectID foundation.ID, principal foundation.PrincipalRef, role, source string) {
	t.Helper()
	membership, err := repository.FindMembership(ctx, projectID, principal)
	if err != nil {
		t.Fatal(err)
	}
	if membership.Role != role || membership.Source != source {
		t.Fatalf("membership = %s/%s, want %s/%s", membership.Role, membership.Source, role, source)
	}
}
