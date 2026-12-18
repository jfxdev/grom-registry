package bunstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
	"github.com/uptrace/bun"
)

type issuanceAuditFunc func(context.Context, foundation.PrincipalRef, string, string, foundation.ID, map[string]any) error

func (f issuanceAuditFunc) Record(ctx context.Context, actor foundation.PrincipalRef, action, kind string, resource foundation.ID, metadata map[string]any) error {
	return f(ctx, actor, action, kind, resource, metadata)
}

func TestLifecycleKeyIssuanceRollsBackWhenAuditFails(t *testing.T) {
	for _, access := range []string{constants.APITokenAccessMetadata, constants.APITokenAccessRegistry} {
		t.Run(access, func(t *testing.T) { testLifecycleKeyIssuanceRollsBackWhenAuditFails(t, access) })
	}
}

func testLifecycleKeyIssuanceRollsBackWhenAuditFails(t *testing.T, access string) {
	forEachIdentityRepositoryDatabase(t, func(t *testing.T, ctx context.Context, db *bun.DB) {
		now := time.Now().UTC()
		account := &identity.ServiceAccount{ID: foundation.NewID(), Name: "Retention agent", Username: "retention-" + foundation.NewID().String(), CreatedAt: now}
		if err := New(db).CreateServiceAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = db.NewDelete().Model((*apiTokenModel)(nil)).Where("principal_id = ?", account.ID.String()).Exec(context.Background())
			_, _ = db.NewDelete().Model((*serviceAccountModel)(nil)).Where("id = ?", account.ID.String()).Exec(context.Background())
		})
		auditErr := errors.New("audit unavailable")
		service := identityapp.New(New(db), time.Hour)
		service.SetLifecycleKeyTransaction(func(ctx context.Context, write func(context.Context, identityapp.LifecycleKeyWriter, identityapp.LifecycleKeyAuditRecorder) error) error {
			return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
				return write(ctx, New(tx), issuanceAuditFunc(func(context.Context, foundation.PrincipalRef, string, string, foundation.ID, map[string]any) error {
					return auditErr
				}))
			})
		})
		options := identityapp.AccessKeyOptions{
			Access: access, LifecycleConfig: true,
			Issuer: foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()},
		}
		if key, err := service.IssueServiceAccountAPIToken(ctx, account.ID, "retention", options); key != nil || !errors.Is(err, identityapp.ErrLifecycleKeyIssuance) {
			t.Fatalf("issuance with a failed audit returned key=%v err=%v", key != nil, err)
		}
		count, err := db.NewSelect().Model((*apiTokenModel)(nil)).Where("principal_id = ?", account.ID.String()).Count(ctx)
		if err != nil || count != 0 {
			t.Fatalf("failed issuance left %d stored keys: %v", count, err)
		}

		service.SetLifecycleKeyTransaction(func(ctx context.Context, write func(context.Context, identityapp.LifecycleKeyWriter, identityapp.LifecycleKeyAuditRecorder) error) error {
			return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
				return write(ctx, New(tx), issuanceAuditFunc(func(context.Context, foundation.PrincipalRef, string, string, foundation.ID, map[string]any) error {
					return nil
				}))
			})
		})
		key, err := service.IssueServiceAccountAPIToken(ctx, account.ID, "retention", options)
		if err != nil || key == nil || !key.Token.LifecycleConfig {
			t.Fatalf("audited issuance failed: %v", err)
		}
		persisted, err := New(db).FindAPITokenByPublicID(ctx, key.Token.PublicID)
		if err != nil || !persisted.LifecycleConfig || persisted.Access != access {
			t.Fatalf("persisted grant = %#v, %v", persisted, err)
		}
		stored, err := New(db).CountActiveServiceAccountAPITokens(ctx, account.ID, time.Now().UTC())
		if err != nil || stored != 1 {
			t.Fatalf("audited issuance stored %d keys: %v", stored, err)
		}
	})
}
