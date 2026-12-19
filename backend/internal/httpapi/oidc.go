package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identitydomain "github.com/jfxdev/grom/backend/internal/identity/domain"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
)

const (
	oidcSignInPath  = "/signin"
	oidcProfilePath = "/profile"
	oidcDefaultPath = "/projects"
	// Failure codes the HTTP layer adds to the application's bounded set.
	oidcFailureRateLimited = "rate_limited"
	oidcFailureUnavailable = "provider_unavailable"
)

// startOIDCLogin redirects a browser to the provider. Failures redirect back
// to the sign-in page with a bounded code instead of rendering JSON, because
// this endpoint is reached by top-level navigation.
func (s *Server) startOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeError(w, r, http.StatusNotFound, "oidc_disabled", "OpenID Connect sign-in is not configured")
		return
	}
	limiterKey := authenticationLimiterKey(r)
	if allowed, _ := s.loginLimiter.allow(limiterKey, time.Now()); !allowed {
		s.metrics.AuthRateLimited(telemetry.ChannelWeb)
		s.redirectOIDCFailure(w, r, constants.OIDCIntentLogin, oidcFailureRateLimited)
		return
	}
	begin, err := s.oidc.Begin(r.Context(), constants.OIDCIntentLogin, "", safeRedirectPath(r.URL.Query().Get("redirect")))
	if err != nil {
		// Provider errors carry only a category and an HTTP status.
		s.logger.Warn("start OpenID Connect sign-in", "error", err)
		s.redirectOIDCFailure(w, r, constants.OIDCIntentLogin, oidcFailureUnavailable)
		return
	}
	s.setOIDCBrowserCookie(w, begin.BrowserSecret)
	http.Redirect(w, r, begin.AuthorizationURL, http.StatusFound)
}

func (s *Server) completeOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeError(w, r, http.StatusNotFound, "oidc_disabled", "OpenID Connect sign-in is not configured")
		return
	}
	query := r.URL.Query()
	browserSecret := ""
	if cookie, err := r.Cookie(constants.OIDCBrowserCookieName); err == nil {
		browserSecret = cookie.Value
	}
	s.clearOIDCBrowserCookie(w)
	limiterKey := authenticationLimiterKey(r)
	if allowed, _ := s.loginLimiter.allow(limiterKey, time.Now()); !allowed {
		s.metrics.AuthRateLimited(telemetry.ChannelWeb)
		s.redirectOIDCFailure(w, r, constants.OIDCIntentLogin, oidcFailureRateLimited)
		return
	}
	var sessionUser *identitydomain.User
	if cookie, err := r.Cookie(constants.SessionCookieName); err == nil {
		sessionUser, _ = s.identity.AuthenticateSession(r.Context(), cookie.Value)
	}
	completion, err := s.oidc.Complete(
		r.Context(), boundedQuery(query.Get("state"), 256), boundedQuery(query.Get("code"), 2048),
		boundedQuery(query.Get("error"), 256), browserSecret, sessionUser,
	)
	if err != nil {
		code := identityapp.OIDCFailureCode(err)
		var failure *identityapp.OIDCFailure
		if !errors.As(err, &failure) || code == identityapp.OIDCFailureProvider {
			// Provider and storage errors are logged, never shown. Provider
			// errors carry only a category and an HTTP status, never the
			// provider's response text.
			s.logger.Warn("complete OpenID Connect sign-in", "reason", code, "error", err)
		}
		// A link, an account, or group grants may have committed before the
		// failure; audit them so the history matches the stored state.
		s.auditOIDCLink(r, completion)
		s.auditGroupSync(r, systemPrincipal(), "oidc_sign_in", completion.Sync)
		if code != identityapp.OIDCFailureAccessDenied {
			s.recordAuthenticationFailure(s.loginLimiter, telemetry.LimiterLogin, limiterKey, telemetry.ChannelWeb, telemetry.ReasonOIDCRejected)
		}
		actor := anonymousPrincipal()
		if sessionUser != nil {
			actor = principalForUser(sessionUser)
		}
		_ = s.recordAudit(r, actor, constants.AuditLoginFailed, constants.AuditResourceAuthentication, "",
			map[string]any{"method": "oidc", "reason": "oidc_" + code})
		s.redirectOIDCFailure(w, r, completion.Intent, code)
		return
	}
	s.loginLimiter.success(limiterKey)
	user := completion.User
	actor := principalForUser(user)
	s.auditOIDCLink(r, completion)
	s.auditGroupSync(r, systemPrincipal(), "oidc_sign_in", completion.Sync)
	if completion.Intent == constants.OIDCIntentLink {
		http.Redirect(w, r, oidcProfilePath+"?oidc=linked", http.StatusFound)
		return
	}
	_ = s.recordAudit(r, actor, constants.AuditLoginSucceeded, constants.AuditResourceUser, user.ID,
		map[string]any{"method": "oidc"})
	s.setSessionCookie(w, completion.SessionToken)
	target := completion.RedirectPath
	if target == "" {
		target = oidcDefaultPath
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// auditOIDCLink records the account creation and link a callback committed.
func (s *Server) auditOIDCLink(r *http.Request, completion *identityapp.OIDCCompletion) {
	if completion == nil || completion.User == nil || completion.LinkedBy == "" {
		return
	}
	user := completion.User
	actor := principalForUser(user)
	if completion.LinkedBy == "created" {
		_ = s.recordAudit(r, actor, constants.AuditUserCreated, constants.AuditResourceUser, user.ID,
			map[string]any{"source": "oidc"})
	}
	_ = s.recordAudit(r, actor, constants.AuditOIDCIdentityLinked, constants.AuditResourceUser, user.ID,
		map[string]any{"via": completion.LinkedBy})
}

func (s *Server) redirectOIDCFailure(w http.ResponseWriter, r *http.Request, intent, code string) {
	target := oidcSignInPath
	if intent == constants.OIDCIntentLink {
		target = oidcProfilePath
	}
	http.Redirect(w, r, target+"?oidc_error="+url.QueryEscape(code), http.StatusFound)
}

func (s *Server) setOIDCBrowserCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{
		Name: constants.OIDCBrowserCookieName, Value: value, Path: "/auth/oidc", HttpOnly: true,
		Secure: s.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: int(constants.OIDCAttemptTTL / time.Second),
	})
}

func (s *Server) clearOIDCBrowserCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: constants.OIDCBrowserCookieName, Value: "", Path: "/auth/oidc", HttpOnly: true,
		Secure: s.secureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

// auditGroupSync records each change a group sync made, exactly once.
func (s *Server) auditGroupSync(r *http.Request, actor foundation.PrincipalRef, trigger string, outcome identityapp.OIDCSyncOutcome) {
	base := func(extra map[string]any) map[string]any {
		metadata := map[string]any{"source": constants.GrantSourceOIDCGroup, "trigger": trigger}
		for key, value := range extra {
			metadata[key] = value
		}
		return metadata
	}
	switch outcome.RoleGranted {
	case constants.OIDCTargetAdministrator:
		_ = s.recordAudit(r, actor, constants.AuditUserPromotedToSystemAdmin, constants.AuditResourceUser, outcome.UserID, base(nil))
	case constants.OIDCTargetViewer:
		_ = s.recordAudit(r, actor, constants.AuditUserPromotedToSystemViewer, constants.AuditResourceUser, outcome.UserID, base(nil))
	}
	if outcome.RoleRevoked != "" {
		_ = s.recordAudit(r, actor, constants.AuditUserSystemRoleRevoked, constants.AuditResourceUser, outcome.UserID,
			base(map[string]any{"role": outcome.RoleRevoked}))
	}
	if outcome.LastAdministratorKept {
		s.logger.Warn("group mappings no longer grant the administrator role, but the user is the last active administrator",
			"user_id", outcome.UserID.String())
	}
	membership := func(action string, grant foundation.ProjectRoleGrant, includeRole bool) {
		extra := map[string]any{"projectId": grant.ProjectID.String(), "principalKind": constants.PrincipalUser}
		if project, err := s.projects.FindByID(r.Context(), grant.ProjectID); err == nil {
			extra["project"] = project.Slug
		}
		if includeRole {
			extra["role"] = grant.Role
		}
		_ = s.recordAudit(r, actor, action, constants.AuditResourceMembership, outcome.UserID, base(extra))
	}
	for _, grant := range outcome.Memberships.Granted {
		membership(constants.AuditMembershipUpserted, grant, true)
	}
	for _, grant := range outcome.Memberships.Changed {
		membership(constants.AuditMembershipUpserted, grant, true)
	}
	for _, grant := range outcome.Memberships.Revoked {
		membership(constants.AuditMembershipRemoved, grant, false)
	}
}

// auditMappingChange records every group-sync change a mapping change made,
// including changes a failed attempt made and then reverted.
func (s *Server) auditMappingChange(r *http.Request, change *identityapp.OIDCMappingChange) {
	if change == nil {
		return
	}
	actor := principalForUser(userFromContext(r.Context()))
	for _, outcome := range change.Outcomes {
		s.auditGroupSync(r, actor, "mapping_change", outcome)
	}
}

// writeMappingSyncFailure reports a mapping change that was not committed
// because linked users could not all be updated.
func (s *Server) writeMappingSyncFailure(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("apply OpenID Connect group mappings to linked users", "error", err)
	writeError(w, r, http.StatusServiceUnavailable, "oidc_sync_incomplete",
		"Linked users could not be updated, so the group mapping change was not applied. Try again.")
}

func systemPrincipal() foundation.PrincipalRef {
	return foundation.PrincipalRef{Kind: "system", ID: foundation.ID("grom")}
}

type oidcIdentityStatusResponse struct {
	Enabled     bool       `json:"enabled"`
	DisplayName string     `json:"displayName,omitempty"`
	Linked      bool       `json:"linked"`
	PasswordSet bool       `json:"passwordSet"`
	LinkedAt    *time.Time `json:"linkedAt"`
	LastLoginAt *time.Time `json:"lastLoginAt"`
}

func (s *Server) getCurrentUserOIDCIdentity(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r.Context())
	response := oidcIdentityStatusResponse{PasswordSet: user.HasPassword()}
	if s.oidc != nil {
		status, err := s.oidc.Status(r.Context(), user.ID)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		response.Enabled, response.DisplayName = true, s.oidc.DisplayName()
		response.Linked, response.LinkedAt, response.LastLoginAt = status.Linked, status.LinkedAt, status.LastLoginAt
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) startCurrentUserOIDCLink(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeError(w, r, http.StatusNotFound, "oidc_disabled", "OpenID Connect sign-in is not configured")
		return
	}
	user := userFromContext(r.Context())
	begin, err := s.oidc.Begin(r.Context(), constants.OIDCIntentLink, user.ID, oidcProfilePath)
	if err != nil {
		// Provider errors carry only a category and an HTTP status.
		s.logger.Warn("start OpenID Connect link", "error", err)
		writeError(w, r, http.StatusServiceUnavailable, "oidc_unavailable", "The OpenID Connect provider is unavailable")
		return
	}
	s.setOIDCBrowserCookie(w, begin.BrowserSecret)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"authorizationUrl": begin.AuthorizationURL})
}

func (s *Server) unlinkCurrentUserOIDCIdentity(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeError(w, r, http.StatusNotFound, "oidc_disabled", "OpenID Connect sign-in is not configured")
		return
	}
	user := userFromContext(r.Context())
	outcome, err := s.oidc.Unlink(r.Context(), user)
	// Revocations that committed before a failure are audited too; the link
	// itself stays until a retry finishes them.
	s.auditGroupSync(r, principalForUser(user), "oidc_unlink", outcome)
	switch {
	case errors.Is(err, identityapp.ErrOIDCPasswordRequired):
		writeError(w, r, http.StatusConflict, "password_required", "Ask an administrator for a password reset link before removing the only sign-in method")
		return
	case errors.Is(err, identityapp.ErrOIDCNotLinked):
		writeError(w, r, http.StatusNotFound, "not_found", "No OpenID Connect account is linked")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	_ = s.recordAudit(r, principalForUser(user), constants.AuditOIDCIdentityUnlinked, constants.AuditResourceUser, user.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

type oidcSettingsResponse struct {
	Enabled         bool     `json:"enabled"`
	DisplayName     string   `json:"displayName,omitempty"`
	Issuer          string   `json:"issuer,omitempty"`
	RedirectURI     string   `json:"redirectUri,omitempty"`
	GroupsClaim     string   `json:"groupsClaim,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	AutoCreateUsers bool     `json:"autoCreateUsers"`
	LinkedUsers     int      `json:"linkedUsers"`
}

func (s *Server) getOIDCSettings(w http.ResponseWriter, r *http.Request) {
	if !requireSystemAdmin(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		writeJSON(w, http.StatusOK, oidcSettingsResponse{})
		return
	}
	linked, err := s.oidc.LinkedUserCount(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, oidcSettingsResponse{
		Enabled: true, DisplayName: s.oidc.DisplayName(), Issuer: s.oidc.Issuer(),
		RedirectURI: s.oidcRedirectURI(), GroupsClaim: s.oidc.GroupsClaim(), Scopes: s.oidc.Scopes(),
		AutoCreateUsers: s.oidc.AutoCreateUsers(), LinkedUsers: linked,
	})
}

// OIDCRedirectURI is the callback URL to register with the provider.
func OIDCRedirectURI(publicURL string) string {
	return strings.TrimRight(publicURL, "/") + constants.OIDCCallbackPath
}

func (s *Server) oidcRedirectURI() string {
	return OIDCRedirectURI(s.publicURL.String())
}

type oidcGroupMappingProject struct {
	ID   foundation.ID `json:"id"`
	Slug string        `json:"slug"`
	Name string        `json:"name"`
}

type oidcGroupMappingResponse struct {
	ID        foundation.ID            `json:"id"`
	Group     string                   `json:"group"`
	Target    string                   `json:"target"`
	Project   *oidcGroupMappingProject `json:"project,omitempty"`
	Role      string                   `json:"role,omitempty"`
	CreatedAt time.Time                `json:"createdAt"`
}

func (s *Server) oidcGroupMappingResponse(r *http.Request, mapping identitydomain.OIDCGroupMapping) oidcGroupMappingResponse {
	response := oidcGroupMappingResponse{
		ID: mapping.ID, Group: mapping.Group, Target: mapping.Target,
		Role: mapping.ProjectRole, CreatedAt: mapping.CreatedAt,
	}
	if mapping.ProjectID != "" {
		// A mapping left by a deleted project is listed without its project
		// and grants nothing.
		if project, err := s.projects.FindByID(r.Context(), mapping.ProjectID); err == nil {
			response.Project = &oidcGroupMappingProject{ID: project.ID, Slug: project.Slug, Name: project.Name}
		}
	}
	return response
}

func (s *Server) listOIDCGroupMappings(w http.ResponseWriter, r *http.Request) {
	if !requireSystemAdmin(w, r) {
		return
	}
	if s.oidc == nil {
		writeJSON(w, http.StatusOK, []oidcGroupMappingResponse{})
		return
	}
	mappings, err := s.oidc.ListGroupMappings(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	response := make([]oidcGroupMappingResponse, 0, len(mappings))
	for _, mapping := range mappings {
		response = append(response, s.oidcGroupMappingResponse(r, mapping))
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) createOIDCGroupMapping(w http.ResponseWriter, r *http.Request) {
	if !requireSystemAdmin(w, r) {
		return
	}
	if s.oidc == nil {
		writeError(w, r, http.StatusNotFound, "oidc_disabled", "OpenID Connect sign-in is not configured")
		return
	}
	var input struct {
		Group   string `json:"group"`
		Target  string `json:"target"`
		Project string `json:"project"`
		Role    string `json:"role"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	var projectID foundation.ID
	if input.Target == constants.OIDCTargetProject {
		if input.Project == "" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "A project mapping requires a project and a role")
			return
		}
		project, err := s.projects.Find(r.Context(), input.Project)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, r, http.StatusNotFound, "not_found", "Project not found")
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		projectID = project.ID
	} else if input.Project != "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Only project mappings take a project and a role")
		return
	}
	change, err := s.oidc.CreateGroupMapping(r.Context(), input.Group, input.Target, projectID, input.Role)
	s.auditMappingChange(r, change)
	switch {
	case errors.Is(err, identityapp.ErrInvalidOIDCGroupMapping):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Group mapping is invalid")
		return
	case errors.Is(err, identitydomain.ErrOIDCGroupMappingExists):
		writeError(w, r, http.StatusConflict, "mapping_exists", "This group already has a mapping for that target")
		return
	case errors.Is(err, identitydomain.ErrOIDCGroupMappingLimit):
		writeError(w, r, http.StatusConflict, "mapping_limit", "The group mapping limit has been reached")
		return
	case errors.Is(err, identityapp.ErrOIDCSyncIncomplete):
		s.writeMappingSyncFailure(w, r, err)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	mapping := change.Mapping
	_ = s.recordAudit(r, principalForUser(userFromContext(r.Context())), constants.AuditOIDCGroupMappingCreated,
		constants.AuditResourceOIDCGroupMapping, mapping.ID, oidcMappingAuditMetadata(*mapping))
	writeJSON(w, http.StatusCreated, s.oidcGroupMappingResponse(r, *mapping))
}

func (s *Server) deleteOIDCGroupMapping(w http.ResponseWriter, r *http.Request) {
	if !requireSystemAdmin(w, r) {
		return
	}
	if s.oidc == nil {
		writeError(w, r, http.StatusNotFound, "oidc_disabled", "OpenID Connect sign-in is not configured")
		return
	}
	mappingID := chi.URLParam(r, "mappingId")
	if uuid.Validate(mappingID) != nil {
		writeError(w, r, http.StatusNotFound, "not_found", "Group mapping not found")
		return
	}
	change, err := s.oidc.DeleteGroupMapping(r.Context(), foundation.ID(mappingID))
	s.auditMappingChange(r, change)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, r, http.StatusNotFound, "not_found", "Group mapping not found")
		return
	case errors.Is(err, identityapp.ErrOIDCSyncIncomplete):
		s.writeMappingSyncFailure(w, r, err)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	mapping := change.Mapping
	_ = s.recordAudit(r, principalForUser(userFromContext(r.Context())), constants.AuditOIDCGroupMappingDeleted,
		constants.AuditResourceOIDCGroupMapping, mapping.ID, oidcMappingAuditMetadata(*mapping))
	w.WriteHeader(http.StatusNoContent)
}

func oidcMappingAuditMetadata(mapping identitydomain.OIDCGroupMapping) map[string]any {
	metadata := map[string]any{"group": mapping.Group, "target": mapping.Target}
	if mapping.ProjectID != "" {
		metadata["projectId"] = mapping.ProjectID.String()
		metadata["role"] = mapping.ProjectRole
	}
	return metadata
}

// safeRedirectPath accepts only a relative application path, so the sign-in
// redirect can never leave Grom or land on an API endpoint.
func safeRedirectPath(raw string) string {
	if raw == "" || len(raw) > constants.MaxOIDCRedirectLength || raw[0] != '/' {
		return ""
	}
	// "//host" and "/\\host" are protocol-relative URLs to another origin.
	if len(raw) > 1 && (raw[1] == '/' || raw[1] == '\\') {
		return ""
	}
	if strings.ContainsAny(raw, "\\") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil {
		return ""
	}
	for _, reserved := range []string{"/api/", "/auth/", "/v2/", constants.MCPPath, oidcSignInPath} {
		if parsed.Path == strings.TrimSuffix(reserved, "/") || strings.HasPrefix(parsed.Path, reserved) {
			return ""
		}
	}
	return raw
}

func boundedQuery(value string, limit int) string {
	if len(value) > limit {
		return ""
	}
	return value
}
