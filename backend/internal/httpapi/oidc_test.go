package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	auditapp "github.com/jfxdev/grom/backend/internal/audit/application"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identitydomain "github.com/jfxdev/grom/backend/internal/identity/domain"
	identityoidc "github.com/jfxdev/grom/backend/internal/identity/infrastructure/oidc"
	identitystore "github.com/jfxdev/grom/backend/internal/identity/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	projectdomain "github.com/jfxdev/grom/backend/internal/projects/domain"
	projectstore "github.com/jfxdev/grom/backend/internal/projects/infrastructure/persistence/bun"
)

// fakeIdentityProvider is a minimal OpenID Connect provider: discovery, JWKS,
// a PKCE-checking token endpoint, and userinfo. Each authorization is answered
// with the claims queued by the test.
type fakeIdentityProvider struct {
	t        *testing.T
	server   *httptest.Server
	key      *rsa.PrivateKey
	clientID string

	mu       sync.Mutex
	codes    map[string]fakeAuthorization
	userinfo map[string]map[string]any
	issued   int
	// userinfoOnly lists claims served only by userinfo, never in the ID token.
	userinfoOnly []string
}

type fakeAuthorization struct {
	claims    map[string]any
	nonce     string
	challenge string
}

func newFakeIdentityProvider(t *testing.T) *fakeIdentityProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeIdentityProvider{t: t, key: key, clientID: "grom", codes: map[string]fakeAuthorization{}, userinfo: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		issuer := provider.server.URL
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
			"userinfo_endpoint": issuer + "/userinfo", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "test", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", provider.token)
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		provider.mu.Lock()
		claims, ok := provider.userinfo[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		provider.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(claims)
	})
	provider.server = httptest.NewServer(mux)
	t.Cleanup(provider.server.Close)
	return provider
}

func (p *fakeIdentityProvider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	authorization, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	p.mu.Unlock()
	verifierDigest := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || base64.RawURLEncoding.EncodeToString(verifierDigest[:]) != authorization.challenge {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		return
	}
	claims := jwt.MapClaims{
		"iss": p.server.URL, "aud": p.clientID, "iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Minute).Unix(), "nonce": authorization.nonce,
	}
	accessToken := "access-" + foundation.NewID().String()
	p.mu.Lock()
	hidden := map[string]bool{}
	for _, name := range p.userinfoOnly {
		hidden[name] = true
	}
	p.userinfo[accessToken] = map[string]any{"sub": authorization.claims["sub"]}
	for key, value := range authorization.claims {
		p.userinfo[accessToken][key] = value
		if !hidden[key] {
			claims[key] = value
		}
	}
	p.mu.Unlock()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "test"
	signed, err := token.SignedString(p.key)
	if err != nil {
		p.t.Error(err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": accessToken, "token_type": "Bearer", "expires_in": 60, "id_token": signed,
	})
}

// authorize plays the provider's sign-in page: it reads the authorization
// request Grom produced and issues a code for the given claims.
func (p *fakeIdentityProvider) authorize(t *testing.T, location string, claims map[string]any) (state, code string) {
	t.Helper()
	parsed, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, p.server.URL+"/authorize") {
		t.Fatalf("unexpected authorization redirect %q", location)
	}
	query := parsed.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" || query.Get("nonce") == "" {
		t.Fatalf("authorization request lacks PKCE or nonce: %q", location)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.issued++
	code = "code-" + foundation.NewID().String()
	p.codes[code] = fakeAuthorization{claims: claims, nonce: query.Get("nonce"), challenge: query.Get("code_challenge")}
	return query.Get("state"), code
}

type oidcHarness struct {
	server   *Server
	router   http.Handler
	identity *identityapp.Service
	oidc     *identityapp.OIDCService
	projects *projectapp.Service
	idp      *fakeIdentityProvider
	audit    *serverTestAuditStore
	admin    *identitydomain.User
	repo     *identitystore.Repository
	syncer   *switchableMembershipSyncer
}

// switchableMembershipSyncer lets a test make project membership syncs fail.
type switchableMembershipSyncer struct {
	inner identityapp.GroupMembershipSyncer
	fail  atomic.Bool
}

func (s *switchableMembershipSyncer) SyncGroupMemberships(ctx context.Context, principal foundation.PrincipalRef, desired []foundation.ProjectRoleGrant) (foundation.MembershipSyncResult, error) {
	if s.fail.Load() {
		return foundation.MembershipSyncResult{}, errors.New("membership store unavailable")
	}
	return s.inner.SyncGroupMemberships(ctx, principal, desired)
}

func newOIDCHarness(t *testing.T, autoCreate bool) *oidcHarness {
	t.Helper()
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://file:httpapi-oidc-"+foundation.NewID().String()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, time.Second, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	repository := identitystore.New(db)
	identity := identityapp.New(repository, time.Hour)
	if err := identity.BootstrapAdmin(ctx, "admin@example.com", "admin", "secret-password"); err != nil {
		t.Fatal(err)
	}
	_, admin, err := identity.Login(ctx, "admin@example.com", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	projects := projectapp.New(projectstore.New(db))
	idp := newFakeIdentityProvider(t)
	provider, err := identityoidc.New(identityoidc.Config{
		Issuer: idp.server.URL, ClientID: idp.clientID, RedirectURL: "https://grom.example/auth/oidc/callback",
		Scopes: []string{"openid", "email", "profile", "groups"}, GroupsClaim: "groups",
	})
	if err != nil {
		t.Fatal(err)
	}
	syncer := &switchableMembershipSyncer{inner: projects}
	oidc := identityapp.NewOIDCService(identity, repository, provider, syncer, identityapp.OIDCOptions{
		DisplayName: "Pocket ID", AutoCreateUsers: autoCreate, GroupsClaim: "groups",
	})
	audit := &serverTestAuditStore{}
	server := &Server{
		identity: identity, audit: auditapp.New(audit), projects: projects, oidc: oidc,
		publicURL:       &url.URL{Scheme: "https", Host: "grom.example"},
		logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		maintenance:     maintenance.New(),
		loginLimiter:    newAuthenticationFailureLimiter(SecurityOptions{AuthFailureLimit: 50, AuthFailureWindow: time.Minute, AuthBlockDuration: time.Minute}),
		registryLimiter: newAuthenticationFailureLimiter(SecurityOptions{AuthFailureLimit: 50, AuthFailureWindow: time.Minute, AuthBlockDuration: time.Minute}),
	}
	server.router = server.routes()
	return &oidcHarness{
		server: server, router: server.router, identity: identity, oidc: oidc, projects: projects,
		idp: idp, audit: audit, admin: admin, repo: repository, syncer: syncer,
	}
}

func (h *oidcHarness) do(t *testing.T, method, target string, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, "https://grom.example"+target, reader)
	if method != http.MethodGet {
		request.Header.Set("Origin", "https://grom.example")
		request.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range cookies {
		if cookie != nil {
			request.AddCookie(cookie)
		}
	}
	response := httptest.NewRecorder()
	h.router.ServeHTTP(response, request)
	return response
}

func responseCookie(response *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name && cookie.MaxAge >= 0 && cookie.Value != "" {
			return cookie
		}
	}
	return nil
}

// signIn runs a complete OpenID Connect sign-in and returns the callback
// response.
func (h *oidcHarness) signIn(t *testing.T, claims map[string]any, extra ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	start := h.do(t, http.MethodGet, "/auth/oidc/login?redirect=/projects/team", "", extra...)
	if start.Code != http.StatusFound {
		t.Fatalf("start sign-in: %d %s", start.Code, start.Body.String())
	}
	browser := responseCookie(start, constants.OIDCBrowserCookieName)
	if browser == nil || !browser.HttpOnly || browser.Path != "/auth/oidc" {
		t.Fatalf("browser binding cookie = %#v", browser)
	}
	state, code := h.idp.authorize(t, start.Header().Get("Location"), claims)
	return h.do(t, http.MethodGet, "/auth/oidc/callback?state="+url.QueryEscape(state)+"&code="+url.QueryEscape(code), "",
		append([]*http.Cookie{browser}, extra...)...)
}

func (h *oidcHarness) sessionUser(t *testing.T, response *httptest.ResponseRecorder) *identitydomain.User {
	t.Helper()
	cookie := responseCookie(response, constants.SessionCookieName)
	if cookie == nil {
		t.Fatalf("no session cookie; status %d location %q", response.Code, response.Header().Get("Location"))
	}
	user, err := h.identity.AuthenticateSession(context.Background(), cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func (h *oidcHarness) adminSession(t *testing.T) *http.Cookie {
	t.Helper()
	raw, _, err := h.identity.Login(context.Background(), "admin@example.com", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: constants.SessionCookieName, Value: raw}
}

func (h *oidcHarness) hasAudit(action, metadataFragment string) bool {
	h.audit.mu.Lock()
	defer h.audit.mu.Unlock()
	for _, event := range h.audit.events {
		if event.Action == action && strings.Contains(event.MetadataJSON, metadataFragment) {
			return true
		}
	}
	return false
}

func assertRedirect(t *testing.T, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	if response.Code != http.StatusFound || response.Header().Get("Location") != want {
		t.Fatalf("redirect = %d %q, want %q (%s)", response.Code, response.Header().Get("Location"), want, response.Body.String())
	}
}

func TestOIDCBootstrapAdministratorSignsInByVerifiedEmail(t *testing.T) {
	h := newOIDCHarness(t, false)
	claims := map[string]any{"sub": "admin-subject", "email": "Admin@Example.com", "email_verified": true}

	response := h.signIn(t, claims)

	assertRedirect(t, response, "/projects/team")
	user := h.sessionUser(t, response)
	if user.ID != h.admin.ID || !user.SystemAdmin {
		t.Fatalf("signed in as %#v, want the bootstrap administrator", user)
	}
	if !h.hasAudit(constants.AuditOIDCIdentityLinked, `"via":"email"`) || !h.hasAudit(constants.AuditLoginSucceeded, `"method":"oidc"`) {
		t.Fatal("link and sign-in were not audited")
	}
	// A later sign-in matches the subject, even after the provider email changes.
	claims["email"] = "someone-else@example.com"
	claims["email_verified"] = false
	if again := h.sessionUser(t, h.signIn(t, claims)); again.ID != h.admin.ID {
		t.Fatalf("second sign-in resolved %s", again.ID)
	}
	// Password sign-in keeps working as a break-glass path.
	if _, _, err := h.identity.Login(context.Background(), "admin@example.com", "secret-password"); err != nil {
		t.Fatal(err)
	}
}

func TestOIDCAdministratorLinksFromProfileWhenTheProviderEmailDiffers(t *testing.T) {
	h := newOIDCHarness(t, false)
	claims := map[string]any{"sub": "pocket-admin", "email": "me@pocket.example", "email_verified": false}

	refused := h.signIn(t, claims)
	assertRedirect(t, refused, "/signin?oidc_error=email_unverified")
	if responseCookie(refused, constants.SessionCookieName) != nil {
		t.Fatal("a refused sign-in created a session")
	}

	session := h.adminSession(t)
	start := h.do(t, http.MethodPost, "/api/v1/me/oidc-identity/link", "", session)
	if start.Code != http.StatusOK {
		t.Fatalf("start link: %d %s", start.Code, start.Body.String())
	}
	var authorization struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}
	if err := json.Unmarshal(start.Body.Bytes(), &authorization); err != nil {
		t.Fatal(err)
	}
	state, code := h.idp.authorize(t, authorization.AuthorizationURL, claims)
	browser := responseCookie(start, constants.OIDCBrowserCookieName)
	linked := h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&code="+code, "", browser, session)
	assertRedirect(t, linked, "/profile?oidc=linked")

	signedIn := h.signIn(t, claims)
	assertRedirect(t, signedIn, "/projects/team")
	if user := h.sessionUser(t, signedIn); user.ID != h.admin.ID || !user.SystemAdmin {
		t.Fatalf("linked sign-in resolved %#v", user)
	}

	status := h.do(t, http.MethodGet, "/api/v1/me/oidc-identity", "", session)
	if !strings.Contains(status.Body.String(), `"linked":true`) || !strings.Contains(status.Body.String(), `"passwordSet":true`) {
		t.Fatalf("status = %s", status.Body.String())
	}
}

// linkAdministrator links the bootstrap administrator from the profile.
func (h *oidcHarness) linkAdministrator(t *testing.T, session *http.Cookie, claims map[string]any) {
	t.Helper()
	start := h.do(t, http.MethodPost, "/api/v1/me/oidc-identity/link", "", session)
	if start.Code != http.StatusOK {
		t.Fatalf("start link: %d %s", start.Code, start.Body.String())
	}
	var authorization struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}
	if err := json.Unmarshal(start.Body.Bytes(), &authorization); err != nil {
		t.Fatal(err)
	}
	state, code := h.idp.authorize(t, authorization.AuthorizationURL, claims)
	browser := responseCookie(start, constants.OIDCBrowserCookieName)
	assertRedirect(t, h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&code="+code, "", browser, session), "/profile?oidc=linked")
}

func (h *oidcHarness) mappingCount(t *testing.T, session *http.Cookie) int {
	t.Helper()
	var listed []json.RawMessage
	response := h.do(t, http.MethodGet, "/api/v1/settings/oidc/group-mappings", "", session)
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatalf("list mappings: %s", response.Body.String())
	}
	return len(listed)
}

func TestOIDCMappingChangesAreNotCommittedWhenLinkedUsersCannotBeUpdated(t *testing.T) {
	h := newOIDCHarness(t, true)
	ctx := context.Background()
	adminRef := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: h.admin.ID}
	if _, err := h.projects.Create(ctx, adminRef, true, "Team", "team", "", ""); err != nil {
		t.Fatal(err)
	}
	session := h.adminSession(t)
	created := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"grom-admins","target":"administrator"}`, session)
	if created.Code != http.StatusCreated {
		t.Fatal(created.Body.String())
	}
	var adminMapping struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &adminMapping); err != nil {
		t.Fatal(err)
	}
	claims := map[string]any{"sub": "ops", "email": "ops@example.com", "email_verified": true, "groups": []string{"grom-admins", "devs"}}
	ops := h.sessionUser(t, h.signIn(t, claims))
	if !ops.SystemAdmin {
		t.Fatal("the administrator group did not grant the role")
	}

	h.syncer.fail.Store(true)
	failedCreate := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"devs","target":"project","project":"team","role":"writer"}`, session)
	if failedCreate.Code != http.StatusServiceUnavailable || !strings.Contains(failedCreate.Body.String(), "oidc_sync_incomplete") {
		t.Fatalf("create during a sync failure = %d %s", failedCreate.Code, failedCreate.Body.String())
	}
	failedDelete := h.do(t, http.MethodDelete, "/api/v1/settings/oidc/group-mappings/"+adminMapping.ID, "", session)
	if failedDelete.Code != http.StatusServiceUnavailable {
		t.Fatalf("delete during a sync failure = %d %s", failedDelete.Code, failedDelete.Body.String())
	}
	if count := h.mappingCount(t, session); count != 1 {
		t.Fatalf("a failed change was committed: %d mappings", count)
	}
	// The administrator role revoked before the membership failure is restored
	// for the mapping that remains, and both changes are audited.
	if current, _ := h.identity.FindUser(ctx, ops.ID); !current.SystemAdmin {
		t.Fatal("a failed mapping deletion left the user without the role the stored mapping grants")
	}
	if !h.hasAudit(constants.AuditUserSystemRoleRevoked, `"trigger":"mapping_change"`) ||
		!h.hasAudit(constants.AuditUserPromotedToSystemAdmin, `"trigger":"mapping_change"`) {
		t.Fatal("the reverted changes were not audited")
	}

	// Retrying after the failure completes both changes.
	h.syncer.fail.Store(false)
	if retried := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"devs","target":"project","project":"team","role":"writer"}`, session); retried.Code != http.StatusCreated {
		t.Fatalf("retried create = %d %s", retried.Code, retried.Body.String())
	}
	if retried := h.do(t, http.MethodDelete, "/api/v1/settings/oidc/group-mappings/"+adminMapping.ID, "", session); retried.Code != http.StatusNoContent {
		t.Fatalf("retried delete = %d %s", retried.Code, retried.Body.String())
	}
	if current, _ := h.identity.FindUser(ctx, ops.ID); current.SystemAdmin {
		t.Fatal("the retried deletion kept the administrator role")
	}
	memberships, _ := h.projects.ListMemberships(ctx, adminRef, true, "team")
	assertMembership(t, memberships, ops.ID, constants.RoleWriter, constants.GrantSourceOIDCGroup)
}

func TestOIDCUnlinkKeepsTheLinkUntilGroupGrantsAreRevoked(t *testing.T) {
	h := newOIDCHarness(t, false)
	ctx := context.Background()
	adminRef := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: h.admin.ID}
	session := h.adminSession(t)
	// Creating a project gives the administrator a manual Admin membership,
	// which groups never touch; remove it so the group grant applies.
	if _, err := h.projects.Create(ctx, adminRef, true, "Other", "other", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.projects.DeleteMembership(ctx, adminRef, true, "other", adminRef); err != nil {
		t.Fatal(err)
	}
	if response := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"devs","target":"project","project":"other","role":"reader"}`, session); response.Code != http.StatusCreated {
		t.Fatal(response.Body.String())
	}
	h.linkAdministrator(t, session, map[string]any{"sub": "pocket-admin", "email": "admin@example.com", "email_verified": true, "groups": []string{"devs"}})
	memberships, _ := h.projects.ListMemberships(ctx, adminRef, true, "other")
	assertMembership(t, memberships, h.admin.ID, constants.RoleReader, constants.GrantSourceOIDCGroup)

	h.syncer.fail.Store(true)
	if failed := h.do(t, http.MethodDelete, "/api/v1/me/oidc-identity", "", session); failed.Code != http.StatusInternalServerError {
		t.Fatalf("unlink during a sync failure = %d %s", failed.Code, failed.Body.String())
	}
	if status := h.do(t, http.MethodGet, "/api/v1/me/oidc-identity", "", session); !strings.Contains(status.Body.String(), `"linked":true`) {
		t.Fatalf("a failed unlink removed the link: %s", status.Body.String())
	}

	h.syncer.fail.Store(false)
	if retried := h.do(t, http.MethodDelete, "/api/v1/me/oidc-identity", "", session); retried.Code != http.StatusNoContent {
		t.Fatalf("retried unlink = %d %s", retried.Code, retried.Body.String())
	}
	memberships, _ = h.projects.ListMemberships(ctx, adminRef, true, "other")
	assertNoMembership(t, memberships, h.admin.ID)
	if status := h.do(t, http.MethodGet, "/api/v1/me/oidc-identity", "", session); !strings.Contains(status.Body.String(), `"linked":false`) {
		t.Fatalf("status after unlink = %s", status.Body.String())
	}
	if !h.hasAudit(constants.AuditOIDCIdentityUnlinked, "") || !h.hasAudit(constants.AuditMembershipRemoved, `"trigger":"oidc_unlink"`) {
		t.Fatal("the unlink was not audited")
	}
}

func TestOIDCLinkCallbackRequiresTheSameSignedInUser(t *testing.T) {
	h := newOIDCHarness(t, false)
	session := h.adminSession(t)
	start := h.do(t, http.MethodPost, "/api/v1/me/oidc-identity/link", "", session)
	var authorization struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}
	_ = json.Unmarshal(start.Body.Bytes(), &authorization)
	state, code := h.idp.authorize(t, authorization.AuthorizationURL, map[string]any{"sub": "attacker"})

	response := h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&code="+code, "",
		responseCookie(start, constants.OIDCBrowserCookieName))

	assertRedirect(t, response, "/profile?oidc_error=session_mismatch")
	if _, err := h.repo.FindOIDCIdentity(context.Background(), h.idp.server.URL, "attacker"); err == nil {
		t.Fatal("a link was created without the user's session")
	}
}

func TestOIDCCallbackRejectsForeignBrowsersReplaysAndProviderErrors(t *testing.T) {
	h := newOIDCHarness(t, false)
	claims := map[string]any{"sub": "admin-subject", "email": "admin@example.com", "email_verified": true}

	start := h.do(t, http.MethodGet, "/auth/oidc/login", "")
	state, code := h.idp.authorize(t, start.Header().Get("Location"), claims)
	stolen := h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&code="+code, "",
		&http.Cookie{Name: constants.OIDCBrowserCookieName, Value: "another-browser"})
	assertRedirect(t, stolen, "/signin?oidc_error=invalid_request")
	// The attempt is single use: the legitimate browser cannot replay it either.
	replay := h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&code="+code, "",
		responseCookie(start, constants.OIDCBrowserCookieName))
	assertRedirect(t, replay, "/signin?oidc_error=invalid_request")

	start = h.do(t, http.MethodGet, "/auth/oidc/login", "")
	state, _ = h.idp.authorize(t, start.Header().Get("Location"), claims)
	denied := h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&error=access_denied", "",
		responseCookie(start, constants.OIDCBrowserCookieName))
	assertRedirect(t, denied, "/signin?oidc_error=access_denied")

	start = h.do(t, http.MethodGet, "/auth/oidc/login", "")
	state, _ = h.idp.authorize(t, start.Header().Get("Location"), claims)
	forged := h.do(t, http.MethodGet, "/auth/oidc/callback?state="+state+"&code=not-issued", "",
		responseCookie(start, constants.OIDCBrowserCookieName))
	assertRedirect(t, forged, "/signin?oidc_error=provider_error")
	if !h.hasAudit(constants.AuditLoginFailed, `"reason":"oidc_provider_error"`) {
		t.Fatal("the provider failure was not audited")
	}
}

func TestOIDCUnknownUserIsRefusedUnlessAutoCreationIsEnabled(t *testing.T) {
	claims := map[string]any{"sub": "new-user", "email": "dev@example.com", "email_verified": true, "preferred_username": "Dev User"}

	refused := newOIDCHarness(t, false).signIn(t, claims)
	assertRedirect(t, refused, "/signin?oidc_error=not_linked")

	h := newOIDCHarness(t, true)
	created := h.signIn(t, claims)
	assertRedirect(t, created, "/projects/team")
	user := h.sessionUser(t, created)
	if user.Email != "dev@example.com" || user.Username != "devuser" || user.SystemAdmin || user.SystemViewer || user.HasPassword() {
		t.Fatalf("created user = %#v", user)
	}
	if _, _, err := h.identity.Login(context.Background(), "dev@example.com", ""); err == nil {
		t.Fatal("an account without a password accepted password sign-in")
	}
	if !h.hasAudit(constants.AuditUserCreated, `"source":"oidc"`) {
		t.Fatal("account creation was not audited")
	}
	session := responseCookie(created, constants.SessionCookieName)
	if unlink := h.do(t, http.MethodDelete, "/api/v1/me/oidc-identity", "", session); unlink.Code != http.StatusConflict {
		t.Fatalf("unlinking the only sign-in method returned %d", unlink.Code)
	}
}

func TestOIDCGroupMappingsGrantAndRevokeOnlyWhatTheyGranted(t *testing.T) {
	h := newOIDCHarness(t, true)
	ctx := context.Background()
	adminRef := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: h.admin.ID}
	if _, err := h.projects.Create(ctx, adminRef, true, "Team", "team", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Create(ctx, adminRef, true, "Manual", "manual", "", ""); err != nil {
		t.Fatal(err)
	}
	session := h.adminSession(t)
	for _, body := range []string{
		`{"group":"grom-admins","target":"administrator"}`,
		`{"group":"devs","target":"project","project":"team","role":"writer"}`,
		`{"group":"leads","target":"project","project":"team","role":"admin"}`,
		`{"group":"devs","target":"project","project":"manual","role":"admin"}`,
	} {
		if response := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", body, session); response.Code != http.StatusCreated {
			t.Fatalf("create mapping %s: %d %s", body, response.Code, response.Body.String())
		}
	}
	if duplicate := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"devs","target":"project","project":"team","role":"reader"}`, session); duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate mapping returned %d", duplicate.Code)
	}
	for _, invalid := range []string{
		`{"group":"x","target":"project","project":"missing","role":"reader"}`,
		`{"group":"x","target":"administrator","project":"team"}`,
		`{"group":"","target":"viewer"}`,
		`{"group":"x","target":"owner"}`,
		`{"group":"x","target":"viewer","extra":true}`,
	} {
		if response := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", invalid, session); response.Code < 400 || response.Code >= 500 {
			t.Fatalf("invalid mapping %s returned %d", invalid, response.Code)
		}
	}

	claims := map[string]any{"sub": "dev", "email": "dev@example.com", "email_verified": true, "groups": []string{"devs", "leads"}}
	dev := h.sessionUser(t, h.signIn(t, claims))
	devRef := foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: dev.ID}
	// An administrator gives the developer a manual Reader role in "manual".
	if err := h.projects.SetMembership(ctx, adminRef, true, "manual", devRef, constants.RoleReader); err != nil {
		t.Fatal(err)
	}
	h.sessionUser(t, h.signIn(t, claims))
	memberships, err := h.projects.ListMemberships(ctx, adminRef, true, "team")
	if err != nil {
		t.Fatal(err)
	}
	assertMembership(t, memberships, dev.ID, constants.RoleAdmin, constants.GrantSourceOIDCGroup)
	manualMemberships, _ := h.projects.ListMemberships(ctx, adminRef, true, "manual")
	assertMembership(t, manualMemberships, dev.ID, constants.RoleReader, constants.GrantSourceManual)

	// Leaving "leads" lowers the group role; leaving every group revokes it.
	claims["groups"] = []string{"devs"}
	h.signIn(t, claims)
	memberships, _ = h.projects.ListMemberships(ctx, adminRef, true, "team")
	assertMembership(t, memberships, dev.ID, constants.RoleWriter, constants.GrantSourceOIDCGroup)
	claims["groups"] = []string{}
	h.signIn(t, claims)
	memberships, _ = h.projects.ListMemberships(ctx, adminRef, true, "team")
	assertNoMembership(t, memberships, dev.ID)
	manualMemberships, _ = h.projects.ListMemberships(ctx, adminRef, true, "manual")
	assertMembership(t, manualMemberships, dev.ID, constants.RoleReader, constants.GrantSourceManual)
	if !h.hasAudit(constants.AuditMembershipRemoved, `"source":"oidc_group"`) {
		t.Fatal("the group revocation was not audited")
	}

	// Administrator role from a group follows the group, and a mapping change
	// applies to linked users immediately.
	claims["groups"] = []string{"grom-admins"}
	if promoted := h.sessionUser(t, h.signIn(t, claims)); !promoted.SystemAdmin {
		t.Fatal("the administrator group did not grant the administrator role")
	}
	mappings := h.do(t, http.MethodGet, "/api/v1/settings/oidc/group-mappings", "", session)
	var listed []struct {
		ID     string `json:"id"`
		Group  string `json:"group"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(mappings.Body.Bytes(), &listed); err != nil || len(listed) != 4 {
		t.Fatalf("listed mappings = %s", mappings.Body.String())
	}
	for _, mapping := range listed {
		if mapping.Target == constants.OIDCTargetAdministrator {
			if response := h.do(t, http.MethodDelete, "/api/v1/settings/oidc/group-mappings/"+mapping.ID, "", session); response.Code != http.StatusNoContent {
				t.Fatalf("delete mapping: %d", response.Code)
			}
		}
	}
	demoted, err := h.identity.FindUser(ctx, dev.ID)
	if err != nil || demoted.SystemAdmin {
		t.Fatalf("deleting the mapping kept the administrator role: %#v %v", demoted, err)
	}
	if !h.hasAudit(constants.AuditUserSystemRoleRevoked, `"trigger":"mapping_change"`) {
		t.Fatal("the role revocation was not audited")
	}
	// The bootstrap administrator's manual role is never touched by groups.
	if admin, _ := h.identity.FindUser(ctx, h.admin.ID); !admin.SystemAdmin {
		t.Fatal("the manual administrator lost the role")
	}
}

func TestOIDCGroupSyncKeepsTheLastActiveAdministrator(t *testing.T) {
	h := newOIDCHarness(t, true)
	ctx := context.Background()
	session := h.adminSession(t)
	if response := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"grom-admins","target":"administrator"}`, session); response.Code != http.StatusCreated {
		t.Fatal(response.Body.String())
	}
	claims := map[string]any{"sub": "ops", "email": "ops@example.com", "email_verified": true, "groups": []string{"grom-admins"}}
	ops := h.sessionUser(t, h.signIn(t, claims))
	if err := h.identity.DisableUser(ctx, h.admin.ID); err != nil {
		t.Fatal(err)
	}

	claims["groups"] = []string{}
	response := h.signIn(t, claims)

	if user := h.sessionUser(t, response); user.ID != ops.ID || !user.SystemAdmin {
		t.Fatal("the last active administrator was demoted by a group sync")
	}
}

func TestOIDCDisabledEndpointsAndDeploymentAdvertisement(t *testing.T) {
	h := newOIDCHarness(t, false)
	if body := h.do(t, http.MethodGet, "/api/v1/deployment", "").Body.String(); !strings.Contains(body, `"displayName":"Pocket ID"`) {
		t.Fatalf("deployment = %s", body)
	}
	settings := h.do(t, http.MethodGet, "/api/v1/settings/oidc", "", h.adminSession(t)).Body.String()
	if !strings.Contains(settings, `"redirectUri":"https://grom.example/auth/oidc/callback"`) || strings.Contains(strings.ToLower(settings), "secret") {
		t.Fatalf("settings = %s", settings)
	}

	h.server.oidc = nil
	h.server.router = h.server.routes()
	for _, target := range []string{"/auth/oidc/login", "/auth/oidc/callback?state=x&code=y"} {
		if response := h.do(t, http.MethodGet, target, ""); response.Code != http.StatusNotFound {
			t.Fatalf("%s with OpenID Connect disabled returned %d", target, response.Code)
		}
	}
	if body := h.do(t, http.MethodGet, "/api/v1/deployment", "").Body.String(); strings.Contains(body, "oidc") {
		t.Fatalf("deployment advertised a disabled provider: %s", body)
	}
}

func TestOIDCMaintenanceDrainsSignIn(t *testing.T) {
	h := newOIDCHarness(t, false)
	release, err := h.server.maintenance.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if response := h.do(t, http.MethodGet, "/auth/oidc/login", ""); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("sign-in during maintenance returned %d", response.Code)
	}
}

func TestSafeRedirectPath(t *testing.T) {
	for raw, want := range map[string]string{
		"/projects/team?tab=members":   "/projects/team?tab=members",
		"":                             "",
		"projects":                     "",
		"//evil.example/path":          "",
		"/\\evil.example":              "",
		"/\\":                          "",
		"//":                           "",
		"/":                            "/",
		"https://evil.example":         "",
		"/api/v1/session":              "",
		"/auth/oidc/login":             "",
		"/signin":                      "",
		"/mcp":                         "",
		"/projects\n":                  "",
		"/" + strings.Repeat("a", 600): "",
	} {
		if got := safeRedirectPath(raw); got != want {
			t.Errorf("safeRedirectPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

type projectMembership = projectdomain.Membership

func assertMembership(t *testing.T, memberships []projectMembership, userID foundation.ID, role, source string) {
	t.Helper()
	for _, membership := range memberships {
		if membership.PrincipalID == userID {
			if membership.Role != role || membership.Source != source {
				t.Fatalf("membership = %s/%s, want %s/%s", membership.Role, membership.Source, role, source)
			}
			return
		}
	}
	t.Fatalf("user %s has no membership", userID)
}

func assertNoMembership(t *testing.T, memberships []projectMembership, userID foundation.ID) {
	t.Helper()
	for _, membership := range memberships {
		if membership.PrincipalID == userID {
			t.Fatalf("user %s still has a %s membership", userID, membership.Role)
		}
	}
}

func TestOIDCReadsGroupsFromUserinfoWhenTheIDTokenOmitsThem(t *testing.T) {
	h := newOIDCHarness(t, true)
	h.idp.userinfoOnly = []string{"groups"}
	if response := h.do(t, http.MethodPost, "/api/v1/settings/oidc/group-mappings", `{"group":"auditors","target":"viewer"}`, h.adminSession(t)); response.Code != http.StatusCreated {
		t.Fatal(response.Body.String())
	}

	user := h.sessionUser(t, h.signIn(t, map[string]any{
		"sub": "auditor", "email": "auditor@example.com", "email_verified": "true", "groups": []string{"auditors"},
	}))

	if !user.SystemViewer || user.SystemAdmin {
		t.Fatalf("userinfo groups were not applied: %#v", user)
	}
}
