package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identity "github.com/jfxdev/grom/backend/internal/identity/domain"
	"github.com/jfxdev/grom/backend/internal/identity/infrastructure/password"
)

var (
	ErrUnauthenticated          = errors.New("authentication failed")
	ErrInvalidCurrentPassword   = errors.New("current password is incorrect")
	ErrInvalidUserInput         = errors.New("email and username are required")
	ErrInvalidPasswordReset     = errors.New("password reset link is invalid or expired")
	ErrViewerPermissionRequired = errors.New("installation viewer permission required")
	// ErrRegistryAccessNotGranted means a valid metadata-only access key was
	// presented for a registry token exchange.
	ErrRegistryAccessNotGranted = errors.New("access key is limited to metadata reads")
	ErrInvalidAccessKeyAccess   = errors.New("access must be registry or metadata")
	ErrLifecycleKeyIssuance     = errors.New("lifecycle configuration key could not be issued")
)

const dummyPasswordHash = "$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type Service struct {
	repository              identity.Repository
	sessionTTL              time.Duration
	apiKeyCache             *apiKeyVerificationCache
	verifySecret            func(hash, secret string) bool
	lifecycleKeyTransaction LifecycleKeyTransaction
}

type CreatedToken struct {
	Token  identity.APIToken `json:"token"`
	Secret string            `json:"secret"`
}

type CreatedPasswordReset struct {
	Token     string
	ExpiresAt time.Time
}

type CreatedUser struct {
	User             identity.User
	RegistrationLink CreatedPasswordReset
}

func New(repository identity.Repository, sessionTTL time.Duration) *Service {
	return &Service{
		repository: repository, sessionTTL: sessionTTL,
		apiKeyCache:  newAPIKeyVerificationCache(constants.APIKeyVerificationCacheTTL, constants.APIKeyVerificationCacheEntries),
		verifySecret: password.Verify,
	}
}

func (s *Service) BootstrapAdmin(ctx context.Context, email, username, plaintext string) error {
	count, err := s.repository.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	hash, err := password.Hash(plaintext)
	if err != nil {
		return err
	}
	return s.repository.CreateUser(ctx, &identity.User{
		ID: foundation.NewID(), Email: strings.ToLower(strings.TrimSpace(email)),
		Username: strings.TrimSpace(username), PasswordHash: hash,
		SystemAdmin: true, CreatedAt: time.Now().UTC(),
	})
}

func (s *Service) Login(ctx context.Context, email, plaintext string) (string, *identity.User, error) {
	user, lookupErr := s.repository.FindUserByEmail(ctx, strings.ToLower(strings.TrimSpace(email)))
	passwordHash := dummyPasswordHash
	if lookupErr == nil && user != nil && user.HasPassword() {
		passwordHash = user.PasswordHash
	}
	// An account created by OpenID Connect has no web password; it still pays
	// for a full verification so its timing matches a wrong password.
	passwordMatches := password.Verify(passwordHash, plaintext)
	if lookupErr != nil || user == nil || !user.HasPassword() || !passwordMatches {
		return "", nil, ErrUnauthenticated
	}
	raw, err := s.issueSession(ctx, user)
	if err != nil {
		return "", nil, err
	}
	return raw, user, nil
}

// issueSession creates a server-side web session and returns its cookie value.
func (s *Service) issueSession(ctx context.Context, user *identity.User) (string, error) {
	publicID, err := randomString(12)
	if err != nil {
		return "", err
	}
	secret, err := randomString(32)
	if err != nil {
		return "", err
	}
	hash, err := password.Hash(secret)
	if err != nil {
		return "", err
	}
	session := &identity.Session{
		ID: foundation.NewID(), PublicID: publicID, UserID: user.ID,
		SecretHash: hash, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(s.sessionTTL),
	}
	if err := s.repository.CreateSession(ctx, session); err != nil {
		return "", err
	}
	return "grms_" + publicID + "_" + secret, nil
}

func (s *Service) AuthenticateSession(ctx context.Context, raw string) (*identity.User, error) {
	publicID, secret, ok := parseCredential(raw, "grms")
	if !ok {
		return nil, ErrUnauthenticated
	}
	session, err := s.repository.FindSessionByPublicID(ctx, publicID)
	if err != nil || time.Now().UTC().After(session.ExpiresAt) || !password.Verify(session.SecretHash, secret) {
		return nil, ErrUnauthenticated
	}
	user, err := s.repository.FindUserByID(ctx, session.UserID)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	return user, nil
}

func (s *Service) Logout(ctx context.Context, raw string) error {
	publicID, _, ok := parseCredential(raw, "grms")
	if !ok {
		return nil
	}
	return s.repository.DeleteSession(ctx, publicID)
}

func (s *Service) InvalidateEphemeralCredentials(ctx context.Context) error {
	return s.repository.InvalidateEphemeralCredentials(ctx)
}

func (s *Service) ListUsers(ctx context.Context) ([]identity.User, error) {
	return s.repository.ListUsers(ctx)
}

func (s *Service) ListUsersPage(ctx context.Context, query string, request foundation.PageRequest) (foundation.PageResult[identity.User], error) {
	paged, ok := s.repository.(identity.PagedRepository)
	if !ok {
		return foundation.PageResult[identity.User]{}, errors.New("identity pagination is not configured")
	}
	return paged.ListUsersPage(ctx, strings.TrimSpace(query), request)
}

func (s *Service) CreateUser(ctx context.Context, email, username string) (*CreatedUser, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	username = strings.TrimSpace(username)
	if email == "" || username == "" {
		return nil, ErrInvalidUserInput
	}
	placeholderPassword, err := randomString(32)
	if err != nil {
		return nil, err
	}
	passwordHash, err := password.Hash(placeholderPassword)
	if err != nil {
		return nil, err
	}
	publicID, err := randomString(12)
	if err != nil {
		return nil, err
	}
	secret, err := randomString(32)
	if err != nil {
		return nil, err
	}
	secretHash, err := password.Hash(secret)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	user := &identity.User{
		ID: foundation.NewID(), Email: email, Username: username, PasswordHash: passwordHash,
		SystemAdmin: false, CreatedAt: now, DisabledAt: &now,
	}
	reset := &identity.PasswordReset{
		ID: foundation.NewID(), PublicID: publicID, UserID: user.ID, SecretHash: secretHash,
		CreatedAt: now, ExpiresAt: now.Add(constants.DefaultPasswordResetMinutes * time.Minute), Purpose: identity.PasswordResetPurposeRegistration,
	}
	if err := s.repository.CreateUserWithPasswordReset(ctx, user, reset); err != nil {
		return nil, err
	}
	return &CreatedUser{
		User:             *user,
		RegistrationLink: CreatedPasswordReset{Token: "grmpr_" + publicID + "_" + secret, ExpiresAt: reset.ExpiresAt},
	}, nil
}

func (s *Service) PromoteUserToSystemAdmin(ctx context.Context, id foundation.ID) (*identity.User, error) {
	user, err := s.repository.FindUserByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if user.SystemAdmin {
		return user, nil
	}
	if err := s.repository.PromoteUserToSystemAdmin(ctx, id); err != nil {
		return nil, err
	}
	user.SystemAdmin = true
	user.SystemViewer = false
	return user, nil
}

func (s *Service) PromoteUserToSystemViewer(ctx context.Context, id foundation.ID) (*identity.User, error) {
	user, err := s.repository.FindUserByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if user.SystemAdmin {
		return nil, errors.New("administrators cannot be promoted to viewer")
	}
	if user.SystemViewer {
		return user, nil
	}
	if err := s.repository.PromoteUserToSystemViewer(ctx, id); err != nil {
		return nil, err
	}
	user.SystemViewer = true
	return user, nil
}

func (s *Service) FindUser(ctx context.Context, id foundation.ID) (*identity.User, error) {
	return s.repository.FindUserByID(ctx, id)
}

func (s *Service) DisableUser(ctx context.Context, id foundation.ID) error {
	return s.repository.DisableUser(ctx, id)
}

func (s *Service) ReactivateUser(ctx context.Context, id foundation.ID) (*identity.User, error) {
	user, err := s.repository.FindUserByIDIncludingDisabled(ctx, id)
	if err != nil {
		return nil, err
	}
	if user.DisabledAt == nil {
		return user, nil
	}
	if err := s.repository.ReactivateUser(ctx, id); err != nil {
		return nil, err
	}
	user.DisabledAt = nil
	return user, nil
}

func (s *Service) UpdateUser(ctx context.Context, id foundation.ID, email, username *string) (*identity.User, error) {
	user, err := s.repository.FindUserByIDIncludingDisabled(ctx, id)
	if err != nil {
		return nil, err
	}
	if email != nil {
		trimmed := strings.ToLower(strings.TrimSpace(*email))
		if trimmed == "" {
			return nil, ErrInvalidUserInput
		}
		email = &trimmed
	}
	if username != nil {
		trimmed := strings.TrimSpace(*username)
		if trimmed == "" {
			return nil, ErrInvalidUserInput
		}
		username = &trimmed
	}
	if email == nil && username == nil {
		return nil, ErrInvalidUserInput
	}
	if err := s.repository.UpdateUser(ctx, id, email, username); err != nil {
		return nil, err
	}
	if email != nil {
		user.Email = *email
	}
	if username != nil {
		user.Username = *username
	}
	return user, nil
}

func (s *Service) ChangePassword(ctx context.Context, userID foundation.ID, currentPassword, newPassword string) error {
	if len(newPassword) < constants.MinimumPasswordLength {
		return fmt.Errorf("new password must contain at least %d characters", constants.MinimumPasswordLength)
	}
	user, err := s.repository.FindUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if !password.Verify(user.PasswordHash, currentPassword) {
		return ErrInvalidCurrentPassword
	}
	hash, err := password.Hash(newPassword)
	if err != nil {
		return err
	}
	return s.repository.UpdateUserPassword(ctx, userID, hash)
}

func (s *Service) CreatePasswordReset(ctx context.Context, userID foundation.ID) (*CreatedPasswordReset, error) {
	if _, err := s.repository.FindUserByID(ctx, userID); err != nil {
		return nil, err
	}
	publicID, err := randomString(12)
	if err != nil {
		return nil, err
	}
	secret, err := randomString(32)
	if err != nil {
		return nil, err
	}
	hash, err := password.Hash(secret)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	expiresAt := now.Add(constants.DefaultPasswordResetMinutes * time.Minute)
	reset := &identity.PasswordReset{
		ID: foundation.NewID(), PublicID: publicID, UserID: userID, SecretHash: hash,
		CreatedAt: now, ExpiresAt: expiresAt, Purpose: identity.PasswordResetPurposePasswordReset,
	}
	if err := s.repository.CreatePasswordReset(ctx, reset); err != nil {
		return nil, err
	}
	return &CreatedPasswordReset{Token: "grmpr_" + publicID + "_" + secret, ExpiresAt: expiresAt}, nil
}

func (s *Service) CompletePasswordReset(ctx context.Context, rawToken, newPassword string) (foundation.ID, error) {
	if len(newPassword) < constants.MinimumPasswordLength {
		return "", fmt.Errorf("new password must contain at least %d characters", constants.MinimumPasswordLength)
	}
	publicID, secret, ok := parseCredential(rawToken, "grmpr")
	if !ok {
		return "", ErrInvalidPasswordReset
	}
	reset, err := s.repository.FindPasswordResetByPublicID(ctx, publicID)
	now := time.Now().UTC()
	if err != nil || reset.UsedAt != nil || !now.Before(reset.ExpiresAt) || !password.Verify(reset.SecretHash, secret) {
		return "", ErrInvalidPasswordReset
	}
	hash, err := password.Hash(newPassword)
	if err != nil {
		return "", err
	}
	if err := s.repository.ConsumePasswordReset(ctx, reset.ID, reset.UserID, hash, reset.Purpose == identity.PasswordResetPurposeRegistration, now); err != nil {
		return "", ErrInvalidPasswordReset
	}
	return reset.UserID, nil
}

func (s *Service) CreateServiceAccount(ctx context.Context, name, username, description string) (*identity.ServiceAccount, error) {
	account := &identity.ServiceAccount{
		ID: foundation.NewID(), Name: strings.TrimSpace(name), Username: strings.TrimSpace(username),
		Description: strings.TrimSpace(description), CreatedAt: time.Now().UTC(),
	}
	if account.Name == "" || account.Username == "" {
		return nil, fmt.Errorf("name and username are required")
	}
	if err := s.repository.CreateServiceAccount(ctx, account); err != nil {
		return nil, err
	}
	return account, nil
}

func (s *Service) ListServiceAccounts(ctx context.Context, includeDisabled bool) ([]identity.ServiceAccount, error) {
	return s.repository.ListServiceAccounts(ctx, includeDisabled)
}

func (s *Service) ListServiceAccountsPage(ctx context.Context, query, status string, request foundation.PageRequest) (foundation.PageResult[identity.ServiceAccount], error) {
	paged, ok := s.repository.(identity.PagedRepository)
	if !ok {
		return foundation.PageResult[identity.ServiceAccount]{}, errors.New("identity pagination is not configured")
	}
	return paged.ListServiceAccountsPage(ctx, strings.TrimSpace(query), status, request)
}

func (s *Service) FindServiceAccount(ctx context.Context, id foundation.ID) (*identity.ServiceAccount, error) {
	return s.repository.FindServiceAccountByID(ctx, id)
}

func (s *Service) DisableServiceAccount(ctx context.Context, id foundation.ID) error {
	return s.repository.DisableServiceAccount(ctx, id)
}

func (s *Service) CreateServiceAccountAPIToken(ctx context.Context, serviceAccountID foundation.ID, name, access string, expiresAt *time.Time) (*CreatedToken, error) {
	return s.IssueServiceAccountAPIToken(ctx, serviceAccountID, name, AccessKeyOptions{Access: access, ExpiresAt: expiresAt})
}

type AccessKeyOptions struct {
	Access    string
	ExpiresAt *time.Time
	// LifecycleConfig adds MCP retention configuration to a registry or
	// metadata key. It never changes what Access allows at the registry.
	LifecycleConfig bool
	Issuer          foundation.PrincipalRef
}

func (s *Service) IssueServiceAccountAPIToken(ctx context.Context, serviceAccountID foundation.ID, name string, options AccessKeyOptions) (*CreatedToken, error) {
	access := options.Access
	switch access {
	case "":
		access = constants.APITokenAccessRegistry
	case constants.APITokenAccessRegistry, constants.APITokenAccessMetadata:
	default:
		return nil, ErrInvalidAccessKeyAccess
	}
	if _, err := s.repository.FindServiceAccountByID(ctx, serviceAccountID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	publicID, err := randomString(10)
	if err != nil {
		return nil, err
	}
	secret, err := randomString(32)
	if err != nil {
		return nil, err
	}
	hash, err := password.Hash(secret)
	if err != nil {
		return nil, err
	}
	token := identity.APIToken{
		ID: foundation.NewID(), PublicID: publicID, ServiceAccountID: serviceAccountID,
		Principal: foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: serviceAccountID},
		Name:      strings.TrimSpace(name), Access: access, SecretHash: hash, LifecycleConfig: options.LifecycleConfig,
		CreatedAt: now, ExpiresAt: options.ExpiresAt,
	}
	if token.Name == "" {
		return nil, fmt.Errorf("token name is required")
	}
	if err := s.persistServiceAccountKey(ctx, &token, options.Issuer); err != nil {
		return nil, err
	}
	return &CreatedToken{Token: token, Secret: "grm_" + publicID + "_" + secret}, nil
}

func (s *Service) CreateViewerRegistryToken(ctx context.Context, userID foundation.ID, name string, expiresAt *time.Time) (*CreatedToken, error) {
	user, err := s.repository.FindUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !user.SystemViewer {
		return nil, ErrViewerPermissionRequired
	}
	publicID, err := randomString(10)
	if err != nil {
		return nil, err
	}
	secret, err := randomString(32)
	if err != nil {
		return nil, err
	}
	hash, err := password.Hash(secret)
	if err != nil {
		return nil, err
	}
	token := identity.APIToken{ID: foundation.NewID(), PublicID: publicID, Principal: foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: userID}, Name: strings.TrimSpace(name), Access: constants.APITokenAccessRegistry, SecretHash: hash, CreatedAt: time.Now().UTC(), ExpiresAt: expiresAt}
	if token.Name == "" {
		return nil, fmt.Errorf("token name is required")
	}
	if err := s.repository.CreateViewerAPIToken(ctx, &token); err != nil {
		return nil, err
	}
	return &CreatedToken{Token: token, Secret: "grm_" + publicID + "_" + secret}, nil
}

func (s *Service) ListViewerRegistryTokens(ctx context.Context, userID foundation.ID) ([]identity.ViewerRegistryToken, error) {
	user, err := s.repository.FindUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !user.SystemViewer {
		return nil, ErrViewerPermissionRequired
	}
	return s.repository.ListViewerAPITokens(ctx, userID)
}

func (s *Service) RevokeViewerRegistryToken(ctx context.Context, userID, tokenID foundation.ID) error {
	user, err := s.repository.FindUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if !user.SystemViewer {
		return ErrViewerPermissionRequired
	}
	return s.repository.RevokeViewerAPIToken(ctx, userID, tokenID)
}

func (s *Service) ListServiceAccountAPITokens(ctx context.Context, serviceAccountID foundation.ID) ([]identity.APIToken, error) {
	if _, err := s.repository.FindServiceAccountByID(ctx, serviceAccountID); err != nil {
		return nil, err
	}
	return s.repository.ListServiceAccountAPITokens(ctx, serviceAccountID)
}

func (s *Service) ListServiceAccountAPITokensPage(ctx context.Context, serviceAccountID foundation.ID, request foundation.PageRequest) (foundation.PageResult[identity.APIToken], error) {
	if _, err := s.repository.FindServiceAccountByID(ctx, serviceAccountID); err != nil {
		return foundation.PageResult[identity.APIToken]{}, err
	}
	paged, ok := s.repository.(identity.PagedRepository)
	if !ok {
		return foundation.PageResult[identity.APIToken]{}, errors.New("identity pagination is not configured")
	}
	return paged.ListServiceAccountAPITokensPage(ctx, serviceAccountID, request)
}

func (s *Service) CountActiveServiceAccountAPITokens(ctx context.Context, serviceAccountID foundation.ID) (int, error) {
	return s.repository.CountActiveServiceAccountAPITokens(ctx, serviceAccountID, time.Now().UTC())
}

func (s *Service) RevokeServiceAccountAPIToken(ctx context.Context, serviceAccountID, tokenID foundation.ID) error {
	return s.repository.RevokeServiceAccountAPIToken(ctx, serviceAccountID, tokenID)
}

func (s *Service) AuthenticateRegistry(ctx context.Context, username, rawToken string) (foundation.PrincipalRef, error) {
	owner, err := s.verifyAPIToken(ctx, rawToken)
	if err != nil || owner.username != username {
		return foundation.PrincipalRef{}, ErrUnauthenticated
	}
	if owner.access != constants.APITokenAccessRegistry {
		return foundation.PrincipalRef{}, ErrRegistryAccessNotGranted
	}
	_ = s.repository.TouchAPIToken(ctx, owner.tokenID)
	return owner.principal, nil
}

// AuthenticateAPIToken authenticates an access key presented without a
// registry username, as the MCP endpoint's bearer credential does. The token
// still resolves only to an existing service account or installation viewer,
// and both registry and metadata keys are accepted.
func (s *Service) AuthenticateAPIToken(ctx context.Context, rawToken string) (foundation.PrincipalRef, error) {
	key, err := s.AuthenticateMCP(ctx, rawToken)
	return key.Principal, err
}

type MCPAccessKey struct {
	ID              foundation.ID
	Principal       foundation.PrincipalRef
	LifecycleConfig bool
}

func (s *Service) AuthenticateMCP(ctx context.Context, rawToken string) (MCPAccessKey, error) {
	owner, err := s.verifyAPIToken(ctx, rawToken)
	if err != nil {
		return MCPAccessKey{}, ErrUnauthenticated
	}
	_ = s.repository.TouchAPIToken(ctx, owner.tokenID)
	return MCPAccessKey{ID: owner.tokenID, Principal: owner.principal, LifecycleConfig: owner.lifecycleConfig}, nil
}

type apiTokenOwner struct {
	tokenID         foundation.ID
	principal       foundation.PrincipalRef
	username        string
	access          string
	lifecycleConfig bool
}

func (s *Service) verifyAPIToken(ctx context.Context, rawToken string) (apiTokenOwner, error) {
	publicID, secret, ok := parseCredential(rawToken, "grm")
	if !ok {
		return apiTokenOwner{}, ErrUnauthenticated
	}
	token, err := s.repository.FindAPITokenByPublicID(ctx, publicID)
	if err != nil || token.RevokedAt != nil || (token.ExpiresAt != nil && !time.Now().UTC().Before(*token.ExpiresAt)) {
		return apiTokenOwner{}, ErrUnauthenticated
	}
	if !s.apiKeyCache.verify(token.ID.String(), token.SecretHash, secret, s.verifySecret) {
		return apiTokenOwner{}, ErrUnauthenticated
	}
	principal := token.Principal
	switch principal.Kind {
	case constants.PrincipalServiceAccount:
		account, err := s.repository.FindServiceAccountByID(ctx, principal.ID)
		if err != nil {
			return apiTokenOwner{}, ErrUnauthenticated
		}
		return apiTokenOwner{tokenID: token.ID, principal: principal, username: account.Username, access: token.Access,
			lifecycleConfig: token.LifecycleConfig}, nil
	case constants.PrincipalUser:
		user, err := s.repository.FindUserByID(ctx, principal.ID)
		if err != nil || !user.SystemViewer {
			return apiTokenOwner{}, ErrUnauthenticated
		}
		return apiTokenOwner{tokenID: token.ID, principal: principal, username: user.Username, access: token.Access}, nil
	default:
		return apiTokenOwner{}, ErrUnauthenticated
	}
}

func randomString(bytes int) (string, error) {
	value := make([]byte, bytes)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func parseCredential(raw, prefix string) (string, string, bool) {
	parts := strings.SplitN(raw, "_", 3)
	if len(parts) != 3 || parts[0] != prefix || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	return parts[1], parts[2], true
}
