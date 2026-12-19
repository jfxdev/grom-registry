package application

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
)

// OIDCClaims are the identity claims Grom reads from a verified ID token and,
// when the token omits them, from the provider's userinfo endpoint.
type OIDCClaims struct {
	Subject           string
	Email             string
	EmailVerified     bool
	PreferredUsername string
	Groups            []string
}

// OIDCProvider performs the OpenID Connect protocol: discovery, the
// authorization URL, the PKCE code exchange, and ID token verification.
type OIDCProvider interface {
	Issuer() string
	AuthorizationURL(ctx context.Context, state, nonce, codeVerifier string) (string, error)
	Exchange(ctx context.Context, code, codeVerifier, nonce string) (OIDCClaims, error)
}

// GroupMembershipSyncer applies group-derived project roles. The Projects
// application service implements it; Identity never reads project tables.
type GroupMembershipSyncer interface {
	SyncGroupMemberships(ctx context.Context, principal foundation.PrincipalRef, desired []foundation.ProjectRoleGrant) (foundation.MembershipSyncResult, error)
}

type OIDCOptions struct {
	DisplayName     string
	AutoCreateUsers bool
	// GroupsClaim and Scopes are reported to administrators only.
	GroupsClaim string
	Scopes      []string
}

var (
	ErrInvalidOIDCGroupMapping = errors.New("group mapping is invalid")
	ErrOIDCPasswordRequired    = errors.New("set a web password before removing the only sign-in method")
	ErrOIDCNotLinked           = errors.New("no OpenID Connect account is linked")
)

// Bounded failure codes. They are safe to show in a redirect and to record in
// audit metadata; provider error text is never exposed.
const (
	OIDCFailureInvalidRequest  = "invalid_request"
	OIDCFailureProvider        = "provider_error"
	OIDCFailureAccessDenied    = "access_denied"
	OIDCFailureNotLinked       = "not_linked"
	OIDCFailureEmailUnverified = "email_unverified"
	OIDCFailureAccountDisabled = "account_disabled"
	OIDCFailureAlreadyLinked   = "already_linked"
	OIDCFailureSessionMismatch = "session_mismatch"
)

type OIDCFailure struct {
	Code string
	err  error
}

func (f *OIDCFailure) Error() string {
	if f.err != nil {
		return "OpenID Connect sign-in failed (" + f.Code + "): " + f.err.Error()
	}
	return "OpenID Connect sign-in failed (" + f.Code + ")"
}

func (f *OIDCFailure) Unwrap() error { return f.err }

func oidcFailure(code string, err error) error {
	return &OIDCFailure{Code: code, err: err}
}

// OIDCFailureCode returns the bounded failure code of err, or provider_error.
func OIDCFailureCode(err error) string {
	var failure *OIDCFailure
	if errors.As(err, &failure) {
		return failure.Code
	}
	return OIDCFailureProvider
}

type OIDCService struct {
	identity    *Service
	repository  identity.OIDCRepository
	provider    OIDCProvider
	memberships GroupMembershipSyncer
	options     OIDCOptions
	now         func() time.Time
}

func NewOIDCService(
	identityService *Service,
	repository identity.OIDCRepository,
	provider OIDCProvider,
	memberships GroupMembershipSyncer,
	options OIDCOptions,
) *OIDCService {
	if strings.TrimSpace(options.DisplayName) == "" {
		options.DisplayName = constants.OIDCDefaultName
	}
	return &OIDCService{
		identity: identityService, repository: repository, provider: provider,
		memberships: memberships, options: options,
		now: func() time.Time { return time.Now().UTC() },
	}
}

func (s *OIDCService) DisplayName() string   { return s.options.DisplayName }
func (s *OIDCService) AutoCreateUsers() bool { return s.options.AutoCreateUsers }
func (s *OIDCService) Issuer() string        { return s.provider.Issuer() }
func (s *OIDCService) GroupsClaim() string   { return s.options.GroupsClaim }
func (s *OIDCService) Scopes() []string      { return append([]string(nil), s.options.Scopes...) }

type OIDCBegin struct {
	AuthorizationURL string
	// BrowserSecret is set as an HTTP-only cookie; only its hash is stored.
	BrowserSecret string
	ExpiresAt     time.Time
}

// Begin creates a single-use authorization attempt. A link attempt is bound
// to userID; a login attempt has no user.
func (s *OIDCService) Begin(ctx context.Context, intent string, userID foundation.ID, redirectPath string) (*OIDCBegin, error) {
	if intent != constants.OIDCIntentLogin && intent != constants.OIDCIntentLink {
		return nil, fmt.Errorf("unknown OpenID Connect intent")
	}
	if intent == constants.OIDCIntentLink && userID == "" {
		return nil, fmt.Errorf("a link attempt requires a user")
	}
	values := make([]string, 4)
	for index := range values {
		value, err := randomString(32)
		if err != nil {
			return nil, err
		}
		values[index] = value
	}
	state, nonce, verifier, browserSecret := values[0], values[1], values[2], values[3]
	authorizationURL, err := s.provider.AuthorizationURL(ctx, state, nonce, verifier)
	if err != nil {
		return nil, err
	}
	now := s.now()
	attempt := &identity.OIDCLoginAttempt{
		ID: foundation.NewID(), StateHash: digest(state), BrowserHash: digest(browserSecret),
		Nonce: nonce, CodeVerifier: verifier, RedirectPath: redirectPath, Intent: intent,
		UserID: userID, CreatedAt: now, ExpiresAt: now.Add(constants.OIDCAttemptTTL),
	}
	if err := s.repository.CreateOIDCLoginAttempt(ctx, attempt); err != nil {
		return nil, err
	}
	return &OIDCBegin{AuthorizationURL: authorizationURL, BrowserSecret: browserSecret, ExpiresAt: attempt.ExpiresAt}, nil
}

// OIDCSyncOutcome describes what one group sync changed, for auditing.
type OIDCSyncOutcome struct {
	UserID      foundation.ID
	RoleGranted string
	RoleRevoked string
	// LastAdministratorKept is true when the groups no longer grant the
	// administrator role but the user is the last active administrator.
	LastAdministratorKept bool
	Memberships           foundation.MembershipSyncResult
}

type OIDCCompletion struct {
	Intent       string
	RedirectPath string
	User         *identity.User
	// SessionToken is set only for a login.
	SessionToken string
	// LinkedBy is "email" or "profile" when this callback created the link,
	// "created" when it also created the account, and empty otherwise.
	LinkedBy string
	Sync     OIDCSyncOutcome
}

// Complete validates a provider callback. The returned completion carries the
// attempt's intent and redirect path even when err is not nil, so the caller
// knows where to report the failure.
func (s *OIDCService) Complete(ctx context.Context, state, code, providerError, browserSecret string, sessionUser *identity.User) (*OIDCCompletion, error) {
	completion := &OIDCCompletion{Intent: constants.OIDCIntentLogin}
	if state == "" {
		return completion, oidcFailure(OIDCFailureInvalidRequest, errors.New("missing state"))
	}
	attempt, err := s.repository.ConsumeOIDCLoginAttempt(ctx, digest(state), s.now())
	if errors.Is(err, sql.ErrNoRows) {
		return completion, oidcFailure(OIDCFailureInvalidRequest, errors.New("unknown or expired state"))
	}
	if err != nil {
		return completion, err
	}
	completion.Intent = attempt.Intent
	completion.RedirectPath = attempt.RedirectPath
	if browserSecret == "" || subtle.ConstantTimeCompare([]byte(digest(browserSecret)), []byte(attempt.BrowserHash)) != 1 {
		return completion, oidcFailure(OIDCFailureInvalidRequest, errors.New("attempt was started in another browser"))
	}
	if providerError != "" {
		return completion, oidcFailure(OIDCFailureAccessDenied, nil)
	}
	if code == "" {
		return completion, oidcFailure(OIDCFailureInvalidRequest, errors.New("missing authorization code"))
	}
	if attempt.Intent == constants.OIDCIntentLink &&
		(sessionUser == nil || sessionUser.ID != attempt.UserID) {
		return completion, oidcFailure(OIDCFailureSessionMismatch, nil)
	}
	claims, err := s.provider.Exchange(ctx, code, attempt.CodeVerifier, attempt.Nonce)
	if err != nil {
		return completion, oidcFailure(OIDCFailureProvider, err)
	}
	if claims.Subject == "" {
		return completion, oidcFailure(OIDCFailureProvider, errors.New("ID token has no subject"))
	}
	groups := NormalizeOIDCGroups(claims.Groups)

	var user *identity.User
	if attempt.Intent == constants.OIDCIntentLink {
		user, err = s.linkFromProfile(ctx, attempt.UserID, claims, groups)
		completion.LinkedBy = "profile"
	} else {
		user, completion.LinkedBy, err = s.resolveLogin(ctx, claims, groups)
	}
	if err != nil {
		return completion, err
	}
	completion.Sync, err = s.SyncUser(ctx, user, groups)
	if err != nil {
		return completion, err
	}
	refreshed, err := s.identity.repository.FindUserByID(ctx, user.ID)
	if err != nil {
		return completion, oidcFailure(OIDCFailureAccountDisabled, err)
	}
	completion.User = refreshed
	if attempt.Intent == constants.OIDCIntentLogin {
		completion.SessionToken, err = s.identity.issueSession(ctx, refreshed)
		if err != nil {
			return completion, err
		}
	}
	return completion, nil
}

func (s *OIDCService) linkFromProfile(ctx context.Context, userID foundation.ID, claims OIDCClaims, groups []string) (*identity.User, error) {
	user, err := s.identity.repository.FindUserByID(ctx, userID)
	if err != nil {
		return nil, oidcFailure(OIDCFailureAccountDisabled, err)
	}
	if err := s.link(ctx, user.ID, claims.Subject, groups); err != nil {
		return nil, err
	}
	return user, nil
}

func (s *OIDCService) resolveLogin(ctx context.Context, claims OIDCClaims, groups []string) (*identity.User, string, error) {
	issuer := s.provider.Issuer()
	existing, err := s.repository.FindOIDCIdentity(ctx, issuer, claims.Subject)
	switch {
	case err == nil:
		user, findErr := s.identity.repository.FindUserByIDIncludingDisabled(ctx, existing.UserID)
		if findErr != nil {
			return nil, "", oidcFailure(OIDCFailureNotLinked, findErr)
		}
		if user.DisabledAt != nil {
			return nil, "", oidcFailure(OIDCFailureAccountDisabled, nil)
		}
		if err := s.repository.RecordOIDCSignIn(ctx, existing.ID, groups, s.now()); err != nil {
			return nil, "", err
		}
		return user, "", nil
	case !errors.Is(err, sql.ErrNoRows):
		return nil, "", err
	}

	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if email == "" || !claims.EmailVerified {
		return nil, "", oidcFailure(OIDCFailureEmailUnverified, nil)
	}
	user, err := s.identity.repository.FindUserByEmail(ctx, email)
	if err == nil {
		// A user already linked to another subject of this issuer must unlink
		// in their profile first; a matching email alone never moves a link.
		if current, findErr := s.repository.FindOIDCIdentityByUser(ctx, user.ID); findErr == nil && current.Issuer == issuer {
			return nil, "", oidcFailure(OIDCFailureAlreadyLinked, nil)
		}
		if err := s.link(ctx, user.ID, claims.Subject, groups); err != nil {
			return nil, "", err
		}
		return user, "email", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}
	if !s.options.AutoCreateUsers {
		return nil, "", oidcFailure(OIDCFailureNotLinked, nil)
	}
	user, err = s.createUser(ctx, email, claims.PreferredUsername)
	if err != nil {
		return nil, "", err
	}
	if err := s.link(ctx, user.ID, claims.Subject, groups); err != nil {
		return nil, "", err
	}
	return user, "created", nil
}

func (s *OIDCService) link(ctx context.Context, userID foundation.ID, subject string, groups []string) error {
	now := s.now()
	err := s.repository.LinkOIDCIdentity(ctx, &identity.OIDCIdentity{
		ID: foundation.NewID(), UserID: userID, Issuer: s.provider.Issuer(), Subject: subject,
		LastGroups: groups, LinkedAt: now, LastLoginAt: &now,
	})
	if errors.Is(err, identity.ErrOIDCIdentityTaken) {
		return oidcFailure(OIDCFailureAlreadyLinked, nil)
	}
	return err
}

// createUser creates an active regular user without a web password. Its
// installation role and memberships come only from group mappings or from an
// administrator.
func (s *OIDCService) createUser(ctx context.Context, email, preferredUsername string) (*identity.User, error) {
	base := oidcUsername(preferredUsername)
	if base == "" {
		base = oidcUsername(strings.SplitN(email, "@", 2)[0])
	}
	if base == "" {
		base = "user"
	}
	for attempt := 0; attempt < 12; attempt++ {
		username := base
		switch {
		case attempt > 0 && attempt < 10:
			username = fmt.Sprintf("%s-%d", base, attempt+1)
		case attempt >= 10:
			suffix, err := randomString(3)
			if err != nil {
				return nil, err
			}
			username = base + "-" + suffix
		}
		user := &identity.User{
			ID: foundation.NewID(), Email: email, Username: username,
			SystemRoleSource: constants.GrantSourceManual, CreatedAt: s.now(),
		}
		err := s.identity.repository.CreateUser(ctx, user)
		if err == nil {
			return user, nil
		}
		if errors.Is(err, identity.ErrEmailAlreadyExists) {
			// A disabled or pending account owns this address.
			return nil, oidcFailure(OIDCFailureAccountDisabled, nil)
		}
		if !errors.Is(err, identity.ErrUsernameAlreadyExists) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("could not choose a unique username")
}

// SyncUser applies the group mappings to one user. Only grants a mapping
// produced are changed or revoked; manual roles and memberships are kept.
func (s *OIDCService) SyncUser(ctx context.Context, user *identity.User, groups []string) (OIDCSyncOutcome, error) {
	outcome := OIDCSyncOutcome{UserID: user.ID}
	mappings, err := s.repository.ListOIDCGroupMappings(ctx)
	if err != nil {
		return outcome, err
	}
	member := make(map[string]bool, len(groups))
	for _, group := range groups {
		member[group] = true
	}
	admin, viewer := false, false
	projectRoles := make(map[foundation.ID]string)
	var projectOrder []foundation.ID
	for _, mapping := range mappings {
		if !member[mapping.Group] {
			continue
		}
		switch mapping.Target {
		case constants.OIDCTargetAdministrator:
			admin = true
		case constants.OIDCTargetViewer:
			viewer = true
		case constants.OIDCTargetProject:
			current, seen := projectRoles[mapping.ProjectID]
			if !seen {
				projectOrder = append(projectOrder, mapping.ProjectID)
			}
			if roleRank(mapping.ProjectRole) > roleRank(current) {
				projectRoles[mapping.ProjectID] = mapping.ProjectRole
			}
		}
	}
	if admin {
		viewer = false
	}
	if (!user.SystemAdmin && !user.SystemViewer) || user.SystemRoleSource == constants.GrantSourceOIDCGroup {
		changed, roleErr := s.repository.SetGroupSystemRole(ctx, user.ID, admin, viewer)
		switch {
		case errors.Is(roleErr, identity.ErrLastActiveAdministrator):
			outcome.LastAdministratorKept = true
		case errors.Is(roleErr, sql.ErrNoRows):
			// The user was disabled concurrently; nothing to apply.
		case roleErr != nil:
			return outcome, roleErr
		case changed:
			outcome.RoleGranted, outcome.RoleRevoked = roleChange(user, admin, viewer)
		}
	}
	grants := make([]foundation.ProjectRoleGrant, 0, len(projectOrder))
	for _, projectID := range projectOrder {
		grants = append(grants, foundation.ProjectRoleGrant{ProjectID: projectID, Role: projectRoles[projectID]})
	}
	if s.memberships != nil {
		outcome.Memberships, err = s.memberships.SyncGroupMemberships(
			ctx, foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: user.ID}, grants,
		)
		if err != nil {
			return outcome, err
		}
	}
	return outcome, nil
}

func roleChange(user *identity.User, admin, viewer bool) (granted, revoked string) {
	switch {
	case user.SystemAdmin && !admin:
		revoked = constants.OIDCTargetAdministrator
	case user.SystemViewer && !viewer:
		revoked = constants.OIDCTargetViewer
	}
	switch {
	case admin && !user.SystemAdmin:
		granted = constants.OIDCTargetAdministrator
	case viewer && !user.SystemViewer:
		granted = constants.OIDCTargetViewer
	}
	return granted, revoked
}

func roleRank(role string) int {
	switch role {
	case constants.RoleAdmin:
		return 3
	case constants.RoleWriter:
		return 2
	case constants.RoleReader:
		return 1
	default:
		return 0
	}
}

// ResyncLinkedUsers re-applies the mappings to every active linked user from
// the groups recorded at their last sign-in, so a mapping change takes effect
// immediately rather than at each user's next sign-in.
func (s *OIDCService) ResyncLinkedUsers(ctx context.Context) ([]OIDCSyncOutcome, error) {
	links, err := s.repository.ListOIDCIdentities(ctx, s.provider.Issuer())
	if err != nil {
		return nil, err
	}
	outcomes := make([]OIDCSyncOutcome, 0, len(links))
	var failures []error
	for _, link := range links {
		user, findErr := s.identity.repository.FindUserByID(ctx, link.UserID)
		if errors.Is(findErr, sql.ErrNoRows) {
			continue
		}
		if findErr != nil {
			failures = append(failures, findErr)
			continue
		}
		outcome, syncErr := s.SyncUser(ctx, user, link.LastGroups)
		if syncErr != nil {
			failures = append(failures, syncErr)
			continue
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, errors.Join(failures...)
}

func (s *OIDCService) ListGroupMappings(ctx context.Context) ([]identity.OIDCGroupMapping, error) {
	return s.repository.ListOIDCGroupMappings(ctx)
}

func (s *OIDCService) CreateGroupMapping(ctx context.Context, group, target string, projectID foundation.ID, role string) (*identity.OIDCGroupMapping, error) {
	group = strings.TrimSpace(group)
	if group == "" || len(group) > constants.MaxOIDCGroupLength || strings.IndexFunc(group, unicode.IsControl) >= 0 {
		return nil, ErrInvalidOIDCGroupMapping
	}
	switch target {
	case constants.OIDCTargetAdministrator, constants.OIDCTargetViewer:
		if projectID != "" || role != "" {
			return nil, ErrInvalidOIDCGroupMapping
		}
	case constants.OIDCTargetProject:
		if projectID == "" || roleRank(role) == 0 {
			return nil, ErrInvalidOIDCGroupMapping
		}
	default:
		return nil, ErrInvalidOIDCGroupMapping
	}
	mapping := &identity.OIDCGroupMapping{
		ID: foundation.NewID(), Group: group, Target: target,
		ProjectID: projectID, ProjectRole: role, CreatedAt: s.now(),
	}
	if err := s.repository.CreateOIDCGroupMapping(ctx, mapping); err != nil {
		return nil, err
	}
	return mapping, nil
}

func (s *OIDCService) DeleteGroupMapping(ctx context.Context, id foundation.ID) (*identity.OIDCGroupMapping, error) {
	return s.repository.DeleteOIDCGroupMapping(ctx, id)
}

func (s *OIDCService) DeleteGroupMappingsForProject(ctx context.Context, projectID foundation.ID) error {
	return s.repository.DeleteOIDCGroupMappingsForProject(ctx, projectID)
}

type OIDCIdentityStatus struct {
	Linked      bool
	LinkedAt    *time.Time
	LastLoginAt *time.Time
}

// Status reports the user's link to the configured issuer. A link to a
// previously configured issuer no longer signs in and is reported unlinked.
func (s *OIDCService) Status(ctx context.Context, userID foundation.ID) (OIDCIdentityStatus, error) {
	link, err := s.repository.FindOIDCIdentityByUser(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return OIDCIdentityStatus{}, nil
	}
	if err != nil {
		return OIDCIdentityStatus{}, err
	}
	if link.Issuer != s.provider.Issuer() {
		return OIDCIdentityStatus{}, nil
	}
	linkedAt := link.LinkedAt
	return OIDCIdentityStatus{Linked: true, LinkedAt: &linkedAt, LastLoginAt: link.LastLoginAt}, nil
}

// Unlink removes the user's link and revokes everything its groups granted.
func (s *OIDCService) Unlink(ctx context.Context, user *identity.User) (OIDCSyncOutcome, error) {
	if !user.HasPassword() {
		return OIDCSyncOutcome{}, ErrOIDCPasswordRequired
	}
	if err := s.repository.DeleteOIDCIdentity(ctx, user.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return OIDCSyncOutcome{}, ErrOIDCNotLinked
		}
		return OIDCSyncOutcome{}, err
	}
	return s.SyncUser(ctx, user, nil)
}

func (s *OIDCService) LinkedUserCount(ctx context.Context) (int, error) {
	links, err := s.repository.ListOIDCIdentities(ctx, s.provider.Issuer())
	return len(links), err
}

// NormalizeOIDCGroups trims, de-duplicates, and bounds provider groups.
func NormalizeOIDCGroups(groups []string) []string {
	seen := make(map[string]bool, len(groups))
	result := make([]string, 0, len(groups))
	for _, group := range groups {
		group = strings.TrimSpace(group)
		if group == "" || len(group) > constants.MaxOIDCGroupLength || seen[group] ||
			strings.IndexFunc(group, unicode.IsControl) >= 0 {
			continue
		}
		seen[group] = true
		result = append(result, group)
		if len(result) == constants.MaxOIDCGroupsPerUser {
			break
		}
	}
	return result
}

func oidcUsername(candidate string) string {
	var builder strings.Builder
	for _, character := range strings.ToLower(strings.TrimSpace(candidate)) {
		switch {
		case character >= 'a' && character <= 'z', character >= '0' && character <= '9',
			character == '.', character == '_', character == '-':
			builder.WriteRune(character)
		}
		if builder.Len() >= 48 {
			break
		}
	}
	return strings.Trim(builder.String(), ".-_")
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
