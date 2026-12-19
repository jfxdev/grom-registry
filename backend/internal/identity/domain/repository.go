package domain

import (
	"context"
	"time"

	"github.com/jfxdev/grom/backend/internal/foundation"
)

type Repository interface {
	CountUsers(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, user *User) error
	CreateUserWithPasswordReset(ctx context.Context, user *User, reset *PasswordReset) error
	FindUserByEmail(ctx context.Context, email string) (*User, error)
	FindUserByUsername(ctx context.Context, username string) (*User, error)
	FindUserByID(ctx context.Context, id foundation.ID) (*User, error)
	FindUserByIDIncludingDisabled(ctx context.Context, id foundation.ID) (*User, error)
	ListUsers(ctx context.Context) ([]User, error)
	PromoteUserToSystemAdmin(ctx context.Context, id foundation.ID) error
	PromoteUserToSystemViewer(ctx context.Context, id foundation.ID) error
	DisableUser(ctx context.Context, id foundation.ID) error
	ReactivateUser(ctx context.Context, id foundation.ID) error
	UpdateUser(ctx context.Context, id foundation.ID, email, username *string) error
	UpdateUserPassword(ctx context.Context, id foundation.ID, passwordHash string) error

	CreatePasswordReset(ctx context.Context, reset *PasswordReset) error
	FindPasswordResetByPublicID(ctx context.Context, publicID string) (*PasswordReset, error)
	ConsumePasswordReset(ctx context.Context, resetID, userID foundation.ID, passwordHash string, activateUser bool, usedAt time.Time) error

	CreateSession(ctx context.Context, session *Session) error
	FindSessionByPublicID(ctx context.Context, publicID string) (*Session, error)
	DeleteSession(ctx context.Context, publicID string) error
	InvalidateEphemeralCredentials(ctx context.Context) error

	CreateServiceAccount(ctx context.Context, account *ServiceAccount) error
	ListServiceAccounts(ctx context.Context, includeDisabled bool) ([]ServiceAccount, error)
	FindServiceAccountByID(ctx context.Context, id foundation.ID) (*ServiceAccount, error)
	FindServiceAccountByUsername(ctx context.Context, username string) (*ServiceAccount, error)
	DisableServiceAccount(ctx context.Context, id foundation.ID) error

	CreateServiceAccountAPIToken(ctx context.Context, token *APIToken, now time.Time, maxActive int) error
	ListServiceAccountAPITokens(ctx context.Context, serviceAccountID foundation.ID) ([]APIToken, error)
	CountActiveServiceAccountAPITokens(ctx context.Context, serviceAccountID foundation.ID, now time.Time) (int, error)
	FindAPITokenByPublicID(ctx context.Context, publicID string) (*APIToken, error)
	RevokeServiceAccountAPIToken(ctx context.Context, serviceAccountID, tokenID foundation.ID) error
	CreateViewerAPIToken(ctx context.Context, token *APIToken) error
	ListViewerAPITokens(ctx context.Context, userID foundation.ID) ([]ViewerRegistryToken, error)
	RevokeViewerAPIToken(ctx context.Context, userID, tokenID foundation.ID) error
	TouchAPIToken(ctx context.Context, id foundation.ID) error
}

// PagedRepository is intentionally separate from Repository while older
// identity test doubles are migrated. Production persistence implements this
// capability for every administrative list.
type PagedRepository interface {
	ListUsersPage(ctx context.Context, query string, request foundation.PageRequest) (foundation.PageResult[User], error)
	ListServiceAccountsPage(ctx context.Context, query, status string, request foundation.PageRequest) (foundation.PageResult[ServiceAccount], error)
	ListServiceAccountAPITokensPage(ctx context.Context, serviceAccountID foundation.ID, request foundation.PageRequest) (foundation.PageResult[APIToken], error)
}

// OIDCRepository stores OpenID Connect links, authorization attempts, and
// group mappings. It is separate from Repository so older test doubles need
// not implement it.
type OIDCRepository interface {
	CreateOIDCLoginAttempt(ctx context.Context, attempt *OIDCLoginAttempt) error
	// ConsumeOIDCLoginAttempt deletes and returns the attempt with this state
	// hash. Expired attempts are deleted and reported as sql.ErrNoRows.
	ConsumeOIDCLoginAttempt(ctx context.Context, stateHash string, now time.Time) (*OIDCLoginAttempt, error)

	FindOIDCIdentity(ctx context.Context, issuer, subject string) (*OIDCIdentity, error)
	FindOIDCIdentityByUser(ctx context.Context, userID foundation.ID) (*OIDCIdentity, error)
	ListOIDCIdentities(ctx context.Context, issuer string) ([]OIDCIdentity, error)
	// LinkOIDCIdentity replaces any existing link of the same user.
	LinkOIDCIdentity(ctx context.Context, identity *OIDCIdentity) error
	RecordOIDCSignIn(ctx context.Context, id foundation.ID, groups []string, at time.Time) error
	DeleteOIDCIdentity(ctx context.Context, userID foundation.ID) error

	ListOIDCGroupMappings(ctx context.Context) ([]OIDCGroupMapping, error)
	CreateOIDCGroupMapping(ctx context.Context, mapping *OIDCGroupMapping) error
	DeleteOIDCGroupMapping(ctx context.Context, id foundation.ID) (*OIDCGroupMapping, error)
	DeleteOIDCGroupMappingsForProject(ctx context.Context, projectID foundation.ID) error

	// SetGroupSystemRole changes an active user's installation role on behalf
	// of a group sync. It changes nothing when the user holds a manually
	// assigned role, and refuses to remove the last active administrator.
	SetGroupSystemRole(ctx context.Context, userID foundation.ID, admin, viewer bool) (bool, error)
}
