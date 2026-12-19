package constants

import "time"

// Origins of an installation role or project membership. A group sync only
// changes or revokes grants whose origin is OIDCGroup.
const (
	GrantSourceManual    = "manual"
	GrantSourceOIDCGroup = "oidc_group"
)

// OpenID Connect group mapping targets.
const (
	OIDCTargetAdministrator = "administrator"
	OIDCTargetViewer        = "viewer"
	OIDCTargetProject       = "project"
)

// OpenID Connect authorization attempt intents.
const (
	OIDCIntentLogin = "login"
	OIDCIntentLink  = "link"
)

const (
	OIDCLoginPath    = "/auth/oidc/login"
	OIDCCallbackPath = "/auth/oidc/callback"
	// OIDCBrowserCookieName binds an authorization attempt to the browser that
	// started it, so a callback URL cannot be replayed in another browser.
	OIDCBrowserCookieName = "grom_oidc"
	OIDCAttemptTTL        = 10 * time.Minute
	OIDCExchangeTimeout   = 15 * time.Second
	OIDCDefaultScopes     = "openid email profile groups"
	OIDCDefaultGroups     = "groups"
	OIDCDefaultName       = "OpenID Connect"
	MaxOIDCGroupMappings  = 500
	MaxOIDCGroupsPerUser  = 256
	MaxOIDCGroupLength    = 256
	MaxOIDCDisplayName    = 64
	MaxOIDCRedirectLength = 512
)
