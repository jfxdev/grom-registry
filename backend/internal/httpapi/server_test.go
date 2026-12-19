package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	auditapp "github.com/jfxdev/grom/backend/internal/audit/application"
	auditdomain "github.com/jfxdev/grom/backend/internal/audit/domain"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identitydomain "github.com/jfxdev/grom/backend/internal/identity/domain"
	identitystore "github.com/jfxdev/grom/backend/internal/identity/infrastructure/persistence/bun"
	platformbackup "github.com/jfxdev/grom/backend/internal/platform/backup"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	projectdomain "github.com/jfxdev/grom/backend/internal/projects/domain"
	projectstore "github.com/jfxdev/grom/backend/internal/projects/infrastructure/persistence/bun"
)

type serverTestProjectRepository struct {
	projectdomain.Repository
	project *projectdomain.Project
	deleted bool
}

func TestNewRejectsUnsupportedOperationalDatabase(t *testing.T) {
	_, err := New(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "", false, false, "", false,
		SecurityOptions{AuthFailureLimit: 1, AuthFailureWindow: time.Second, AuthBlockDuration: time.Second},
		OperationalOptions{Database: "unsupported"},
	)
	if err == nil || !strings.Contains(err.Error(), "operational database") {
		t.Fatalf("expected unsupported database rejection, got %v", err)
	}
}

type serverTestProjectDeletionGuard struct{}

func (serverTestProjectDeletionGuard) ProjectHasRepositories(context.Context, foundation.ID) (bool, error) {
	return false, nil
}

type missingServerProjectRepository struct{ projectdomain.Repository }

func (missingServerProjectRepository) FindProjectBySlug(context.Context, string) (*projectdomain.Project, error) {
	return nil, sql.ErrNoRows
}

type serverTestAuditStore struct {
	mu     sync.Mutex
	events []*auditdomain.Event
	err    error
}

func (store *serverTestAuditStore) Record(_ context.Context, event *auditdomain.Event) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.err == nil {
		store.events = append(store.events, event)
	}
	return store.err
}

func (store *serverTestAuditStore) RecordOnce(ctx context.Context, event *auditdomain.Event) error {
	return store.Record(ctx, event)
}

type serverTestBackupAgent struct {
	mu               sync.Mutex
	available        bool
	summaries        []platformbackup.Summary
	listErr          error
	createErr        error
	deleteErr        error
	downloadErr      error
	downloadResponse *http.Response
	deleteCalls      int
	createStarted    chan struct{}
	createRelease    chan struct{}
}

func (agent *serverTestBackupAgent) List(context.Context) ([]platformbackup.Summary, error) {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	return append([]platformbackup.Summary(nil), agent.summaries...), agent.listErr
}

func (agent *serverTestBackupAgent) Create(context.Context, platformbackup.AgentCreateRequest) (platformbackup.Summary, error) {
	if agent.createStarted != nil {
		select {
		case agent.createStarted <- struct{}{}:
		default:
		}
	}
	if agent.createRelease != nil {
		<-agent.createRelease
	}
	return platformbackup.Summary{BackupID: foundation.NewID().String(), GromVersion: "test"}, agent.createErr
}

func (agent *serverTestBackupAgent) Download(context.Context, string) (*http.Response, error) {
	if agent.downloadErr != nil {
		return nil, agent.downloadErr
	}
	return agent.downloadResponse, nil
}

func (agent *serverTestBackupAgent) Delete(context.Context, string) error {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	agent.deleteCalls++
	return agent.deleteErr
}

func (agent *serverTestBackupAgent) Available(context.Context) bool {
	return agent.available
}

func (r *serverTestProjectRepository) FindProjectBySlug(
	context.Context,
	string,
) (*projectdomain.Project, error) {
	return r.project, nil
}

func (r *serverTestProjectRepository) DeleteProject(_ context.Context, projectID foundation.ID) error {
	if r.project == nil || r.project.ID != projectID {
		return sql.ErrNoRows
	}
	r.deleted = true
	return nil
}

func TestOriginGuardAllowsPublicAndForwardedDevelopmentOrigins(t *testing.T) {
	publicURL, err := url.Parse("http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{publicURL: publicURL, deploymentProfile: "development"}
	handler := server.originGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	tests := []struct {
		name   string
		host   string
		origin string
		status int
	}{
		{name: "configured public URL", host: "localhost:8080", origin: "http://localhost:8080", status: http.StatusNoContent},
		{name: "Vite forwarded host", host: "localhost:5173", origin: "http://localhost:5173", status: http.StatusNoContent},
		{name: "Vite proxied backend host", host: "localhost:8080", origin: "http://localhost:5173", status: http.StatusNoContent},
		{name: "other loopback port", host: "localhost:8080", origin: "http://localhost:4173", status: http.StatusForbidden},
		{name: "foreign origin", host: "localhost:8080", origin: "https://example.com", status: http.StatusForbidden},
		{name: "invalid origin", host: "localhost:8080", origin: "null", status: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://backend/api/v1/me/password", nil)
			request.Host = test.host
			request.Header.Set("Origin", test.origin)
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != test.status {
				t.Fatalf("expected status %d, got %d", test.status, response.Code)
			}
		})
	}
}

func TestOriginGuardRejectsViteOriginOutsideDevelopment(t *testing.T) {
	publicURL, err := url.Parse("http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{publicURL: publicURL, deploymentProfile: "strict"}
	handler := server.originGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodPost, "http://backend/api/v1/me/password", nil)
	request.Host = "localhost:8080"
	request.Header.Set("Origin", "http://localhost:5173")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("expected Vite origin to be rejected outside development, got %d", response.Code)
	}
}

func TestAdministrativeAuditAndUserDisableFlows(t *testing.T) {
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://file:httpapi-audit-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}

	identity := identityapp.New(identitystore.New(db), time.Hour)
	if err := identity.BootstrapAdmin(ctx, "admin@example.com", "admin", "secret-password"); err != nil {
		t.Fatal(err)
	}
	_, admin, err := identity.Login(ctx, "admin@example.com", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	auditStore := &serverTestAuditStore{}
	projects := projectapp.New(projectstore.New(db))
	projects.SetDeletionGuard(serverTestProjectDeletionGuard{})
	server := &Server{
		identity: identity, audit: auditapp.New(auditStore), projects: projects,
		publicURL:       &url.URL{Scheme: "https", Host: "grom.example"},
		logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		loginLimiter:    newAuthenticationFailureLimiter(SecurityOptions{AuthFailureLimit: 10, AuthFailureWindow: time.Minute, AuthBlockDuration: time.Minute}),
		registryLimiter: newAuthenticationFailureLimiter(SecurityOptions{AuthFailureLimit: 10, AuthFailureWindow: time.Minute, AuthBlockDuration: time.Minute}),
	}

	failedLogin := httptest.NewRecorder()
	server.createSession(failedLogin, httptest.NewRequest(http.MethodPost, "http://grom/api/v1/session", strings.NewReader(`{"email":"admin@example.com","password":"wrong"}`)))
	if failedLogin.Code != http.StatusUnauthorized {
		t.Fatalf("expected failed login, got %d", failedLogin.Code)
	}
	successLogin := httptest.NewRecorder()
	server.createSession(successLogin, httptest.NewRequest(http.MethodPost, "http://grom/api/v1/session", strings.NewReader(`{"email":"admin@example.com","password":"secret-password"}`)))
	if successLogin.Code != http.StatusOK {
		t.Fatalf("expected successful login, got %d", successLogin.Code)
	}

	invalidCreateUserResponse := httptest.NewRecorder()
	server.createUser(invalidCreateUserResponse, withUser(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/users", strings.NewReader(`{"email":"target@example.com","username":"target","systemAdmin":true}`)), admin))
	if invalidCreateUserResponse.Code != http.StatusBadRequest {
		t.Fatalf("expected unknown create-user field to be rejected, got %d: %s", invalidCreateUserResponse.Code, invalidCreateUserResponse.Body.String())
	}

	createUserResponse := httptest.NewRecorder()
	server.createUser(createUserResponse, withUser(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/users", strings.NewReader(`{"email":"target@example.com","username":"target"}`)), admin))
	if createUserResponse.Code != http.StatusCreated {
		t.Fatalf("create user: expected 201, got %d: %s", createUserResponse.Code, createUserResponse.Body.String())
	}
	var createdUser struct {
		User             identitydomain.User `json:"user"`
		RegistrationLink struct {
			URL string `json:"url"`
		} `json:"registrationLink"`
	}
	if err := json.NewDecoder(createUserResponse.Body).Decode(&createdUser); err != nil {
		t.Fatal(err)
	}
	target := createdUser.User
	if target.SystemAdmin {
		t.Fatal("expected newly created user to be a regular user")
	}
	if target.DisabledAt == nil {
		t.Fatal("expected newly created user to remain disabled until registration")
	}
	if _, _, err := identity.Login(ctx, "target@example.com", "target-password"); err == nil {
		t.Fatal("expected pending user login to be rejected before registration")
	}
	registrationURL, err := url.Parse(createdUser.RegistrationLink.URL)
	if err != nil {
		t.Fatal(err)
	}
	registrationToken, err := url.ParseQuery(registrationURL.Fragment)
	if err != nil {
		t.Fatal(err)
	}
	completeRegistrationResponse := httptest.NewRecorder()
	server.completePasswordReset(completeRegistrationResponse, httptest.NewRequest(http.MethodPost, "http://grom/api/v1/password-resets", strings.NewReader(`{"token":"`+registrationToken.Get("token")+`","newPassword":"target-password"}`)))
	if completeRegistrationResponse.Code != http.StatusNoContent {
		t.Fatalf("complete registration: expected 204, got %d: %s", completeRegistrationResponse.Code, completeRegistrationResponse.Body.String())
	}
	if registered, err := identity.FindUser(ctx, target.ID); err != nil || registered.DisabledAt != nil {
		t.Fatalf("expected registration to enable the user, got %#v, %v", registered, err)
	}
	promoteViewerResponse := httptest.NewRecorder()
	server.promoteUserToSystemViewer(promoteViewerResponse, withUserAndParams(httptest.NewRequest(http.MethodPut, "http://grom/api/v1/users/"+target.ID.String()+"/viewer", nil), admin, map[string]string{"id": target.ID.String()}))
	if promoteViewerResponse.Code != http.StatusOK {
		t.Fatalf("promote viewer: expected 200, got %d: %s", promoteViewerResponse.Code, promoteViewerResponse.Body.String())
	}
	if viewer, err := identity.FindUser(ctx, target.ID); err != nil || !viewer.SystemViewer {
		t.Fatalf("expected viewer promotion to persist, got %#v, %v", viewer, err)
	}
	target.SystemViewer = true
	forbiddenPromotionResponse := httptest.NewRecorder()
	server.promoteUserToSystemAdmin(forbiddenPromotionResponse, withUserAndParams(httptest.NewRequest(http.MethodPut, "http://grom/api/v1/users/"+target.ID.String()+"/administrator", nil), &target, map[string]string{"id": target.ID.String()}))
	if forbiddenPromotionResponse.Code != http.StatusForbidden {
		t.Fatalf("regular-user promotion: expected 403, got %d", forbiddenPromotionResponse.Code)
	}
	accountResponse := httptest.NewRecorder()
	server.createServiceAccount(accountResponse, withUser(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/service-accounts", strings.NewReader(`{"name":"CI","username":"ci","description":""}`)), admin))
	if accountResponse.Code != http.StatusCreated {
		t.Fatalf("create service account: expected 201, got %d", accountResponse.Code)
	}
	var account identitydomain.ServiceAccount
	if err := json.NewDecoder(accountResponse.Body).Decode(&account); err != nil {
		t.Fatal(err)
	}

	tokenResponse := httptest.NewRecorder()
	server.createServiceAccountToken(tokenResponse, withUserAndParams(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/service-accounts/"+account.ID.String()+"/tokens", strings.NewReader(`{"name":"pipeline"}`)), admin, map[string]string{"id": account.ID.String()}))
	if tokenResponse.Code != http.StatusCreated {
		t.Fatalf("create token: expected 201, got %d: %s", tokenResponse.Code, tokenResponse.Body.String())
	}
	var created identityapp.CreatedToken
	if err := json.NewDecoder(tokenResponse.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	listTokensResponse := httptest.NewRecorder()
	server.listServiceAccountTokens(listTokensResponse, withUserAndParams(
		httptest.NewRequest(http.MethodGet, "http://grom/api/v1/service-accounts/"+account.ID.String()+"/tokens", nil),
		admin, map[string]string{"id": account.ID.String()},
	))
	if listTokensResponse.Code != http.StatusOK {
		t.Fatalf("list tokens: expected 200, got %d: %s", listTokensResponse.Code, listTokensResponse.Body.String())
	}
	var tokenPage struct {
		Items          []identitydomain.APIToken `json:"items"`
		ActiveCount    int                       `json:"activeCount"`
		MaxActiveCount int                       `json:"maxActiveCount"`
	}
	if err := json.NewDecoder(listTokensResponse.Body).Decode(&tokenPage); err != nil {
		t.Fatal(err)
	}
	if len(tokenPage.Items) != 1 || tokenPage.ActiveCount != 1 || tokenPage.MaxActiveCount != constants.MaxActiveServiceAccountAccessKeys {
		t.Fatalf("unexpected service-account token page: %#v", tokenPage)
	}

	revokeResponse := httptest.NewRecorder()
	server.revokeServiceAccountToken(revokeResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/service-accounts/x/tokens/y", nil), admin, map[string]string{"id": account.ID.String(), "tokenId": created.Token.ID.String()}))
	if revokeResponse.Code != http.StatusNoContent {
		t.Fatalf("revoke token: expected 204, got %d", revokeResponse.Code)
	}
	projectResponse := httptest.NewRecorder()
	server.createProject(projectResponse, withUser(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/projects", strings.NewReader(`{"name":"Payments","slug":"payments"}`)), admin))
	if projectResponse.Code != http.StatusCreated {
		t.Fatalf("create project: expected 201, got %d: %s", projectResponse.Code, projectResponse.Body.String())
	}
	var project projectdomain.Project
	if err := json.NewDecoder(projectResponse.Body).Decode(&project); err != nil {
		t.Fatal(err)
	}

	memberParams := map[string]string{"project": project.Slug, "principalKind": constants.PrincipalUser, "principalId": target.ID.String()}
	setMemberResponse := httptest.NewRecorder()
	server.setMembership(setMemberResponse, withUserAndParams(httptest.NewRequest(http.MethodPut, "http://grom/api/v1/projects/payments/members/user/"+target.ID.String(), strings.NewReader(`{"role":"reader"}`)), admin, memberParams))
	if setMemberResponse.Code != http.StatusOK {
		t.Fatalf("set membership: expected 200, got %d: %s", setMemberResponse.Code, setMemberResponse.Body.String())
	}
	viewerTokenResponse := httptest.NewRecorder()
	server.createViewerRegistryToken(viewerTokenResponse, withUser(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/me/registry-tokens", strings.NewReader(`{"name":"local pull"}`)), &target))
	if viewerTokenResponse.Code != http.StatusCreated {
		t.Fatalf("create viewer token: expected 201, got %d: %s", viewerTokenResponse.Code, viewerTokenResponse.Body.String())
	}
	var viewerToken struct {
		Token  identitydomain.ViewerRegistryToken `json:"token"`
		Secret string                             `json:"secret"`
	}
	if err := json.NewDecoder(viewerTokenResponse.Body).Decode(&viewerToken); err != nil || viewerToken.Secret == "" {
		t.Fatalf("decode viewer token: %#v, %v", viewerToken, err)
	}
	viewerTokensResponse := httptest.NewRecorder()
	server.listViewerRegistryTokens(viewerTokensResponse, withUser(httptest.NewRequest(http.MethodGet, "http://grom/api/v1/me/registry-tokens", nil), &target))
	if viewerTokensResponse.Code != http.StatusOK {
		t.Fatalf("list viewer tokens: expected 200, got %d", viewerTokensResponse.Code)
	}
	viewerRevokeResponse := httptest.NewRecorder()
	server.revokeViewerRegistryToken(viewerRevokeResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/me/registry-tokens/"+viewerToken.Token.ID.String(), nil), &target, map[string]string{"tokenId": viewerToken.Token.ID.String()}))
	if viewerRevokeResponse.Code != http.StatusNoContent {
		t.Fatalf("revoke viewer token: expected 204, got %d", viewerRevokeResponse.Code)
	}
	viewerWriteResponse := httptest.NewRecorder()
	server.viewerReadOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("viewer write request reached protected handler") })).ServeHTTP(viewerWriteResponse, withUser(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/projects", nil), &target))
	if viewerWriteResponse.Code != http.StatusForbidden {
		t.Fatalf("viewer write: expected 403, got %d", viewerWriteResponse.Code)
	}
	promoteUserResponse := httptest.NewRecorder()
	server.promoteUserToSystemAdmin(promoteUserResponse, withUserAndParams(httptest.NewRequest(http.MethodPut, "http://grom/api/v1/users/"+target.ID.String()+"/administrator", nil), admin, map[string]string{"id": target.ID.String()}))
	if promoteUserResponse.Code != http.StatusOK {
		t.Fatalf("promote user: expected 200, got %d: %s", promoteUserResponse.Code, promoteUserResponse.Body.String())
	}
	if promoted, err := identity.FindUser(ctx, target.ID); err != nil || !promoted.SystemAdmin {
		t.Fatalf("expected user promotion to persist, got %#v, %v", promoted, err)
	}
	targetSession, _, err := identity.Login(ctx, "target@example.com", "target-password")
	if err != nil {
		t.Fatal(err)
	}
	serviceAccountMemberParams := map[string]string{"project": project.Slug, "principalKind": constants.PrincipalServiceAccount, "principalId": account.ID.String()}
	setServiceAccountMemberResponse := httptest.NewRecorder()
	server.setMembership(setServiceAccountMemberResponse, withUserAndParams(httptest.NewRequest(http.MethodPut, "http://grom/api/v1/projects/payments/members/service_account/"+account.ID.String(), strings.NewReader(`{"role":"writer"}`)), admin, serviceAccountMemberParams))
	if setServiceAccountMemberResponse.Code != http.StatusOK {
		t.Fatalf("set service account membership: expected 200, got %d: %s", setServiceAccountMemberResponse.Code, setServiceAccountMemberResponse.Body.String())
	}
	listMembersResponse := httptest.NewRecorder()
	server.listMemberships(listMembersResponse, withUserAndParams(
		httptest.NewRequest(http.MethodGet, "http://grom/api/v1/projects/payments/members?q=ci", nil),
		admin, map[string]string{"project": project.Slug},
	))
	if listMembersResponse.Code != http.StatusOK {
		t.Fatalf("list matching members: expected 200, got %d: %s", listMembersResponse.Code, listMembersResponse.Body.String())
	}
	var memberPage membershipPageResponse
	if err := json.NewDecoder(listMembersResponse.Body).Decode(&memberPage); err != nil {
		t.Fatal(err)
	}
	if len(memberPage.Items) != 1 || memberPage.Items[0].PrincipalName != "CI" || memberPage.Items[0].PrincipalDetail != "ci" {
		t.Fatalf("unexpected named membership search response: %#v", memberPage)
	}
	deleteMemberResponse := httptest.NewRecorder()
	server.deleteMembership(deleteMemberResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/projects/payments/members/user/"+target.ID.String(), nil), admin, memberParams))
	if deleteMemberResponse.Code != http.StatusNoContent {
		t.Fatalf("delete membership: expected 204, got %d", deleteMemberResponse.Code)
	}

	deleteAccountResponse := httptest.NewRecorder()
	server.deleteServiceAccount(deleteAccountResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/service-accounts/"+account.ID.String(), nil), admin, map[string]string{"id": account.ID.String()}))
	if deleteAccountResponse.Code != http.StatusNoContent {
		t.Fatalf("disable service account: expected 204, got %d", deleteAccountResponse.Code)
	}

	deleteProjectResponse := httptest.NewRecorder()
	server.deleteProject(deleteProjectResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/projects/payments", nil), admin, map[string]string{"project": project.Slug}))
	if deleteProjectResponse.Code != http.StatusNoContent {
		t.Fatalf("delete project: expected 204, got %d: %s", deleteProjectResponse.Code, deleteProjectResponse.Body.String())
	}

	selfDisableResponse := httptest.NewRecorder()
	server.deleteUser(selfDisableResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/users/"+admin.ID.String(), nil), admin, map[string]string{"id": admin.ID.String()}))
	if selfDisableResponse.Code != http.StatusConflict {
		t.Fatalf("self disable: expected 409, got %d", selfDisableResponse.Code)
	}
	missingUserResponse := httptest.NewRecorder()
	server.deleteUser(missingUserResponse, withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/users/missing", nil), admin, map[string]string{"id": "missing"}))
	if missingUserResponse.Code != http.StatusNotFound {
		t.Fatalf("missing user: expected 404, got %d", missingUserResponse.Code)
	}

	deleteUserResponse := httptest.NewRecorder()
	deleteUserRequest := withUserAndParams(httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/users/"+target.ID.String(), nil), admin, map[string]string{"id": target.ID.String()})
	server.deleteUser(deleteUserResponse, deleteUserRequest)
	if deleteUserResponse.Code != http.StatusNoContent {
		t.Fatalf("disable user: expected 204, got %d: %s", deleteUserResponse.Code, deleteUserResponse.Body.String())
	}
	if _, err := identity.AuthenticateSession(ctx, targetSession); err == nil {
		t.Fatal("expected disabled user's active session to be revoked")
	}
	if _, _, err := identity.Login(ctx, "target@example.com", "target-password"); err == nil {
		t.Fatal("expected a disabled user's login to be rejected")
	}

	reactivateResponse := httptest.NewRecorder()
	server.reactivateUser(reactivateResponse, withUserAndParams(httptest.NewRequest(http.MethodPost, "http://grom/api/v1/users/"+target.ID.String()+"/reactivate", nil), admin, map[string]string{"id": target.ID.String()}))
	if reactivateResponse.Code != http.StatusOK {
		t.Fatalf("reactivate user: expected 200, got %d: %s", reactivateResponse.Code, reactivateResponse.Body.String())
	}
	var reactivatedUser identitydomain.User
	if err := json.NewDecoder(reactivateResponse.Body).Decode(&reactivatedUser); err != nil {
		t.Fatal(err)
	}
	if reactivatedUser.DisabledAt != nil {
		t.Fatalf("expected reactivated user to be active, got %#v", reactivatedUser)
	}
	if _, _, err := identity.Login(ctx, "target@example.com", "target-password"); err != nil {
		t.Fatalf("expected reactivated user to sign in again, got %v", err)
	}

	updateSelfResponse := httptest.NewRecorder()
	server.updateUser(updateSelfResponse, withUserAndParams(httptest.NewRequest(http.MethodPatch, "http://grom/api/v1/users/"+admin.ID.String(), strings.NewReader(`{"username":"admin-renamed"}`)), admin, map[string]string{"id": admin.ID.String()}))
	if updateSelfResponse.Code != http.StatusOK {
		t.Fatalf("self edit: expected 200, got %d: %s", updateSelfResponse.Code, updateSelfResponse.Body.String())
	}
	if updated, err := identity.FindUser(ctx, admin.ID); err != nil || updated.Username != "admin-renamed" {
		t.Fatalf("expected self-edit to persist, got %#v, %v", updated, err)
	}

	duplicateEmailResponse := httptest.NewRecorder()
	server.updateUser(duplicateEmailResponse, withUserAndParams(httptest.NewRequest(http.MethodPatch, "http://grom/api/v1/users/"+target.ID.String(), strings.NewReader(`{"email":"admin@example.com"}`)), admin, map[string]string{"id": target.ID.String()}))
	if duplicateEmailResponse.Code != http.StatusConflict {
		t.Fatalf("duplicate email: expected 409, got %d: %s", duplicateEmailResponse.Code, duplicateEmailResponse.Body.String())
	}

	missingBasicResponse := httptest.NewRecorder()
	server.exchangeRegistryToken(missingBasicResponse, httptest.NewRequest(http.MethodGet, "http://grom/auth/token", nil))
	if missingBasicResponse.Code != http.StatusUnauthorized {
		t.Fatalf("missing basic auth: expected 401, got %d", missingBasicResponse.Code)
	}
	invalidBasicResponse := httptest.NewRecorder()
	invalidBasicRequest := httptest.NewRequest(http.MethodGet, "http://grom/auth/token", nil)
	invalidBasicRequest.SetBasicAuth("unknown", "invalid")
	server.exchangeRegistryToken(invalidBasicResponse, invalidBasicRequest)
	if invalidBasicResponse.Code != http.StatusUnauthorized {
		t.Fatalf("invalid basic auth: expected 401, got %d", invalidBasicResponse.Code)
	}

	actions := make(map[string]bool)
	for _, event := range auditStore.events {
		if strings.Contains(event.MetadataJSON, "wrong") || strings.Contains(event.MetadataJSON, "secret-password") || strings.Contains(event.MetadataJSON, "target-password") {
			t.Fatalf("audit event contains plaintext credential: %s", event.MetadataJSON)
		}
		actions[event.Action] = true
	}
	for _, action := range []string{constants.AuditLoginFailed, constants.AuditLoginSucceeded, constants.AuditUserCreated, constants.AuditUserPromotedToSystemAdmin, constants.AuditUserPromotedToSystemViewer, constants.AuditUserDisabled, constants.AuditUserReactivated, constants.AuditUserUpdated, constants.AuditServiceAccountCreated, constants.AuditAccessKeyCreated, constants.AuditAccessKeyRevoked, constants.AuditProjectCreated, constants.AuditProjectDeleteRequested, constants.AuditProjectDeleted, constants.AuditMembershipUpserted, constants.AuditMembershipRemoved, constants.AuditRegistryAuthFailed} {
		if !actions[action] {
			t.Errorf("missing audit action %s", action)
		}
	}
}

func withUser(request *http.Request, user *identitydomain.User) *http.Request {
	return request.WithContext(context.WithValue(request.Context(), currentUserKey{}, user))
}

func withUserAndParams(request *http.Request, user *identitydomain.User, params map[string]string) *http.Request {
	routeContext := chi.NewRouteContext()
	for key, value := range params {
		routeContext.URLParams.Add(key, value)
	}
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	return withUser(request, user)
}

func TestOriginGuardRequiresOriginForSessionCookieMutations(t *testing.T) {
	publicURL, err := url.Parse("https://registry.example.com")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{publicURL: publicURL}
	handler := server.originGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	tests := []struct {
		name       string
		origin     string
		withCookie bool
		status     int
	}{
		{name: "session cookie without origin", withCookie: true, status: http.StatusForbidden},
		{name: "unauthenticated API client without origin", status: http.StatusNoContent},
		{name: "canonical HTTPS origin", origin: "https://registry.example.com", withCookie: true, status: http.StatusNoContent},
		{name: "same host with insecure scheme", origin: "http://registry.example.com", withCookie: true, status: http.StatusForbidden},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "https://registry.example.com/api/v1/projects", nil)
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			if test.withCookie {
				request.AddCookie(&http.Cookie{Name: constants.SessionCookieName, Value: "session"})
			}
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != test.status {
				t.Fatalf("expected status %d, got %d", test.status, response.Code)
			}
		})
	}
}

func TestSessionCookieUsesBrowserSecurityAttributes(t *testing.T) {
	server := &Server{secureCookies: true}
	response := httptest.NewRecorder()

	server.setSessionCookie(response, "session-secret")

	cookies := response.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one session cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly, Secure, SameSite=Lax cookie, got %+v", cookie)
	}
	if cookie.Path != "/" {
		t.Fatalf("expected root cookie path, got %q", cookie.Path)
	}
}

func TestDeploymentPostureExposesOnlyOperatorWarningState(t *testing.T) {
	server := &Server{deploymentProfile: "permissive", insecureHTTP: true}
	request := httptest.NewRequest(http.MethodGet, "http://grom/api/v1/deployment", nil)
	response := httptest.NewRecorder()

	server.getDeployment(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, response.Code)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "application/json" {
		t.Fatalf("expected application/json, got %q", contentType)
	}
	if body := strings.TrimSpace(response.Body.String()); body != `{"insecureHttp":true,"profile":"permissive"}` {
		t.Fatalf("unexpected deployment posture response: %s", body)
	}
}

func TestTrustedRealIPIgnoresHeadersFromUntrustedPeers(t *testing.T) {
	trustedProxy := netip.MustParsePrefix("10.0.0.0/8")
	server := &Server{trustedProxies: []netip.Prefix{trustedProxy}}
	handler := server.trustedRealIP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.RemoteAddr)
	}))

	tests := []struct {
		name       string
		remoteAddr string
		forwarded  string
		expected   string
	}{
		{
			name:       "untrusted peer cannot spoof",
			remoteAddr: "198.51.100.20:4321",
			forwarded:  "203.0.113.10",
			expected:   "198.51.100.20:4321",
		},
		{
			name:       "trusted proxy supplies client",
			remoteAddr: "10.0.0.5:4321",
			forwarded:  "203.0.113.10",
			expected:   "203.0.113.10",
		},
		{
			name:       "rightmost trusted chain is skipped",
			remoteAddr: "10.0.0.5:4321",
			forwarded:  "203.0.113.10, 10.0.0.6",
			expected:   "203.0.113.10",
		},
		{
			name:       "malformed trusted header is ignored",
			remoteAddr: "10.0.0.5:4321",
			forwarded:  "not-an-address",
			expected:   "10.0.0.5:4321",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://grom/healthz", nil)
			request.RemoteAddr = test.remoteAddr
			request.Header.Set("X-Forwarded-For", test.forwarded)
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if actual := strings.TrimSpace(response.Body.String()); actual != test.expected {
				t.Fatalf("expected remote address %q, got %q", test.expected, actual)
			}
		})
	}
}

func TestAuthenticationFailureLimiterBlocksOnlyFailingClient(t *testing.T) {
	options := SecurityOptions{
		AuthFailureLimit: 2, AuthFailureWindow: time.Minute, AuthBlockDuration: 10 * time.Minute,
	}
	limiter := newAuthenticationFailureLimiter(options)
	now := time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC)

	limiter.failure("198.51.100.10", now)
	limiter.failure("198.51.100.10", now.Add(time.Second))

	if allowed, _ := limiter.allow("198.51.100.10", now.Add(2*time.Second)); allowed {
		t.Fatal("expected failing client to be blocked")
	}
	if allowed, _ := limiter.allow("198.51.100.11", now.Add(2*time.Second)); !allowed {
		t.Fatal("expected unrelated client to remain allowed")
	}

	limiter.success("198.51.100.10")
	if allowed, _ := limiter.allow("198.51.100.10", now.Add(3*time.Second)); !allowed {
		t.Fatal("expected successful authentication to clear limiter state")
	}
}

// A failure from a request admitted before the block can land after the
// failure window. It must neither lift the block nor count a second lockout.
func TestAuthenticationFailureLimiterKeepsBlockAcrossWindowReset(t *testing.T) {
	limiter := newAuthenticationFailureLimiter(SecurityOptions{
		AuthFailureLimit: 1, AuthFailureWindow: time.Millisecond, AuthBlockDuration: time.Minute,
	})
	now := time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC)

	if !limiter.failure("198.51.100.10", now) {
		t.Fatal("expected the first failure to block the client")
	}
	if limiter.failure("198.51.100.10", now.Add(2*time.Millisecond)) {
		t.Fatal("a failure while already blocked must not report a new lockout")
	}
	if allowed, _ := limiter.allow("198.51.100.10", now.Add(3*time.Millisecond)); allowed {
		t.Fatal("expected the client to stay blocked after the window reset")
	}
	if allowed, _ := limiter.allow("198.51.100.10", now.Add(2*time.Minute)); !allowed {
		t.Fatal("expected the block to expire")
	}
}

func TestAuthenticationFailureLimiterBoundsMemory(t *testing.T) {
	limiter := newAuthenticationFailureLimiter(SecurityOptions{
		AuthFailureLimit: 5, AuthFailureWindow: time.Minute, AuthBlockDuration: 10 * time.Minute,
	})
	limiter.maxEntries = 2
	now := time.Date(2026, time.July, 29, 12, 0, 0, 0, time.UTC)

	limiter.failure("198.51.100.10", now)
	limiter.failure("198.51.100.11", now.Add(time.Second))
	limiter.failure("198.51.100.12", now.Add(2*time.Second))

	if len(limiter.entries) != 2 {
		t.Fatalf("expected limiter to retain at most two entries, got %d", len(limiter.entries))
	}
}

func TestAccessLogDoesNotRecordAuthorizationHeader(t *testing.T) {
	var output bytes.Buffer
	server := &Server{logger: slog.New(slog.NewJSONHandler(&output, nil))}
	handler := server.accessLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	request := httptest.NewRequest(http.MethodGet, "http://grom/auth/token?service=registry", nil)
	request.Header.Set("Authorization", "Basic secret-credential")
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if strings.Contains(output.String(), "secret-credential") ||
		strings.Contains(strings.ToLower(output.String()), "authorization") {
		t.Fatalf("access log exposed authentication material: %s", output.String())
	}
}

func TestCreateProjectRequiresAdministrator(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodPost, "http://backend/api/v1/projects", nil)
	request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
		SystemAdmin: false,
	}))
	response := httptest.NewRecorder()

	server.createProject(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
	}
}

type createProjectRepository struct {
	projectdomain.Repository
	created *projectdomain.Project
}

func (r *createProjectRepository) CreateProject(_ context.Context, project *projectdomain.Project, _ *projectdomain.Membership) error {
	r.created = project
	return nil
}

func TestCreateProjectValidatesAndPersistsPullThroughConfiguration(t *testing.T) {
	for _, test := range []struct {
		name     string
		body     string
		status   int
		mode     string
		upstream string
	}{
		{name: "standard default", body: `{"name":"Payments","slug":"payments"}`, status: http.StatusCreated, mode: constants.ProjectModeStandard},
		{name: "Docker Hub", body: `{"name":"Docker","slug":"docker","mode":"pull_through","upstream":"dockerhub"}`, status: http.StatusCreated, mode: constants.ProjectModePullThrough, upstream: constants.ProjectUpstreamDockerHub},
		{name: "GHCR", body: `{"name":"GHCR","slug":"ghcr","mode":"pull_through","upstream":"ghcr"}`, status: http.StatusCreated, mode: constants.ProjectModePullThrough, upstream: constants.ProjectUpstreamGHCR},
		{name: "missing upstream", body: `{"name":"Docker","slug":"docker","mode":"pull_through"}`, status: http.StatusBadRequest},
		{name: "standard with upstream", body: `{"name":"Payments","slug":"payments","mode":"standard","upstream":"dockerhub"}`, status: http.StatusBadRequest},
		{name: "unknown mode", body: `{"name":"Payments","slug":"payments","mode":"mirror"}`, status: http.StatusBadRequest},
		{name: "unknown property", body: `{"name":"Payments","slug":"payments","retired":true}`, status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := new(createProjectRepository)
			server := &Server{projects: projectapp.New(repository)}
			request := httptest.NewRequest(http.MethodPost, "http://backend/api/v1/projects", strings.NewReader(test.body))
			request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
				ID: foundation.NewID(), SystemAdmin: true,
			}))
			response := httptest.NewRecorder()

			server.createProject(response, request)

			if response.Code != test.status {
				t.Fatalf("expected status %d, got %d: %s", test.status, response.Code, response.Body.String())
			}
			if test.status != http.StatusCreated {
				if repository.created != nil {
					t.Fatal("invalid project must not be persisted")
				}
				return
			}
			if repository.created == nil || repository.created.Mode != test.mode || repository.created.Upstream != test.upstream {
				t.Fatalf("unexpected persisted project: %#v", repository.created)
			}
		})
	}
}

func TestDeleteProjectRequiresAdministrator(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodDelete, "http://backend/api/v1/projects/payments", nil)
	request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
		SystemAdmin: false,
	}))
	response := httptest.NewRecorder()

	server.deleteProject(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
	}
}

func TestListServiceAccountsRequiresAdministrator(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodGet, "http://backend/api/v1/service-accounts", nil)
	request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
		SystemAdmin: false,
	}))
	response := httptest.NewRecorder()

	server.listServiceAccounts(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
	}
}

func TestUpdateUserRequiresAdministrator(t *testing.T) {
	server := &Server{}
	request := withUserAndParams(httptest.NewRequest(http.MethodPatch, "http://backend/api/v1/users/x", strings.NewReader(`{"username":"new"}`)), &identitydomain.User{SystemAdmin: false}, map[string]string{"id": "x"})
	response := httptest.NewRecorder()

	server.updateUser(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
	}
}

func TestReactivateUserRequiresAdministrator(t *testing.T) {
	server := &Server{}
	request := withUserAndParams(httptest.NewRequest(http.MethodPost, "http://backend/api/v1/users/x/reactivate", nil), &identitydomain.User{SystemAdmin: false}, map[string]string{"id": "x"})
	response := httptest.NewRecorder()

	server.reactivateUser(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
	}
}

func TestSearchRepositoriesRequiresAdministrator(t *testing.T) {
	server := &Server{}
	request := httptest.NewRequest(http.MethodGet, "http://backend/api/v1/repositories?q=api", nil)
	request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
		SystemAdmin: false,
	}))
	response := httptest.NewRecorder()

	server.searchRepositories(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
	}
}

func TestAdministrativeListQueriesRejectOverlongAndUnknownParameters(t *testing.T) {
	admin := &identitydomain.User{SystemAdmin: true}
	for _, test := range []struct {
		name    string
		handler func(http.ResponseWriter, *http.Request)
		path    string
	}{
		{name: "users rejects overlong query", handler: (&Server{}).listUsers, path: "/api/v1/users?q=" + strings.Repeat("a", 201)},
		{name: "users rejects unknown query", handler: (&Server{}).listUsers, path: "/api/v1/users?unexpected=value"},
		{name: "service accounts rejects overlong query", handler: (&Server{}).listServiceAccounts, path: "/api/v1/service-accounts?q=" + strings.Repeat("a", 201)},
		{name: "service accounts rejects unknown query", handler: (&Server{}).listServiceAccounts, path: "/api/v1/service-accounts?unexpected=value"},
		{name: "repository search rejects overlong query", handler: (&Server{}).searchRepositories, path: "/api/v1/repositories?q=" + strings.Repeat("a", 201)},
		{name: "repository search rejects unknown query", handler: (&Server{}).searchRepositories, path: "/api/v1/repositories?unexpected=value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, admin))
			response := httptest.NewRecorder()
			test.handler(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("expected bad request, got %d", response.Code)
			}
		})
	}
}

func TestBackupHandlersRequireAdministrator(t *testing.T) {
	server := &Server{}
	for _, test := range []struct {
		name    string
		method  string
		handler func(http.ResponseWriter, *http.Request)
	}{
		{name: "list", method: http.MethodGet, handler: server.listBackups},
		{name: "create", method: http.MethodPost, handler: server.createBackup},
		{name: "delete", method: http.MethodDelete, handler: server.deleteBackup},
		{name: "download", method: http.MethodGet, handler: server.downloadBackup},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := backupAdminRequest(test.method, "http://backend/api/v1/backups", false)
			response := httptest.NewRecorder()
			test.handler(response, request)
			if response.Code != http.StatusForbidden {
				t.Fatalf("expected status %d, got %d", http.StatusForbidden, response.Code)
			}
		})
	}
}

func TestListBackupsReportsAvailabilityPaginationAndInvalidCursors(t *testing.T) {
	unavailable := httptest.NewRecorder()
	(&Server{}).listBackups(
		unavailable,
		backupAdminRequest(http.MethodGet, "http://backend/api/v1/backups", true),
	)
	if unavailable.Code != http.StatusOK ||
		!strings.Contains(unavailable.Body.String(), `"available":false`) ||
		!strings.Contains(unavailable.Body.String(), `"pageSize":5`) {
		t.Fatalf("unexpected unavailable response %d: %s", unavailable.Code, unavailable.Body.String())
	}

	agent := &serverTestBackupAgent{
		available: true,
		summaries: []platformbackup.Summary{{
			BackupID: foundation.NewID().String(), CreatedAt: time.Now().UTC().Format(time.RFC3339),
			GromVersion: "test", TotalBytes: 42,
		}},
	}
	server := backupTestServer(agent, nil)
	listed := httptest.NewRecorder()
	server.listBackups(listed, backupAdminRequest(http.MethodGet, "http://backend/api/v1/backups", true))
	if listed.Code != http.StatusOK ||
		!strings.Contains(listed.Body.String(), `"available":true`) ||
		!strings.Contains(listed.Body.String(), `"totalBackups":1`) {
		t.Fatalf("unexpected list response %d: %s", listed.Code, listed.Body.String())
	}

	for _, rawURL := range []string{
		"http://backend/api/v1/backups?cursor=invalid",
		"http://backend/api/v1/backups?cursor=" + strings.Repeat("x", 513),
	} {
		response := httptest.NewRecorder()
		server.listBackups(response, backupAdminRequest(http.MethodGet, rawURL, true))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_cursor") {
			t.Fatalf("expected invalid cursor response, got %d: %s", response.Code, response.Body.String())
		}
	}
}

func TestCreateBackupMapsAvailabilityAndConcurrency(t *testing.T) {
	unavailable := httptest.NewRecorder()
	(&Server{}).createBackup(
		unavailable,
		backupAdminRequest(http.MethodPost, "http://backend/api/v1/backups", true),
	)
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected missing manager status %d, got %d", http.StatusServiceUnavailable, unavailable.Code)
	}

	offline := backupTestServer(&serverTestBackupAgent{}, nil)
	offlineResponse := httptest.NewRecorder()
	offline.createBackup(
		offlineResponse,
		backupAdminRequest(http.MethodPost, "http://backend/api/v1/backups", true),
	)
	if offlineResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected offline agent status %d, got %d", http.StatusServiceUnavailable, offlineResponse.Code)
	}

	release := make(chan struct{})
	agent := &serverTestBackupAgent{
		available: true, createStarted: make(chan struct{}, 1), createRelease: release,
	}
	server := backupTestServer(agent, nil)
	accepted := httptest.NewRecorder()
	server.createBackup(accepted, backupAdminRequest(http.MethodPost, "http://backend/api/v1/backups", true))
	if accepted.Code != http.StatusAccepted || !strings.Contains(accepted.Body.String(), `"status":"starting"`) {
		t.Fatalf("unexpected accepted response %d: %s", accepted.Code, accepted.Body.String())
	}

	conflict := httptest.NewRecorder()
	server.createBackup(conflict, backupAdminRequest(http.MethodPost, "http://backend/api/v1/backups", true))
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "backup_active") {
		t.Fatalf("unexpected conflict response %d: %s", conflict.Code, conflict.Body.String())
	}
	close(release)
}

func TestDeleteBackupMapsErrorsAndRecordsAudit(t *testing.T) {
	backupID := foundation.NewID().String()
	missingManager := httptest.NewRecorder()
	(&Server{}).deleteBackup(
		missingManager,
		backupRequestWithID(http.MethodDelete, backupID),
	)
	if missingManager.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected missing manager status %d, got %d", http.StatusServiceUnavailable, missingManager.Code)
	}

	invalid := httptest.NewRecorder()
	backupTestServer(&serverTestBackupAgent{available: true}, nil).deleteBackup(
		invalid,
		backupRequestWithID(http.MethodDelete, "not-a-uuid"),
	)
	if invalid.Code != http.StatusNotFound {
		t.Fatalf("expected invalid ID status %d, got %d", http.StatusNotFound, invalid.Code)
	}

	auditStore := &serverTestAuditStore{}
	server := backupTestServer(&serverTestBackupAgent{available: true}, auditStore)
	deleted := httptest.NewRecorder()
	server.deleteBackup(deleted, backupRequestWithID(http.MethodDelete, backupID))
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("expected delete status %d, got %d: %s", http.StatusNoContent, deleted.Code, deleted.Body.String())
	}
	if len(auditStore.events) != 2 ||
		auditStore.events[0].Action != constants.AuditBackupDeleteRequested ||
		auditStore.events[1].Action != constants.AuditBackupDeleted {
		t.Fatalf("unexpected delete audit events: %#v", auditStore.events)
	}

	for _, test := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{name: "not found", err: os.ErrNotExist, status: http.StatusNotFound, code: "backup_not_found"},
		{name: "agent failure", err: errors.New("agent failed"), status: http.StatusServiceUnavailable, code: "backup_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			backupTestServer(&serverTestBackupAgent{available: true, deleteErr: test.err}, nil).
				deleteBackup(response, backupRequestWithID(http.MethodDelete, backupID))
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.code) {
				t.Fatalf("expected %d/%s, got %d: %s", test.status, test.code, response.Code, response.Body.String())
			}
		})
	}

	release := make(chan struct{})
	activeServer := backupTestServer(&serverTestBackupAgent{
		available: true, createStarted: make(chan struct{}, 1), createRelease: release,
	}, nil)
	if _, err := activeServer.backups.Start(); err != nil {
		t.Fatal(err)
	}
	conflict := httptest.NewRecorder()
	activeServer.deleteBackup(conflict, backupRequestWithID(http.MethodDelete, backupID))
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "backup_active") {
		t.Fatalf("unexpected active delete response %d: %s", conflict.Code, conflict.Body.String())
	}
	close(release)
}

func TestDeleteBackupDoesNotProceedWhenAuditIntentCannotPersist(t *testing.T) {
	backupID := foundation.NewID().String()
	agent := &serverTestBackupAgent{available: true}
	server := backupTestServer(agent, &serverTestAuditStore{err: errors.New("audit unavailable")})
	response := httptest.NewRecorder()

	server.deleteBackup(response, backupRequestWithID(http.MethodDelete, backupID))

	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "internal_error") {
		t.Fatalf("expected audit failure response, got %d: %s", response.Code, response.Body.String())
	}
	if agent.deleteCalls != 0 {
		t.Fatalf("backup deletion proceeded despite audit failure: %d calls", agent.deleteCalls)
	}
}

func TestDeleteProjectDoesNotProceedWhenAuditIntentCannotPersist(t *testing.T) {
	project := &projectdomain.Project{ID: foundation.NewID(), Slug: "payments"}
	repository := &serverTestProjectRepository{project: project}
	projects := projectapp.New(repository)
	projects.SetDeletionGuard(serverTestProjectDeletionGuard{})
	server := &Server{
		projects: projects,
		audit:    auditapp.New(&serverTestAuditStore{err: errors.New("audit unavailable")}),
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	admin := &identitydomain.User{ID: foundation.NewID(), SystemAdmin: true}
	response := httptest.NewRecorder()
	request := withUserAndParams(
		httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/projects/payments", nil),
		admin,
		map[string]string{"project": project.Slug},
	)

	server.deleteProject(response, request)

	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "internal_error") {
		t.Fatalf("expected audit failure response, got %d: %s", response.Code, response.Body.String())
	}
	if repository.deleted {
		t.Fatal("project deletion proceeded despite audit failure")
	}
}

func TestRemoveRepositoryInvalidRequestDoesNotStartMaintenance(t *testing.T) {
	controller := maintenance.New()
	server := &Server{
		projects:    projectapp.New(missingServerProjectRepository{}),
		maintenance: controller,
	}
	response := httptest.NewRecorder()
	request := withUserAndParams(
		httptest.NewRequest(http.MethodDelete, "http://grom/api/v1/projects/missing/repositories/repository-id", nil),
		&identitydomain.User{ID: foundation.NewID(), SystemAdmin: true},
		map[string]string{"project": "missing", "repositoryId": "repository-id"},
	)

	server.removeRepository(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("expected invalid removal to return 404, got %d: %s", response.Code, response.Body.String())
	}
	if controller.Active() {
		t.Fatal("invalid repository removal started maintenance")
	}
}

func TestDownloadBackupStreamsOnlySuccessfulAgentResponse(t *testing.T) {
	backupID := foundation.NewID().String()
	for _, test := range []struct {
		name   string
		server *Server
		status int
	}{
		{name: "missing manager", server: &Server{}, status: http.StatusNotFound},
		{
			name: "agent failure",
			server: backupTestServer(&serverTestBackupAgent{
				available: true, downloadErr: errors.New("missing"),
			}, nil),
			status: http.StatusNotFound,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.server.downloadBackup(response, backupRequestWithID(http.MethodGet, backupID))
			if response.Code != test.status {
				t.Fatalf("expected status %d, got %d", test.status, response.Code)
			}
		})
	}

	server := backupTestServer(&serverTestBackupAgent{
		available: true,
		downloadResponse: &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Disposition": []string{`attachment; filename="backup.tar"`},
			},
			Body: io.NopCloser(strings.NewReader("portable bundle")),
		},
	}, nil)
	response := httptest.NewRecorder()
	server.downloadBackup(response, backupRequestWithID(http.MethodGet, backupID))
	if response.Code != http.StatusOK ||
		response.Header().Get("Content-Type") != "application/x-tar" ||
		response.Header().Get("Content-Disposition") != `attachment; filename="backup.tar"` ||
		response.Body.String() != "portable bundle" {
		t.Fatalf("unexpected download response %d %#v: %q", response.Code, response.Header(), response.Body.String())
	}
}

func TestLifecycleMutationsRejectMissingRequiredIdentifiers(t *testing.T) {
	project := &projectdomain.Project{ID: foundation.NewID(), Slug: "payments"}
	server := &Server{
		projects: projectapp.New(&serverTestProjectRepository{project: project}),
	}
	testCases := []struct {
		name      string
		handler   func(http.ResponseWriter, *http.Request)
		errorCode string
	}{
		{name: "inventory reconciliation", handler: server.reconcileRepositoryInventory, errorCode: "invalid_repository"},
		{name: "lifecycle preview", handler: server.createLifecyclePreview, errorCode: "invalid_repository"},
		{name: "lifecycle run", handler: server.createLifecycleRun, errorCode: "invalid_preview"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://backend/api/v1/projects/payments", strings.NewReader("{}"))
			request = request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
				ID: foundation.NewID(), SystemAdmin: true,
			}))
			response := httptest.NewRecorder()

			testCase.handler(response, request)

			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), testCase.errorCode) {
				t.Fatalf("expected validation error %q, got status %d: %s", testCase.errorCode, response.Code, response.Body.String())
			}
		})
	}
}

func backupTestServer(agent platformbackup.Agent, auditStore *serverTestAuditStore) *Server {
	if auditStore == nil {
		auditStore = &serverTestAuditStore{}
	}
	return &Server{
		backups: platformbackup.NewManager(
			agent,
			maintenance.New(),
			func(context.Context) error { return nil },
			"test-version",
			"development",
			nil,
		),
		audit:  auditapp.New(auditStore),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestRequiresQuiescenceTrackingNormalizesSecuritySensitivePaths(t *testing.T) {
	for _, test := range []struct {
		method string
		target string
		want   bool
	}{
		{method: http.MethodGet, target: "http://grom/ignored/%2e%2e/auth/token", want: true},
		{method: http.MethodGet, target: "http://grom/ignored/%2e%2e/v2/manifests/latest", want: true},
		{method: http.MethodGet, target: "http://grom//v2//blobs/digest", want: true},
		{method: http.MethodPost, target: "http://grom/api//v1/./backups", want: false},
		{method: http.MethodDelete, target: "http://grom/api/v1/projects/payments/repositories/repository-id", want: false},
		{method: http.MethodDelete, target: "http://grom/api/v1/projects/payments/repositories/repository-id/archive", want: true},
	} {
		request := httptest.NewRequest(test.method, test.target, nil)
		if actual := requiresQuiescenceTracking(request); actual != test.want {
			t.Fatalf("%s %s: expected %v, got %v", test.method, test.target, test.want, actual)
		}
	}
}

func backupAdminRequest(method, target string, systemAdmin bool) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	return request.WithContext(context.WithValue(request.Context(), currentUserKey{}, &identitydomain.User{
		ID: foundation.NewID(), SystemAdmin: systemAdmin,
	}))
}

func backupRequestWithID(method, backupID string) *http.Request {
	request := backupAdminRequest(method, "http://backend/api/v1/backups/"+backupID, true)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("backupId", backupID)
	return request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
}
