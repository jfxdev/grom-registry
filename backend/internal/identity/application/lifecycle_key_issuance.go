package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
)

type LifecycleKeyWriter interface {
	CreateServiceAccountAPIToken(context.Context, *identity.APIToken, time.Time, int) error
}

type LifecycleKeyAuditRecorder interface {
	Record(context.Context, foundation.PrincipalRef, string, string, foundation.ID, map[string]any) error
}

// LifecycleKeyTransaction binds key issuance and its audit to the same
// database transaction before the caller can receive the credential.
type LifecycleKeyTransaction func(context.Context, func(context.Context, LifecycleKeyWriter, LifecycleKeyAuditRecorder) error) error

func (s *Service) SetLifecycleKeyTransaction(transaction LifecycleKeyTransaction) {
	s.lifecycleKeyTransaction = transaction
}

func (s *Service) persistServiceAccountKey(ctx context.Context, token *identity.APIToken, issuer foundation.PrincipalRef) error {
	if !token.LifecycleConfig {
		return s.repository.CreateServiceAccountAPIToken(ctx, token, token.CreatedAt, constants.MaxActiveServiceAccountAccessKeys)
	}
	if s.lifecycleKeyTransaction == nil || issuer.Kind != constants.PrincipalUser || issuer.ID == "" {
		return ErrLifecycleKeyIssuance
	}
	err := s.lifecycleKeyTransaction(ctx, func(ctx context.Context, store LifecycleKeyWriter, audit LifecycleKeyAuditRecorder) error {
		if err := store.CreateServiceAccountAPIToken(ctx, token, token.CreatedAt, constants.MaxActiveServiceAccountAccessKeys); err != nil {
			return err
		}
		if err := audit.Record(ctx, issuer, constants.AuditAccessKeyCreated, constants.AuditResourceServiceAccount,
			token.ServiceAccountID, map[string]any{
				"tokenId": token.ID, "access": token.Access, "expiresAt": token.ExpiresAt,
				"lifecycleConfig": true,
			}); err != nil {
			return fmt.Errorf("%w: record issuance audit: %v", ErrLifecycleKeyIssuance, err)
		}
		return nil
	})
	if err != nil && !errors.Is(err, identity.ErrServiceAccountAccessKeyLimit) &&
		!errors.Is(err, sql.ErrNoRows) && !errors.Is(err, ErrLifecycleKeyIssuance) {
		return fmt.Errorf("%w: %w", ErrLifecycleKeyIssuance, err)
	}
	return err
}
