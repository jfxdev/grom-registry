package bunstore

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
)

type Repository struct {
	db bun.IDB
}

const disableUserAdvisoryLockKey int64 = 0x47524f4d5f41444d

func New(db bun.IDB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) CountUsers(ctx context.Context) (int, error) {
	return r.db.NewSelect().Model((*userModel)(nil)).Count(ctx)
}

func (r *Repository) CreateUser(ctx context.Context, user *identity.User) error {
	_, err := r.db.NewInsert().Model(fromUser(user)).Exec(ctx)
	return userConflictError(err)
}

func (r *Repository) CreateUserWithPasswordReset(ctx context.Context, user *identity.User, reset *identity.PasswordReset) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(fromUser(user)).Exec(ctx); err != nil {
			return userConflictError(err)
		}
		_, err := tx.NewInsert().Model(&passwordResetModel{
			ID: reset.ID.String(), PublicID: reset.PublicID, UserID: reset.UserID.String(),
			SecretHash: reset.SecretHash, CreatedAt: reset.CreatedAt, ExpiresAt: reset.ExpiresAt, Purpose: string(reset.Purpose),
		}).Exec(ctx)
		return err
	})
}

func userConflictError(err error) error {
	if err == nil {
		return nil
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "users.username") || strings.Contains(message, "users_username") {
		return identity.ErrUsernameAlreadyExists
	}
	if strings.Contains(message, "users.email") || strings.Contains(message, "users_email") {
		return identity.ErrEmailAlreadyExists
	}
	return err
}

func (r *Repository) FindUserByEmail(ctx context.Context, email string) (*identity.User, error) {
	model := new(userModel)
	err := r.db.NewSelect().Model(model).Where("email = ?", email).Where("disabled_at IS NULL").Scan(ctx)
	if err != nil {
		return nil, err
	}
	return toUser(model), nil
}

func (r *Repository) FindUserByUsername(ctx context.Context, username string) (*identity.User, error) {
	model := new(userModel)
	err := r.db.NewSelect().Model(model).Where("username = ?", username).Where("disabled_at IS NULL").Scan(ctx)
	if err != nil {
		return nil, err
	}
	return toUser(model), nil
}

func (r *Repository) FindUserByID(ctx context.Context, id foundation.ID) (*identity.User, error) {
	model := new(userModel)
	err := r.db.NewSelect().Model(model).Where("id = ?", id.String()).Where("disabled_at IS NULL").Scan(ctx)
	if err != nil {
		return nil, err
	}
	return toUser(model), nil
}

func (r *Repository) FindUserByIDIncludingDisabled(ctx context.Context, id foundation.ID) (*identity.User, error) {
	model := new(userModel)
	err := r.db.NewSelect().Model(model).Where("id = ?", id.String()).Scan(ctx)
	if err != nil {
		return nil, err
	}
	return toUser(model), nil
}

func (r *Repository) ListUsers(ctx context.Context) ([]identity.User, error) {
	var models []userModel
	if err := r.db.NewSelect().Model(&models).OrderExpr("created_at ASC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]identity.User, 0, len(models))
	for i := range models {
		result = append(result, *toUser(&models[i]))
	}
	return result, nil
}

func (r *Repository) PromoteUserToSystemAdmin(ctx context.Context, id foundation.ID) error {
	result, err := r.db.NewUpdate().Model((*userModel)(nil)).
		Set("is_system_admin = TRUE").
		Set("is_system_viewer = FALSE").
		Set("system_role_source = ?", constants.GrantSourceManual).
		Where("id = ?", id.String()).
		Where("disabled_at IS NULL").
		Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) PromoteUserToSystemViewer(ctx context.Context, id foundation.ID) error {
	result, err := r.db.NewUpdate().Model((*userModel)(nil)).
		Set("is_system_viewer = TRUE").
		Set("system_role_source = ?", constants.GrantSourceManual).
		Where("id = ?", id.String()).
		Where("disabled_at IS NULL").
		Where("is_system_admin = FALSE").
		Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) DisableUser(ctx context.Context, id foundation.ID) error {
	now := time.Now().UTC()
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if r.db.Dialect().Name() == dialect.PG {
			if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(?)", disableUserAdvisoryLockKey); err != nil {
				return err
			}
		}
		result, err := tx.NewUpdate().Model((*userModel)(nil)).
			Set("disabled_at = ?", now).
			Where("id = ?", id.String()).
			Where("disabled_at IS NULL").
			Where("is_system_admin = FALSE OR (SELECT COUNT(*) FROM users WHERE is_system_admin = TRUE AND disabled_at IS NULL) > 1").
			Exec(ctx)
		if err != nil {
			return err
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.NewDelete().Model((*sessionModel)(nil)).Where("user_id = ?", id.String()).Exec(ctx)
		return err
	})
}

func (r *Repository) ReactivateUser(ctx context.Context, id foundation.ID) error {
	result, err := r.db.NewUpdate().Model((*userModel)(nil)).
		Set("disabled_at = NULL").
		Where("id = ?", id.String()).
		Where("disabled_at IS NOT NULL").
		Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) UpdateUser(ctx context.Context, id foundation.ID, email, username *string) error {
	query := r.db.NewUpdate().Model((*userModel)(nil)).Where("id = ?", id.String())
	if email != nil {
		query = query.Set("email = ?", *email)
	}
	if username != nil {
		query = query.Set("username = ?", *username)
	}
	result, err := query.Exec(ctx)
	if err != nil {
		return userConflictError(err)
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) UpdateUserPassword(ctx context.Context, id foundation.ID, passwordHash string) error {
	result, err := r.db.NewUpdate().Model((*userModel)(nil)).
		Set("password_hash = ?", passwordHash).
		Where("id = ?", id.String()).
		Where("disabled_at IS NULL").
		Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) CreatePasswordReset(ctx context.Context, reset *identity.PasswordReset) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewUpdate().Model((*passwordResetModel)(nil)).
			Set("used_at = ?", reset.CreatedAt).
			Where("user_id = ?", reset.UserID.String()).
			Where("used_at IS NULL").
			Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewInsert().Model(&passwordResetModel{
			ID: reset.ID.String(), PublicID: reset.PublicID, UserID: reset.UserID.String(),
			SecretHash: reset.SecretHash, CreatedAt: reset.CreatedAt, ExpiresAt: reset.ExpiresAt, Purpose: string(reset.Purpose),
		}).Exec(ctx)
		return err
	})
}

func (r *Repository) FindPasswordResetByPublicID(ctx context.Context, publicID string) (*identity.PasswordReset, error) {
	model := new(passwordResetModel)
	if err := r.db.NewSelect().Model(model).Where("public_id = ?", publicID).Scan(ctx); err != nil {
		return nil, err
	}
	return &identity.PasswordReset{
		ID: foundation.ID(model.ID), PublicID: model.PublicID, UserID: foundation.ID(model.UserID),
		SecretHash: model.SecretHash, CreatedAt: model.CreatedAt, ExpiresAt: model.ExpiresAt, UsedAt: model.UsedAt, Purpose: identity.PasswordResetPurpose(model.Purpose),
	}, nil
}

func (r *Repository) ConsumePasswordReset(
	ctx context.Context,
	resetID, userID foundation.ID,
	passwordHash string,
	activateUser bool,
	usedAt time.Time,
) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		result, err := tx.NewUpdate().Model((*passwordResetModel)(nil)).
			Set("used_at = ?", usedAt).
			Where("id = ?", resetID.String()).
			Where("user_id = ?", userID.String()).
			Where("used_at IS NULL").
			Where("expires_at > ?", usedAt).
			Exec(ctx)
		if err != nil {
			return err
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return sql.ErrNoRows
		}
		userUpdate := tx.NewUpdate().Model((*userModel)(nil)).
			Set("password_hash = ?", passwordHash).
			Where("id = ?", userID.String())
		if activateUser {
			userUpdate = userUpdate.Set("disabled_at = NULL")
		} else {
			userUpdate = userUpdate.Where("disabled_at IS NULL")
		}
		result, err = userUpdate.Exec(ctx)
		if err != nil {
			return err
		}
		affected, _ = result.RowsAffected()
		if affected == 0 {
			return sql.ErrNoRows
		}
		_, err = tx.NewDelete().Model((*sessionModel)(nil)).Where("user_id = ?", userID.String()).Exec(ctx)
		return err
	})
}

func (r *Repository) CreateSession(ctx context.Context, session *identity.Session) error {
	model := &sessionModel{
		ID: session.ID.String(), PublicID: session.PublicID, UserID: session.UserID.String(),
		SecretHash: session.SecretHash, CreatedAt: session.CreatedAt, ExpiresAt: session.ExpiresAt,
	}
	_, err := r.db.NewInsert().Model(model).Exec(ctx)
	return err
}

func (r *Repository) FindSessionByPublicID(ctx context.Context, publicID string) (*identity.Session, error) {
	model := new(sessionModel)
	if err := r.db.NewSelect().Model(model).Where("public_id = ?", publicID).Scan(ctx); err != nil {
		return nil, err
	}
	return &identity.Session{
		ID: foundation.ID(model.ID), PublicID: model.PublicID, UserID: foundation.ID(model.UserID),
		SecretHash: model.SecretHash, CreatedAt: model.CreatedAt, ExpiresAt: model.ExpiresAt,
	}, nil
}

func (r *Repository) DeleteSession(ctx context.Context, publicID string) error {
	_, err := r.db.NewDelete().Model((*sessionModel)(nil)).Where("public_id = ?", publicID).Exec(ctx)
	return err
}

func (r *Repository) InvalidateEphemeralCredentials(ctx context.Context) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewDelete().Model((*sessionModel)(nil)).Where("1 = 1").Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.NewDelete().Model((*passwordResetModel)(nil)).Where("1 = 1").Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewDelete().Model((*oidcLoginAttemptModel)(nil)).Where("1 = 1").Exec(ctx)
		return err
	})
}

func (r *Repository) CreateServiceAccount(ctx context.Context, account *identity.ServiceAccount) error {
	model := &serviceAccountModel{
		ID: account.ID.String(), Name: account.Name, Username: account.Username,
		Description: account.Description, CreatedAt: account.CreatedAt,
	}
	_, err := r.db.NewInsert().Model(model).Exec(ctx)
	return err
}

func (r *Repository) ListServiceAccounts(ctx context.Context, includeDisabled bool) ([]identity.ServiceAccount, error) {
	var models []serviceAccountModel
	query := r.db.NewSelect().Model(&models)
	if !includeDisabled {
		query = query.Where("disabled_at IS NULL")
	}
	if err := query.OrderExpr("created_at ASC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]identity.ServiceAccount, 0, len(models))
	for i := range models {
		result = append(result, *toServiceAccount(&models[i]))
	}
	return result, nil
}

func (r *Repository) FindServiceAccountByID(ctx context.Context, id foundation.ID) (*identity.ServiceAccount, error) {
	model := new(serviceAccountModel)
	if err := r.db.NewSelect().Model(model).Where("id = ?", id.String()).Where("disabled_at IS NULL").Scan(ctx); err != nil {
		return nil, err
	}
	return toServiceAccount(model), nil
}

func (r *Repository) FindServiceAccountByUsername(ctx context.Context, username string) (*identity.ServiceAccount, error) {
	model := new(serviceAccountModel)
	if err := r.db.NewSelect().Model(model).Where("username = ?", username).Where("disabled_at IS NULL").Scan(ctx); err != nil {
		return nil, err
	}
	return toServiceAccount(model), nil
}

func (r *Repository) DisableServiceAccount(ctx context.Context, id foundation.ID) error {
	now := time.Now().UTC()
	result, err := r.db.NewUpdate().Model((*serviceAccountModel)(nil)).
		Set("disabled_at = ?", now).Where("id = ?", id.String()).Where("disabled_at IS NULL").Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) CreateServiceAccountAPIToken(
	ctx context.Context,
	token *identity.APIToken,
	now time.Time,
	maxActive int,
) error {
	model := &apiTokenModel{
		ID: token.ID.String(), PublicID: token.PublicID, PrincipalKind: constants.PrincipalServiceAccount,
		PrincipalID: token.ServiceAccountID.String(), Name: token.Name, Access: token.Access, LifecycleConfig: token.LifecycleConfig,
		SecretHash: token.SecretHash, CreatedAt: token.CreatedAt, ExpiresAt: token.ExpiresAt,
	}
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// PostgreSQL serializes creators through a row lock. SQLite does not
		// support SELECT FOR UPDATE, so this harmless write acquires its single
		// writer lock before the count is read.
		if r.db.Dialect().Name() == dialect.PG {
			var id string
			if err := tx.NewSelect().Model((*serviceAccountModel)(nil)).
				Column("id").Where("id = ?", token.ServiceAccountID.String()).
				Where("disabled_at IS NULL").For("UPDATE").Scan(ctx, &id); err != nil {
				return err
			}
		} else {
			result, err := tx.NewUpdate().Model((*serviceAccountModel)(nil)).
				Set("username = username").Where("id = ?", token.ServiceAccountID.String()).
				Where("disabled_at IS NULL").Exec(ctx)
			if err != nil {
				return err
			}
			affected, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if affected == 0 {
				return sql.ErrNoRows
			}
		}
		activeCount, err := tx.NewSelect().Model((*apiTokenModel)(nil)).
			Where("principal_kind = ?", constants.PrincipalServiceAccount).
			Where("principal_id = ?", token.ServiceAccountID.String()).
			Where("revoked_at IS NULL").
			Where("(expires_at IS NULL OR expires_at > ?)", now).
			Count(ctx)
		if err != nil {
			return err
		}
		if activeCount >= maxActive {
			return identity.ErrServiceAccountAccessKeyLimit
		}
		_, err = tx.NewInsert().Model(model).Exec(ctx)
		return err
	})
}

func (r *Repository) CountActiveServiceAccountAPITokens(ctx context.Context, serviceAccountID foundation.ID, now time.Time) (int, error) {
	return r.db.NewSelect().Model((*apiTokenModel)(nil)).
		Where("principal_kind = ?", constants.PrincipalServiceAccount).
		Where("principal_id = ?", serviceAccountID.String()).
		Where("revoked_at IS NULL").
		Where("(expires_at IS NULL OR expires_at > ?)", now).
		Count(ctx)
}

func (r *Repository) CreateViewerAPIToken(ctx context.Context, token *identity.APIToken) error {
	result, err := r.db.NewInsert().Model(&apiTokenModel{
		ID: token.ID.String(), PublicID: token.PublicID, PrincipalKind: constants.PrincipalUser,
		PrincipalID: token.Principal.ID.String(), Name: token.Name, Access: token.Access,
		SecretHash: token.SecretHash, CreatedAt: token.CreatedAt, ExpiresAt: token.ExpiresAt,
	}).On("CONFLICT DO NOTHING").Exec(ctx)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return identity.ErrViewerRegistryTokenAlreadyExists
	}
	return nil
}

func (r *Repository) ListServiceAccountAPITokens(ctx context.Context, serviceAccountID foundation.ID) ([]identity.APIToken, error) {
	var models []apiTokenModel
	if err := r.db.NewSelect().Model(&models).
		Where("principal_kind = ?", constants.PrincipalServiceAccount).
		Where("principal_id = ?", serviceAccountID.String()).
		OrderExpr("created_at DESC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]identity.APIToken, 0, len(models))
	for i := range models {
		result = append(result, *toAPIToken(&models[i]))
	}
	return result, nil
}

func (r *Repository) FindAPITokenByPublicID(ctx context.Context, publicID string) (*identity.APIToken, error) {
	model := new(apiTokenModel)
	err := r.db.NewSelect().Model(model).Where("public_id = ?", publicID).
		Where("revoked_at IS NULL").Scan(ctx)
	if err != nil {
		return nil, err
	}
	return toAPIToken(model), nil
}

func (r *Repository) RevokeServiceAccountAPIToken(ctx context.Context, serviceAccountID, tokenID foundation.ID) error {
	now := time.Now().UTC()
	result, err := r.db.NewUpdate().Model((*apiTokenModel)(nil)).
		Set("revoked_at = ?", now).
		Where("id = ?", tokenID.String()).
		Where("principal_kind = ?", constants.PrincipalServiceAccount).
		Where("principal_id = ?", serviceAccountID.String()).
		Where("revoked_at IS NULL").Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) ListViewerAPITokens(ctx context.Context, userID foundation.ID) ([]identity.ViewerRegistryToken, error) {
	var models []apiTokenModel
	if err := r.db.NewSelect().Model(&models).Where("principal_kind = ?", constants.PrincipalUser).Where("principal_id = ?", userID.String()).Where("revoked_at IS NULL").OrderExpr("created_at DESC").Limit(1).Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]identity.ViewerRegistryToken, 0, len(models))
	for i := range models {
		result = append(result, toViewerRegistryToken(&models[i]))
	}
	return result, nil
}

func (r *Repository) RevokeViewerAPIToken(ctx context.Context, userID, tokenID foundation.ID) error {
	now := time.Now().UTC()
	result, err := r.db.NewUpdate().Model((*apiTokenModel)(nil)).Set("revoked_at = ?", now).Where("id = ?", tokenID.String()).Where("principal_kind = ?", constants.PrincipalUser).Where("principal_id = ?", userID.String()).Where("revoked_at IS NULL").Exec(ctx)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) TouchAPIToken(ctx context.Context, id foundation.ID) error {
	_, err := r.db.NewUpdate().Model((*apiTokenModel)(nil)).
		Set("last_used_at = ?", time.Now().UTC()).Where("id = ?", id.String()).Exec(ctx)
	return err
}

func fromUser(user *identity.User) *userModel {
	return &userModel{
		ID: user.ID.String(), Email: user.Email, Username: user.Username, Password: user.PasswordHash,
		SystemAdmin: user.SystemAdmin, SystemViewer: user.SystemViewer, RoleSource: roleSource(user.SystemRoleSource),
		CreatedAt: user.CreatedAt, DisabledAt: user.DisabledAt,
	}
}

func roleSource(source string) string {
	if source == "" {
		return constants.GrantSourceManual
	}
	return source
}

func toUser(model *userModel) *identity.User {
	return &identity.User{
		ID: foundation.ID(model.ID), Email: model.Email, Username: model.Username, PasswordHash: model.Password,
		SystemAdmin: model.SystemAdmin, SystemViewer: model.SystemViewer, SystemRoleSource: roleSource(model.RoleSource),
		CreatedAt: model.CreatedAt, DisabledAt: model.DisabledAt,
	}
}

func toServiceAccount(model *serviceAccountModel) *identity.ServiceAccount {
	return &identity.ServiceAccount{
		ID: foundation.ID(model.ID), Name: model.Name, Username: model.Username,
		Description: model.Description, CreatedAt: model.CreatedAt, DisabledAt: model.DisabledAt,
	}
}

func toAPIToken(model *apiTokenModel) *identity.APIToken {
	return &identity.APIToken{
		ID: foundation.ID(model.ID), PublicID: model.PublicID, ServiceAccountID: foundation.ID(model.PrincipalID),
		Principal: foundation.PrincipalRef{Kind: model.PrincipalKind, ID: foundation.ID(model.PrincipalID)},
		Name:      model.Name, Access: model.Access, LifecycleConfig: model.LifecycleConfig, SecretHash: model.SecretHash,
		CreatedAt: model.CreatedAt, ExpiresAt: model.ExpiresAt, LastUsedAt: model.LastUsedAt, RevokedAt: model.RevokedAt,
	}
}

func toViewerRegistryToken(model *apiTokenModel) identity.ViewerRegistryToken {
	return identity.ViewerRegistryToken{ID: foundation.ID(model.ID), PublicID: model.PublicID, Name: model.Name, CreatedAt: model.CreatedAt, ExpiresAt: model.ExpiresAt, LastUsedAt: model.LastUsedAt, RevokedAt: model.RevokedAt}
}

var _ identity.Repository = (*Repository)(nil)
