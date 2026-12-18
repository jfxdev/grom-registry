package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
)

type lifecycleKeyAuditFunc func(context.Context, foundation.PrincipalRef, string, string, foundation.ID, map[string]any) error

func (f lifecycleKeyAuditFunc) Record(ctx context.Context, actor foundation.PrincipalRef, action, kind string, resource foundation.ID, metadata map[string]any) error {
	return f(ctx, actor, action, kind, resource, metadata)
}

func TestLifecycleKeyIssuanceRequiresAuditedTransaction(t *testing.T) {
	for _, access := range []string{constants.APITokenAccessMetadata, constants.APITokenAccessRegistry} {
		t.Run(access, func(t *testing.T) { testLifecycleKeyIssuanceRequiresAuditedTransaction(t, access) })
	}
}

func testLifecycleKeyIssuanceRequiresAuditedTransaction(t *testing.T, access string) {
	ctx := context.Background()
	repo := newFakeRepository()
	service := New(repo, time.Hour)
	account, err := service.CreateServiceAccount(ctx, "MCP agent", "agent", "")
	if err != nil {
		t.Fatal(err)
	}
	issuer := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: foundation.NewID()}
	options := AccessKeyOptions{Access: access, LifecycleConfig: true, Issuer: issuer}
	if key, err := service.IssueServiceAccountAPIToken(ctx, account.ID, "retention", options); key != nil || !errors.Is(err, ErrLifecycleKeyIssuance) {
		t.Fatalf("issuance without audited transaction returned a key or unexpected error: %v", err)
	}
	var audited bool
	service.SetLifecycleKeyTransaction(func(ctx context.Context, write func(context.Context, LifecycleKeyWriter, LifecycleKeyAuditRecorder) error) error {
		return write(ctx, repo, lifecycleKeyAuditFunc(func(_ context.Context, actor foundation.PrincipalRef, action, kind string, id foundation.ID, metadata map[string]any) error {
			tokenID, ok := metadata["tokenId"].(foundation.ID)
			if !ok || repo.saTokens[tokenID] == nil || !repo.saTokens[tokenID].LifecycleConfig ||
				actor != issuer || action != constants.AuditAccessKeyCreated || kind != constants.AuditResourceServiceAccount ||
				id != account.ID || metadata["lifecycleConfig"] != true || metadata["access"] != access ||
				repo.saTokens[tokenID].Access != access {
				t.Fatal("audit event does not identify the stored grant and issuing administrator")
			}
			audited = true
			return nil
		}))
	})
	key, err := service.IssueServiceAccountAPIToken(ctx, account.ID, "retention", options)
	if err != nil || key == nil || !key.Token.LifecycleConfig || key.Token.Access != access || !audited {
		t.Fatalf("audited key creation failed: %v", err)
	}
	service.SetLifecycleKeyTransaction(func(context.Context, func(context.Context, LifecycleKeyWriter, LifecycleKeyAuditRecorder) error) error {
		return identity.ErrServiceAccountAccessKeyLimit
	})
	if key, err := service.IssueServiceAccountAPIToken(ctx, account.ID, "limit", options); key != nil || !errors.Is(err, identity.ErrServiceAccountAccessKeyLimit) {
		t.Fatalf("transaction did not preserve access-key limit error: %v", err)
	}
}
