package bunstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
)

func (r *Repository) CreateOIDCLoginAttempt(ctx context.Context, attempt *identity.OIDCLoginAttempt) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// Abandoned attempts are removed opportunistically; they are useless
		// once expired and are never restored from a backup.
		if _, err := tx.NewDelete().Model((*oidcLoginAttemptModel)(nil)).
			Where("expires_at <= ?", attempt.CreatedAt).Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewInsert().Model(&oidcLoginAttemptModel{
			ID: attempt.ID.String(), StateHash: attempt.StateHash, BrowserHash: attempt.BrowserHash,
			NonceHash: attempt.NonceHash, CodeVerifier: attempt.CodeVerifier, RedirectPath: attempt.RedirectPath,
			Intent: attempt.Intent, UserID: attempt.UserID.String(),
			CreatedAt: attempt.CreatedAt, ExpiresAt: attempt.ExpiresAt,
		}).Exec(ctx)
		return err
	})
}

func (r *Repository) ConsumeOIDCLoginAttempt(ctx context.Context, stateHash string, now time.Time) (*identity.OIDCLoginAttempt, error) {
	var attempt *identity.OIDCLoginAttempt
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		model := new(oidcLoginAttemptModel)
		if err := tx.NewSelect().Model(model).Where("state_hash = ?", stateHash).Scan(ctx); err != nil {
			return err
		}
		result, err := tx.NewDelete().Model((*oidcLoginAttemptModel)(nil)).Where("id = ?", model.ID).Exec(ctx)
		if err != nil {
			return err
		}
		if affected, _ := result.RowsAffected(); affected == 0 {
			return sql.ErrNoRows
		}
		if !now.Before(model.ExpiresAt) {
			return nil
		}
		attempt = &identity.OIDCLoginAttempt{
			ID: foundation.ID(model.ID), StateHash: model.StateHash, BrowserHash: model.BrowserHash,
			NonceHash: model.NonceHash, CodeVerifier: model.CodeVerifier, RedirectPath: model.RedirectPath,
			Intent: model.Intent, UserID: foundation.ID(model.UserID),
			CreatedAt: model.CreatedAt, ExpiresAt: model.ExpiresAt,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if attempt == nil {
		return nil, sql.ErrNoRows
	}
	return attempt, nil
}

func (r *Repository) FindOIDCIdentity(ctx context.Context, issuer, subject string) (*identity.OIDCIdentity, error) {
	model := new(oidcIdentityModel)
	if err := r.db.NewSelect().Model(model).Where("issuer = ?", issuer).Where("subject = ?", subject).Scan(ctx); err != nil {
		return nil, err
	}
	return toOIDCIdentity(model), nil
}

func (r *Repository) FindOIDCIdentityByUser(ctx context.Context, userID foundation.ID) (*identity.OIDCIdentity, error) {
	model := new(oidcIdentityModel)
	if err := r.db.NewSelect().Model(model).Where("user_id = ?", userID.String()).Scan(ctx); err != nil {
		return nil, err
	}
	return toOIDCIdentity(model), nil
}

func (r *Repository) ListOIDCIdentities(ctx context.Context, issuer string) ([]identity.OIDCIdentity, error) {
	var models []oidcIdentityModel
	if err := r.db.NewSelect().Model(&models).Where("issuer = ?", issuer).OrderExpr("linked_at ASC, id ASC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]identity.OIDCIdentity, 0, len(models))
	for i := range models {
		result = append(result, *toOIDCIdentity(&models[i]))
	}
	return result, nil
}

func (r *Repository) LinkOIDCIdentity(ctx context.Context, link *identity.OIDCIdentity) error {
	groups, err := encodeGroups(link.LastGroups)
	if err != nil {
		return err
	}
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		taken, err := tx.NewSelect().Model((*oidcIdentityModel)(nil)).
			Where("issuer = ?", link.Issuer).Where("subject = ?", link.Subject).
			Where("user_id <> ?", link.UserID.String()).Exists(ctx)
		if err != nil {
			return err
		}
		if taken {
			return identity.ErrOIDCIdentityTaken
		}
		if _, err := tx.NewDelete().Model((*oidcIdentityModel)(nil)).Where("user_id = ?", link.UserID.String()).Exec(ctx); err != nil {
			return err
		}
		_, err = tx.NewInsert().Model(&oidcIdentityModel{
			ID: link.ID.String(), UserID: link.UserID.String(), Issuer: link.Issuer, Subject: link.Subject,
			LastGroups: groups, LinkedAt: link.LinkedAt, LastLoginAt: link.LastLoginAt,
		}).Exec(ctx)
		if isUniqueViolation(err) {
			return identity.ErrOIDCIdentityTaken
		}
		return err
	})
}

func (r *Repository) RecordOIDCSignIn(ctx context.Context, id foundation.ID, groups []string, at time.Time) error {
	encoded, err := encodeGroups(groups)
	if err != nil {
		return err
	}
	result, err := r.db.NewUpdate().Model((*oidcIdentityModel)(nil)).
		Set("last_groups = ?", encoded).
		Set("last_login_at = ?", at).
		Where("id = ?", id.String()).Exec(ctx)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) DeleteOIDCIdentity(ctx context.Context, userID foundation.ID) error {
	result, err := r.db.NewDelete().Model((*oidcIdentityModel)(nil)).Where("user_id = ?", userID.String()).Exec(ctx)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// oidcGroupMappingAdvisoryLockKey serializes group-mapping inserts ("GROM_MAP").
const oidcGroupMappingAdvisoryLockKey int64 = 0x47524f4d5f4d4150

func (r *Repository) ListOIDCGroupMappings(ctx context.Context) ([]identity.OIDCGroupMapping, error) {
	var models []oidcGroupMappingModel
	if err := r.db.NewSelect().Model(&models).OrderExpr("group_name ASC, created_at ASC, id ASC").
		Limit(constants.MaxOIDCGroupMappings).Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]identity.OIDCGroupMapping, 0, len(models))
	for i := range models {
		result = append(result, toOIDCGroupMapping(&models[i]))
	}
	return result, nil
}

func (r *Repository) CreateOIDCGroupMapping(ctx context.Context, mapping *identity.OIDCGroupMapping) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if r.db.Dialect().Name() == dialect.PG {
			// Serialize writers so two inserts cannot both pass the capacity
			// check. SQLite already serializes write transactions.
			if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(?)", oidcGroupMappingAdvisoryLockKey); err != nil {
				return err
			}
		}
		count, err := tx.NewSelect().Model((*oidcGroupMappingModel)(nil)).Count(ctx)
		if err != nil {
			return err
		}
		if count >= constants.MaxOIDCGroupMappings {
			return identity.ErrOIDCGroupMappingLimit
		}
		exists, err := tx.NewSelect().Model((*oidcGroupMappingModel)(nil)).
			Where("group_name = ?", mapping.Group).Where("target = ?", mapping.Target).
			Where("project_id = ?", mapping.ProjectID.String()).Exists(ctx)
		if err != nil {
			return err
		}
		if exists {
			return identity.ErrOIDCGroupMappingExists
		}
		_, err = tx.NewInsert().Model(&oidcGroupMappingModel{
			ID: mapping.ID.String(), Group: mapping.Group, Target: mapping.Target,
			ProjectID: mapping.ProjectID.String(), ProjectRole: mapping.ProjectRole, CreatedAt: mapping.CreatedAt,
		}).Exec(ctx)
		if isUniqueViolation(err) {
			return identity.ErrOIDCGroupMappingExists
		}
		return err
	})
}

func (r *Repository) DeleteOIDCGroupMapping(ctx context.Context, id foundation.ID) (*identity.OIDCGroupMapping, error) {
	var deleted *identity.OIDCGroupMapping
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		model := new(oidcGroupMappingModel)
		if err := tx.NewSelect().Model(model).Where("id = ?", id.String()).Scan(ctx); err != nil {
			return err
		}
		if _, err := tx.NewDelete().Model((*oidcGroupMappingModel)(nil)).Where("id = ?", id.String()).Exec(ctx); err != nil {
			return err
		}
		mapping := toOIDCGroupMapping(model)
		deleted = &mapping
		return nil
	})
	return deleted, err
}

func (r *Repository) DeleteOIDCGroupMappingsForProject(ctx context.Context, projectID foundation.ID) error {
	_, err := r.db.NewDelete().Model((*oidcGroupMappingModel)(nil)).
		Where("target = ?", constants.OIDCTargetProject).
		Where("project_id = ?", projectID.String()).Exec(ctx)
	return err
}

func (r *Repository) SetGroupSystemRole(ctx context.Context, userID foundation.ID, admin, viewer bool) (bool, error) {
	if admin && viewer {
		return false, errors.New("administrators cannot also be viewers")
	}
	changed := false
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		changed = false
		if r.db.Dialect().Name() == dialect.PG {
			// Shares the DisableUser lock so the last-administrator check
			// cannot race with a concurrent disable or demotion.
			if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(?)", disableUserAdvisoryLockKey); err != nil {
				return err
			}
		}
		current := new(userModel)
		if err := tx.NewSelect().Model(current).Where("id = ?", userID.String()).Where("disabled_at IS NULL").Scan(ctx); err != nil {
			return err
		}
		if (current.SystemAdmin || current.SystemViewer) && roleSource(current.RoleSource) == constants.GrantSourceManual {
			return nil
		}
		if current.SystemAdmin == admin && current.SystemViewer == viewer {
			return nil
		}
		if current.SystemAdmin && !admin {
			others, err := tx.NewSelect().Model((*userModel)(nil)).
				Where("is_system_admin = TRUE").Where("disabled_at IS NULL").
				Where("id <> ?", userID.String()).Count(ctx)
			if err != nil {
				return err
			}
			if others == 0 {
				return identity.ErrLastActiveAdministrator
			}
		}
		source := constants.GrantSourceManual
		if admin || viewer {
			source = constants.GrantSourceOIDCGroup
		}
		result, err := tx.NewUpdate().Model((*userModel)(nil)).
			Set("is_system_admin = ?", admin).
			Set("is_system_viewer = ?", viewer).
			Set("system_role_source = ?", source).
			Where("id = ?", userID.String()).
			Where("disabled_at IS NULL").
			Where("system_role_source = ? OR (is_system_admin = FALSE AND is_system_viewer = FALSE)", constants.GrantSourceOIDCGroup).
			Exec(ctx)
		if err != nil {
			return err
		}
		affected, _ := result.RowsAffected()
		changed = affected > 0
		return nil
	})
	return changed, err
}

func toOIDCIdentity(model *oidcIdentityModel) *identity.OIDCIdentity {
	var groups []string
	if err := json.Unmarshal([]byte(model.LastGroups), &groups); err != nil {
		groups = nil
	}
	return &identity.OIDCIdentity{
		ID: foundation.ID(model.ID), UserID: foundation.ID(model.UserID), Issuer: model.Issuer,
		Subject: model.Subject, LastGroups: groups, LinkedAt: model.LinkedAt, LastLoginAt: model.LastLoginAt,
	}
}

func toOIDCGroupMapping(model *oidcGroupMappingModel) identity.OIDCGroupMapping {
	return identity.OIDCGroupMapping{
		ID: foundation.ID(model.ID), Group: model.Group, Target: model.Target,
		ProjectID: foundation.ID(model.ProjectID), ProjectRole: model.ProjectRole, CreatedAt: model.CreatedAt,
	}
}

func encodeGroups(groups []string) (string, error) {
	if groups == nil {
		groups = []string{}
	}
	encoded, err := json.Marshal(groups)
	return string(encoded), err
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unique") || strings.Contains(message, "duplicate key")
}

var _ identity.OIDCRepository = (*Repository)(nil)
