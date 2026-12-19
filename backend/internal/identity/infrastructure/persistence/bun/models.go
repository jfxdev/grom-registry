package bunstore

import (
	"time"

	"github.com/uptrace/bun"
)

type userModel struct {
	bun.BaseModel `bun:"table:users,alias:u"`
	ID            string     `bun:"id,pk"`
	Email         string     `bun:"email,notnull,unique"`
	Username      string     `bun:"username,notnull,unique"`
	Password      string     `bun:"password_hash,notnull"`
	SystemAdmin   bool       `bun:"is_system_admin,notnull"`
	SystemViewer  bool       `bun:"is_system_viewer,notnull"`
	RoleSource    string     `bun:"system_role_source,notnull"`
	CreatedAt     time.Time  `bun:"created_at,notnull"`
	DisabledAt    *time.Time `bun:"disabled_at"`
}

type serviceAccountModel struct {
	bun.BaseModel `bun:"table:service_accounts,alias:sa"`
	ID            string     `bun:"id,pk"`
	Name          string     `bun:"name,notnull"`
	Username      string     `bun:"username,notnull,unique"`
	Description   string     `bun:"description,notnull"`
	CreatedAt     time.Time  `bun:"created_at,notnull"`
	DisabledAt    *time.Time `bun:"disabled_at"`
}

type apiTokenModel struct {
	bun.BaseModel   `bun:"table:api_tokens,alias:t"`
	ID              string     `bun:"id,pk"`
	PublicID        string     `bun:"public_id,notnull,unique"`
	PrincipalKind   string     `bun:"principal_kind,notnull"`
	PrincipalID     string     `bun:"principal_id,notnull"`
	Name            string     `bun:"name,notnull"`
	Access          string     `bun:"access,notnull"`
	LifecycleConfig bool       `bun:"lifecycle_config,notnull"`
	SecretHash      string     `bun:"secret_hash,notnull"`
	CreatedAt       time.Time  `bun:"created_at,notnull"`
	ExpiresAt       *time.Time `bun:"expires_at"`
	LastUsedAt      *time.Time `bun:"last_used_at"`
	RevokedAt       *time.Time `bun:"revoked_at"`
}

type sessionModel struct {
	bun.BaseModel `bun:"table:sessions,alias:s"`
	ID            string    `bun:"id,pk"`
	PublicID      string    `bun:"public_id,notnull,unique"`
	UserID        string    `bun:"user_id,notnull"`
	SecretHash    string    `bun:"secret_hash,notnull"`
	CreatedAt     time.Time `bun:"created_at,notnull"`
	ExpiresAt     time.Time `bun:"expires_at,notnull"`
}

type passwordResetModel struct {
	bun.BaseModel `bun:"table:password_reset_tokens,alias:prt"`
	ID            string     `bun:"id,pk"`
	PublicID      string     `bun:"public_id,notnull,unique"`
	UserID        string     `bun:"user_id,notnull"`
	SecretHash    string     `bun:"secret_hash,notnull"`
	CreatedAt     time.Time  `bun:"created_at,notnull"`
	ExpiresAt     time.Time  `bun:"expires_at,notnull"`
	UsedAt        *time.Time `bun:"used_at"`
	Purpose       string     `bun:"purpose,notnull"`
}

type oidcIdentityModel struct {
	bun.BaseModel `bun:"table:user_oidc_identities,alias:oi"`
	ID            string     `bun:"id,pk"`
	UserID        string     `bun:"user_id,notnull,unique"`
	Issuer        string     `bun:"issuer,notnull"`
	Subject       string     `bun:"subject,notnull"`
	LastGroups    string     `bun:"last_groups,notnull"`
	LinkedAt      time.Time  `bun:"linked_at,notnull"`
	LastLoginAt   *time.Time `bun:"last_login_at"`
}

type oidcLoginAttemptModel struct {
	bun.BaseModel `bun:"table:oidc_login_attempts,alias:oa"`
	ID            string    `bun:"id,pk"`
	StateHash     string    `bun:"state_hash,notnull,unique"`
	BrowserHash   string    `bun:"browser_hash,notnull"`
	NonceHash     string    `bun:"nonce_hash,notnull"`
	CodeVerifier  string    `bun:"code_verifier,notnull"`
	RedirectPath  string    `bun:"redirect_path,notnull"`
	Intent        string    `bun:"intent,notnull"`
	UserID        string    `bun:"user_id,notnull"`
	CreatedAt     time.Time `bun:"created_at,notnull"`
	ExpiresAt     time.Time `bun:"expires_at,notnull"`
}

type oidcGroupMappingModel struct {
	bun.BaseModel `bun:"table:oidc_group_mappings,alias:gm"`
	ID            string    `bun:"id,pk"`
	Group         string    `bun:"group_name,notnull"`
	Target        string    `bun:"target,notnull"`
	ProjectID     string    `bun:"project_id,notnull"`
	ProjectRole   string    `bun:"project_role,notnull"`
	CreatedAt     time.Time `bun:"created_at,notnull"`
}
