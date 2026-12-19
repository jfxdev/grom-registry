package bunstore

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
)

func newOIDCTestUser(t *testing.T, ctx context.Context, repository *Repository, admin bool) *identity.User {
	t.Helper()
	suffix := foundation.NewID().String()
	user := &identity.User{
		ID: foundation.NewID(), Email: "oidc-" + suffix + "@example.com", Username: "oidc-" + suffix,
		PasswordHash: "hash", SystemAdmin: admin, CreatedAt: time.Now().UTC(),
	}
	if err := repository.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	// PostgreSQL tests share one database; other tests expect no leftovers.
	t.Cleanup(func() {
		cleanup := context.Background()
		_, _ = repository.db.NewDelete().Model((*oidcIdentityModel)(nil)).Where("user_id = ?", user.ID.String()).Exec(cleanup)
		_, _ = repository.db.NewDelete().Model((*sessionModel)(nil)).Where("user_id = ?", user.ID.String()).Exec(cleanup)
		_, _ = repository.db.NewDelete().Model((*userModel)(nil)).Where("id = ?", user.ID.String()).Exec(cleanup)
	})
	return user
}

func TestOIDCIdentitiesAndAttempts(t *testing.T) {
	forEachIdentityRepositoryDatabase(t, func(t *testing.T, ctx context.Context, db *bun.DB) {
		repository := New(db)
		issuer := "https://id-" + foundation.NewID().String() + ".example"
		first := newOIDCTestUser(t, ctx, repository, false)
		second := newOIDCTestUser(t, ctx, repository, false)
		now := time.Now().UTC().Truncate(time.Second)

		link := &identity.OIDCIdentity{ID: foundation.NewID(), UserID: first.ID, Issuer: issuer, Subject: "subject", LastGroups: []string{"devs"}, LinkedAt: now}
		if err := repository.LinkOIDCIdentity(ctx, link); err != nil {
			t.Fatal(err)
		}
		taken := &identity.OIDCIdentity{ID: foundation.NewID(), UserID: second.ID, Issuer: issuer, Subject: "subject", LinkedAt: now}
		if err := repository.LinkOIDCIdentity(ctx, taken); !errors.Is(err, identity.ErrOIDCIdentityTaken) {
			t.Fatalf("linking a taken subject returned %v", err)
		}
		found, err := repository.FindOIDCIdentity(ctx, issuer, "subject")
		if err != nil || found.UserID != first.ID || !reflect.DeepEqual(found.LastGroups, []string{"devs"}) {
			t.Fatalf("found %#v, %v", found, err)
		}
		if err := repository.RecordOIDCSignIn(ctx, found.ID, []string{"ops", "devs"}, now); err != nil {
			t.Fatal(err)
		}
		// Relinking the same user replaces the previous subject.
		relinked := &identity.OIDCIdentity{ID: foundation.NewID(), UserID: first.ID, Issuer: issuer, Subject: "new-subject", LinkedAt: now}
		if err := repository.LinkOIDCIdentity(ctx, relinked); err != nil {
			t.Fatal(err)
		}
		if _, err := repository.FindOIDCIdentity(ctx, issuer, "subject"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("the replaced subject still resolves: %v", err)
		}
		links, err := repository.ListOIDCIdentities(ctx, issuer)
		if err != nil || len(links) != 1 || links[0].Subject != "new-subject" {
			t.Fatalf("links = %#v, %v", links, err)
		}
		if err := repository.DeleteOIDCIdentity(ctx, first.ID); err != nil {
			t.Fatal(err)
		}
		if err := repository.DeleteOIDCIdentity(ctx, first.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deleting a missing link returned %v", err)
		}

		stateHash := "state-" + foundation.NewID().String()
		attempt := &identity.OIDCLoginAttempt{
			ID: foundation.NewID(), StateHash: stateHash, BrowserHash: "browser", NonceHash: "nonce-digest", CodeVerifier: "verifier",
			RedirectPath: "/projects", Intent: constants.OIDCIntentLogin, CreatedAt: now, ExpiresAt: now.Add(time.Minute),
		}
		if err := repository.CreateOIDCLoginAttempt(ctx, attempt); err != nil {
			t.Fatal(err)
		}
		consumed, err := repository.ConsumeOIDCLoginAttempt(ctx, stateHash, now)
		if err != nil || consumed.CodeVerifier != "verifier" || consumed.Intent != constants.OIDCIntentLogin {
			t.Fatalf("consumed %#v, %v", consumed, err)
		}
		if _, err := repository.ConsumeOIDCLoginAttempt(ctx, stateHash, now); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("an attempt was consumed twice: %v", err)
		}
		expired := *attempt
		expired.ID, expired.StateHash = foundation.NewID(), "expired-"+foundation.NewID().String()
		if err := repository.CreateOIDCLoginAttempt(ctx, &expired); err != nil {
			t.Fatal(err)
		}
		if _, err := repository.ConsumeOIDCLoginAttempt(ctx, expired.StateHash, now.Add(time.Hour)); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("an expired attempt was accepted: %v", err)
		}
	})
}

func TestOIDCGroupMappingsAndGroupSystemRoles(t *testing.T) {
	forEachIdentityRepositoryDatabase(t, func(t *testing.T, ctx context.Context, db *bun.DB) {
		repository := New(db)
		group := "group-" + foundation.NewID().String()
		projectID := foundation.NewID()
		now := time.Now().UTC()
		mappings := []*identity.OIDCGroupMapping{
			{ID: foundation.NewID(), Group: group, Target: constants.OIDCTargetAdministrator, CreatedAt: now},
			{ID: foundation.NewID(), Group: group, Target: constants.OIDCTargetProject, ProjectID: projectID, ProjectRole: constants.RoleWriter, CreatedAt: now},
		}
		for _, mapping := range mappings {
			if err := repository.CreateOIDCGroupMapping(ctx, mapping); err != nil {
				t.Fatal(err)
			}
		}
		duplicate := *mappings[1]
		duplicate.ID, duplicate.ProjectRole = foundation.NewID(), constants.RoleReader
		if err := repository.CreateOIDCGroupMapping(ctx, &duplicate); !errors.Is(err, identity.ErrOIDCGroupMappingExists) {
			t.Fatalf("duplicate mapping returned %v", err)
		}
		if err := repository.DeleteOIDCGroupMappingsForProject(ctx, projectID); err != nil {
			t.Fatal(err)
		}
		deleted, err := repository.DeleteOIDCGroupMapping(ctx, mappings[0].ID)
		if err != nil || deleted.Group != group {
			t.Fatalf("deleted %#v, %v", deleted, err)
		}
		listed, err := repository.ListOIDCGroupMappings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, mapping := range listed {
			if mapping.Group == group {
				t.Fatalf("mapping %s was not deleted", mapping.ID)
			}
		}

		manualAdmin := newOIDCTestUser(t, ctx, repository, true)
		if changed, err := repository.SetGroupSystemRole(ctx, manualAdmin.ID, false, false); err != nil || changed {
			t.Fatalf("a manual administrator was changed: %v %v", changed, err)
		}
		regular := newOIDCTestUser(t, ctx, repository, false)
		if changed, err := repository.SetGroupSystemRole(ctx, regular.ID, true, false); err != nil || !changed {
			t.Fatalf("grant administrator: %v %v", changed, err)
		}
		granted, _ := repository.FindUserByID(ctx, regular.ID)
		if !granted.SystemAdmin || granted.SystemRoleSource != constants.GrantSourceOIDCGroup {
			t.Fatalf("granted user = %#v", granted)
		}
		if changed, err := repository.SetGroupSystemRole(ctx, regular.ID, false, true); err != nil || !changed {
			t.Fatalf("switch to viewer: %v %v", changed, err)
		}
		if changed, err := repository.SetGroupSystemRole(ctx, regular.ID, false, false); err != nil || !changed {
			t.Fatalf("revoke viewer: %v %v", changed, err)
		}
		revoked, _ := repository.FindUserByID(ctx, regular.ID)
		if revoked.SystemAdmin || revoked.SystemViewer || revoked.SystemRoleSource != constants.GrantSourceManual {
			t.Fatalf("revoked user = %#v", revoked)
		}
		// A manual promotion takes the role out of group control.
		if err := repository.PromoteUserToSystemViewer(ctx, regular.ID); err != nil {
			t.Fatal(err)
		}
		if changed, err := repository.SetGroupSystemRole(ctx, regular.ID, true, false); err != nil || changed {
			t.Fatalf("a manual viewer was changed: %v %v", changed, err)
		}

		if db.Dialect().Name() != dialect.SQLite {
			return // The shared PostgreSQL database may hold other administrators.
		}
		groupAdmin := newOIDCTestUser(t, ctx, repository, false)
		if _, err := repository.SetGroupSystemRole(ctx, groupAdmin.ID, true, false); err != nil {
			t.Fatal(err)
		}
		var otherAdmins []userModel
		if err := db.NewSelect().Model(&otherAdmins).Where("is_system_admin = TRUE").Where("id <> ?", groupAdmin.ID.String()).Scan(ctx); err != nil {
			t.Fatal(err)
		}
		for _, other := range otherAdmins {
			if other.DisabledAt == nil {
				if err := repository.DisableUser(ctx, foundation.ID(other.ID)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := repository.SetGroupSystemRole(ctx, groupAdmin.ID, false, false); !errors.Is(err, identity.ErrLastActiveAdministrator) {
			t.Fatalf("the last active administrator was demoted: %v", err)
		}
	})
}
