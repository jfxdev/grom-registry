package domain

import (
	"errors"
	"time"

	"github.com/jfxdev/grom/backend/internal/foundation"
)

var (
	ErrViewerRegistryTokenAlreadyExists = errors.New("an active viewer registry token already exists")
	ErrServiceAccountAccessKeyLimit     = errors.New("a service account can have at most three active access keys")
	ErrUsernameAlreadyExists            = errors.New("username is already in use")
	ErrEmailAlreadyExists               = errors.New("email is already in use")
	ErrOIDCIdentityTaken                = errors.New("the provider account is linked to another user")
	ErrOIDCGroupMappingExists           = errors.New("the group already has a mapping for this target")
	ErrOIDCGroupMappingLimit            = errors.New("the group mapping limit has been reached")
	ErrLastActiveAdministrator          = errors.New("the last active administrator cannot lose the administrator role")
)

type User struct {
	ID           foundation.ID `json:"id"`
	Email        string        `json:"email"`
	Username     string        `json:"username"`
	PasswordHash string        `json:"-"`
	SystemAdmin  bool          `json:"systemAdmin"`
	SystemViewer bool          `json:"systemViewer"`
	// SystemRoleSource records whether an installation role was set manually
	// or by an OpenID Connect group mapping; group syncs never change a
	// manually assigned role.
	SystemRoleSource string     `json:"-"`
	CreatedAt        time.Time  `json:"createdAt"`
	DisabledAt       *time.Time `json:"disabledAt,omitempty"`
}

// HasPassword reports whether the user can sign in with a web password.
// Accounts created by OpenID Connect have none until a reset sets one.
func (u User) HasPassword() bool {
	return u.PasswordHash != ""
}

type ServiceAccount struct {
	ID          foundation.ID `json:"id"`
	Name        string        `json:"name"`
	Username    string        `json:"username"`
	Description string        `json:"description"`
	CreatedAt   time.Time     `json:"createdAt"`
	DisabledAt  *time.Time    `json:"disabledAt,omitempty"`
}

type APIToken struct {
	ID               foundation.ID           `json:"id"`
	PublicID         string                  `json:"publicId"`
	ServiceAccountID foundation.ID           `json:"serviceAccountId"`
	Principal        foundation.PrincipalRef `json:"-"`
	Name             string                  `json:"name"`
	Access           string                  `json:"access"`
	LifecycleConfig  bool                    `json:"lifecycleConfig,omitempty"`
	SecretHash       string                  `json:"-"`
	CreatedAt        time.Time               `json:"createdAt"`
	ExpiresAt        *time.Time              `json:"expiresAt,omitempty"`
	LastUsedAt       *time.Time              `json:"lastUsedAt,omitempty"`
	RevokedAt        *time.Time              `json:"revokedAt,omitempty"`
}

// ViewerRegistryToken is an access key owned by an installation viewer. It can
// only be exchanged for pull access and is deliberately separate from service
// account credentials in the management API.
type ViewerRegistryToken struct {
	ID         foundation.ID `json:"id"`
	PublicID   string        `json:"publicId"`
	Name       string        `json:"name"`
	CreatedAt  time.Time     `json:"createdAt"`
	ExpiresAt  *time.Time    `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time    `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time    `json:"revokedAt,omitempty"`
}

type Session struct {
	ID         foundation.ID `json:"id"`
	PublicID   string
	UserID     foundation.ID
	SecretHash string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

type PasswordReset struct {
	ID         foundation.ID
	PublicID   string
	UserID     foundation.ID
	SecretHash string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsedAt     *time.Time
	Purpose    PasswordResetPurpose
}

type PasswordResetPurpose string

const (
	PasswordResetPurposeRegistration  PasswordResetPurpose = "registration"
	PasswordResetPurposePasswordReset PasswordResetPurpose = "password_reset"
)

// OIDCIdentity links one user to one subject of the configured OpenID
// Connect issuer. LastGroups keeps the groups seen at the last sign-in so a
// mapping change can be applied without waiting for the next sign-in.
type OIDCIdentity struct {
	ID          foundation.ID
	UserID      foundation.ID
	Issuer      string
	Subject     string
	LastGroups  []string
	LinkedAt    time.Time
	LastLoginAt *time.Time
}

// OIDCLoginAttempt is a single-use, short-lived authorization request. Only
// digests of the state, the browser binding secret, and the nonce are stored;
// the PKCE verifier must stay readable to redeem the code.
type OIDCLoginAttempt struct {
	ID           foundation.ID
	StateHash    string
	BrowserHash  string
	NonceHash    string
	CodeVerifier string
	RedirectPath string
	Intent       string
	UserID       foundation.ID
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

// OIDCGroupMapping grants an installation role or a project role to every
// user whose OpenID Connect groups contain Group.
type OIDCGroupMapping struct {
	ID          foundation.ID
	Group       string
	Target      string
	ProjectID   foundation.ID
	ProjectRole string
	CreatedAt   time.Time
}
