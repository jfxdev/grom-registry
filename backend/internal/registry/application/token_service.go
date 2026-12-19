package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	"github.com/jfxdev/grom/backend/internal/registry/infrastructure/signing"
)

type Access struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

type RegistryClaims struct {
	Access []Access `json:"access"`
	jwt.RegisteredClaims
}

type TokenService struct {
	projects     *projectapp.Service
	repositories *RepositoryService
	signer       *signing.Signer
	issuer       string
	service      string
	ttl          time.Duration
	scopeDecided ScopeDecisionObserver
}

// ScopeDecisionObserver receives each repository action requested in an issued
// token and whether the token grants it. It must not block.
type ScopeDecisionObserver func(action string, granted bool)

type scopeDecision struct {
	action  string
	granted bool
}

func NewTokenService(projects *projectapp.Service, repositories *RepositoryService, signer *signing.Signer, ttl time.Duration) *TokenService {
	return &TokenService{
		projects: projects, repositories: repositories, signer: signer, issuer: constants.RegistryIssuer,
		service: constants.RegistryService, ttl: ttl,
	}
}

// SetScopeDecisionObserver installs an optional observer. Call it during
// startup, before the service handles requests.
func (s *TokenService) SetScopeDecisionObserver(observer ScopeDecisionObserver) {
	s.scopeDecided = observer
}

func (s *TokenService) Issue(ctx context.Context, subject string, principal foundation.PrincipalRef, service string, scopes []string) (string, int, time.Time, error) {
	if service == "" {
		service = s.service
	}
	requested := splitScopeParameters(scopes)
	access := make([]Access, 0, len(requested))
	var decisions []scopeDecision
	for _, raw := range requested {
		resourceType, name, actions, ok := parseScope(raw)
		if !ok || resourceType != "repository" {
			continue
		}
		allowed := s.projects.AllowedActions(ctx, principal, name, actions)
		if principal.Kind == constants.PrincipalUser {
			allowed = onlyPullActions(allowed)
		}
		if containsAction(allowed, constants.RegistryActionPush) && !s.repositoryCanReceivePush(ctx, name) {
			if err := s.ensureRepositoryForPush(ctx, name, principal); err != nil {
				if !errors.Is(err, ErrRepositoryArchived) {
					return "", 0, time.Time{}, err
				}
				allowed = withoutAction(allowed, constants.RegistryActionPush)
			}
		}
		access = append(access, Access{Type: resourceType, Name: name, Actions: allowed})
		if s.scopeDecided != nil {
			for _, action := range actions {
				decisions = append(decisions, scopeDecision{action: action, granted: containsAction(allowed, action)})
			}
		}
	}
	now := time.Now().UTC()
	expires := now.Add(s.ttl)
	claims := RegistryClaims{
		Access: access,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: s.issuer, Subject: subject, Audience: jwt.ClaimStrings{service},
			ExpiresAt: jwt.NewNumericDate(expires), NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			IssuedAt: jwt.NewNumericDate(now), ID: uuid.NewString(),
		},
	}
	token, err := s.signer.Sign(claims)
	if err == nil {
		for _, decision := range decisions {
			s.scopeDecided(decision.action, decision.granted)
		}
	}
	return token, int(s.ttl.Seconds()), now, err
}

func onlyPullActions(actions []string) []string {
	result := make([]string, 0, 1)
	for _, action := range actions {
		if action == constants.RegistryActionPull {
			result = append(result, action)
		}
	}
	return result
}

func withoutAction(actions []string, denied string) []string {
	result := make([]string, 0, len(actions))
	for _, action := range actions {
		if action != denied {
			result = append(result, action)
		}
	}
	return result
}

func (s *TokenService) ensureRepositoryForPush(
	ctx context.Context,
	fullRepository string,
	principal foundation.PrincipalRef,
) error {
	if s.repositories == nil {
		return nil
	}
	projectSlug, repositoryName, ok := strings.Cut(fullRepository, "/")
	if !ok || repositoryName == "" {
		return fmt.Errorf("repository path is invalid")
	}
	project, err := s.projects.Find(ctx, projectSlug)
	if err != nil {
		return err
	}
	_, _, err = s.repositories.EnsureFromPush(ctx, project.ID, repositoryName, principal)
	return err
}

func (s *TokenService) repositoryCanReceivePush(ctx context.Context, fullName string) bool {
	if s.repositories == nil {
		return true
	}
	projectSlug, repositoryName, ok := strings.Cut(fullName, "/")
	if !ok || repositoryName == "" {
		return false
	}
	project, err := s.projects.Find(ctx, projectSlug)
	if err != nil {
		return false
	}
	return s.repositories.CanReceivePush(ctx, project.ID, projectSlug, repositoryName)
}

func containsAction(actions []string, target string) bool {
	for _, action := range actions {
		if action == target {
			return true
		}
	}
	return false
}

func (s *TokenService) IssueCatalog(subject string) (string, error) {
	return s.IssueInternal(subject, []Access{{Type: "registry", Name: "catalog", Actions: []string{"*"}}})
}

func (s *TokenService) IssueInternal(subject string, access []Access) (string, error) {
	return s.IssueInternalWithTTL(subject, access, s.ttl)
}

// IssueInternalWithTTL signs an internal token for work that can outlive the
// registry token TTL, such as a pull-through import.
func (s *TokenService) IssueInternalWithTTL(subject string, access []Access, ttl time.Duration) (string, error) {
	now := time.Now().UTC()
	claims := RegistryClaims{
		Access: access,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: s.issuer, Subject: subject, Audience: jwt.ClaimStrings{s.service},
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)), NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			IssuedAt: jwt.NewNumericDate(now), ID: uuid.NewString(),
		},
	}
	return s.signer.Sign(claims)
}

func (s *TokenService) HasAccess(rawToken, repository, action string) bool {
	var claims RegistryClaims
	if err := s.signer.Verify(rawToken, &claims, s.issuer, s.service); err != nil {
		return false
	}
	return claimsHasAccess(&claims, repository, action)
}

// GrantedProject returns the project slug of repository when rawToken is a
// valid Grom registry token granting at least one action on exactly that
// repository, and "" otherwise. Metrics use it so that only projects proven by
// a signed grant become label values. The token is judged as it stood at the
// given instant, normally when the request started, so a long transfer that
// outlives the token's expiry keeps its attribution.
func (s *TokenService) GrantedProject(rawToken, repository string, at time.Time) string {
	var claims RegistryClaims
	if err := s.signer.VerifyAt(rawToken, &claims, s.issuer, s.service, at); err != nil {
		return ""
	}
	for _, access := range claims.Access {
		if access.Type == "repository" && access.Name == repository && len(access.Actions) > 0 {
			project, _, _ := strings.Cut(repository, "/")
			return project
		}
	}
	return ""
}

func (s *TokenService) Subject(rawToken string) (string, bool) {
	var claims RegistryClaims
	if err := s.signer.Verify(rawToken, &claims, s.issuer, s.service); err != nil {
		return "", false
	}
	return claims.Subject, true
}

func claimsHasAccess(claims *RegistryClaims, repository, action string) bool {
	for _, access := range claims.Access {
		if access.Type == "repository" && access.Name == repository && containsAction(access.Actions, action) {
			return true
		}
	}
	return false
}

func (s *TokenService) EvaluateManifestPut(ctx context.Context, fullRepository, tag string, tagExists bool) error {
	if s.repositories == nil {
		return nil
	}
	projectSlug, repositoryName, ok := strings.Cut(fullRepository, "/")
	if !ok || repositoryName == "" {
		return fmt.Errorf("repository path is invalid")
	}
	project, err := s.projects.Find(ctx, projectSlug)
	if err != nil {
		return fmt.Errorf("project not found")
	}
	return s.repositories.EvaluateTagMutation(ctx, project.ID, repositoryName, tag, tagExists)
}

// splitScopeParameters expands the space-delimited scope form. Clients may send
// one scope per query parameter or join several scopes into a single parameter
// separated by spaces; oras-go, and therefore ORAS, Helm and OpenTofu, uses the
// joined form whenever more than one repository is involved.
func splitScopeParameters(scopes []string) []string {
	expanded := make([]string, 0, len(scopes))
	for _, raw := range scopes {
		expanded = append(expanded, strings.Fields(raw)...)
	}
	return expanded
}

func parseScope(raw string) (string, string, []string, bool) {
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return "", "", nil, false
	}
	actions := strings.Split(parts[2], ",")
	return parts[0], parts[1], actions, true
}

func ParseRepositoryProject(repository string) (string, error) {
	project, _, ok := strings.Cut(repository, "/")
	if !ok || project == "" {
		return "", fmt.Errorf("repository must start with a project slug")
	}
	return project, nil
}
