package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auditapp "github.com/jfxdev/grom/backend/internal/audit/application"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identitystore "github.com/jfxdev/grom/backend/internal/identity/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	projectstore "github.com/jfxdev/grom/backend/internal/projects/infrastructure/persistence/bun"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
	registrystore "github.com/jfxdev/grom/backend/internal/registry/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/registry/infrastructure/signing"
)

type metricsTestStack struct {
	server      *Server
	metrics     *telemetry.Metrics
	maintenance *maintenance.Controller
	keySecret   string
}

func newMetricsTestStack(t *testing.T) *metricsTestStack {
	t.Helper()
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://file:httpapi-metrics-"+foundation.NewID().String()+"?mode=memory&cache=shared")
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
	adminRef := principalForUser(admin)
	projects := projectapp.New(projectstore.New(db))
	if _, err := projects.Create(ctx, adminRef, true, "alpha", "alpha", "", ""); err != nil {
		t.Fatal(err)
	}
	account, err := identity.CreateServiceAccount(ctx, "Builder", "builder", "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.CreateServiceAccountAPIToken(ctx, account.ID, "ci", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	accountRef := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: account.ID}
	if err := projects.SetMembership(ctx, adminRef, true, "alpha", accountRef, constants.RoleReader); err != nil {
		t.Fatal(err)
	}
	store := registrystore.New(db)
	repositories := registryapp.NewRepositoryService(store)
	inventory := registryapp.NewInventoryService(store)
	directory := t.TempDir()
	signer, err := signing.LoadOrCreate(filepath.Join(directory, "key.pem"), filepath.Join(directory, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	metrics := telemetry.New("test")
	tokens := registryapp.NewTokenService(projects, repositories, signer, time.Minute)
	tokens.SetScopeDecisionObserver(metrics.TokenScopeAction)
	// The fake Distribution accepts only requests whose token grants pull on
	// the addressed repository, like the real registry.
	gateway := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawToken, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		repository := strings.TrimPrefix(r.URL.Path, "/v2/")
		repository = repository[:strings.LastIndex(repository, "/manifests/")]
		if !tokens.HasAccess(rawToken, repository, constants.RegistryActionPull) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"schemaVersion":2}`))
	})
	audit := auditapp.New(&serverTestAuditStore{})
	controller := maintenance.New()
	server, err := New(
		identity, audit, projects, repositories, inventory,
		registryapp.NewArtifactDeletionService(store, repositories, inventory, nil, audit),
		registryapp.NewLifecycleService(store, inventory, nil, audit, repositories),
		tokens, nil, gateway, slog.New(slog.NewTextHandler(io.Discard, nil)),
		"https://grom.example", true, false, "strict", false,
		SecurityOptions{AuthFailureLimit: 2, AuthFailureWindow: time.Minute, AuthBlockDuration: time.Minute},
		OperationalOptions{Database: "sqlite", Maintenance: controller, Version: "test", Metrics: metrics},
	)
	if err != nil {
		t.Fatal(err)
	}
	return &metricsTestStack{server: server, metrics: metrics, maintenance: controller, keySecret: key.Secret}
}

func (stack *metricsTestStack) serve(request *http.Request, remoteAddress string) *httptest.ResponseRecorder {
	request.RemoteAddr = remoteAddress
	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, request)
	return response
}

func (stack *metricsTestStack) scrape(t *testing.T) string {
	t.Helper()
	response := httptest.NewRecorder()
	stack.metrics.Handler(nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, constants.MetricsPath, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("scrape failed with %d", response.Code)
	}
	return response.Body.String()
}

func TestMetricsRecordRegistryTokenAndAuthenticationActivity(t *testing.T) {
	stack := newMetricsTestStack(t)

	// /auth/token: missing credentials, invalid credentials, then issuance.
	stack.serve(httptest.NewRequest(http.MethodGet, "https://grom.example/auth/token", nil), "192.0.2.10:1000")
	invalid := httptest.NewRequest(http.MethodGet, "https://grom.example/auth/token", nil)
	invalid.SetBasicAuth("builder", "grm_wrong_secret")
	stack.serve(invalid, "192.0.2.11:1000")
	tokenRequest := httptest.NewRequest(http.MethodGet, "https://grom.example/auth/token?"+url.Values{
		"service": {constants.RegistryService}, "scope": {"repository:alpha/app:pull,push"},
	}.Encode(), nil)
	tokenRequest.SetBasicAuth("builder", stack.keySecret)
	tokenResponse := stack.serve(tokenRequest, "192.0.2.12:1000")
	if tokenResponse.Code != http.StatusOK {
		t.Fatalf("expected a token, got %d: %s", tokenResponse.Code, tokenResponse.Body.String())
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(tokenResponse.Body).Decode(&issued); err != nil {
		t.Fatal(err)
	}

	// /v2: an authorized pull is attributed; a path the token does not grant
	// stays unattributed, so it cannot create a label value.
	for _, path := range []string{"/v2/alpha/app/manifests/latest", "/v2/unverified-project/app/manifests/latest"} {
		request := httptest.NewRequest(http.MethodGet, "https://grom.example"+path, nil)
		request.Header.Set("Authorization", "Bearer "+issued.Token)
		stack.serve(request, "192.0.2.12:1000")
	}

	// Web login: two failures cross the limit of two, then a rate-limited try.
	for range 3 {
		login := httptest.NewRequest(http.MethodPost, "https://grom.example/api/v1/session",
			strings.NewReader(`{"email":"admin@example.com","password":"wrong-password"}`))
		login.Header.Set("Content-Type", "application/json")
		login.Header.Set("Origin", "https://grom.example")
		stack.serve(login, "192.0.2.20:1000")
	}

	// MCP without a bearer key.
	mcpCall := httptest.NewRequest(http.MethodPost, "https://grom.example/mcp", strings.NewReader(mcpInitialize))
	mcpCall.Header.Set("Content-Type", "application/json")
	stack.serve(mcpCall, "192.0.2.30:1000")

	// Registry traffic during maintenance.
	leave, err := stack.maintenance.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stack.serve(httptest.NewRequest(http.MethodGet, "https://grom.example/v2/alpha/app/manifests/latest", nil), "192.0.2.12:1000")
	leave()

	body := stack.scrape(t)
	for _, expected := range []string{
		`grom_registry_token_requests_total{result="unauthenticated"} 2`,
		`grom_registry_token_requests_total{result="issued"} 1`,
		`grom_registry_token_scope_actions_total{action="pull",decision="granted"} 1`,
		`grom_registry_token_scope_actions_total{action="push",decision="denied"} 1`,
		`grom_registry_operations_total{action="pull",outcome="success",project="alpha"} 1`,
		`grom_registry_manifest_requests_total{action="pull",outcome="success",project="alpha"} 1`,
		`grom_registry_operations_total{action="pull",outcome="unauthorized",project=""} 1`,
		`grom_auth_failures_total{channel="registry",reason="missing_credentials"} 1`,
		`grom_auth_failures_total{channel="registry",reason="invalid_credentials"} 1`,
		`grom_auth_failures_total{channel="web",reason="invalid_credentials"} 2`,
		`grom_auth_failures_total{channel="mcp",reason="missing_credentials"} 1`,
		`grom_auth_lockouts_total{limiter="login"} 1`,
		`grom_auth_rate_limited_total{channel="web"} 1`,
		`grom_auth_limiter_tracked_clients{limiter="login"} 1`,
		`grom_maintenance_rejections_total{surface="registry"} 1`,
		`grom_registry_requests_in_flight{action="pull"} 0`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("expected %q in exposition", expected)
		}
	}
	for _, secret := range []string{
		stack.keySecret, issued.Token, "grm_", "secret-password", "wrong-password",
		"admin@example.com", "builder", "unverified-project", "192.0.2.",
	} {
		if strings.Contains(body, secret) {
			t.Errorf("the exposition contains sensitive or unbounded value %q", secret)
		}
	}
	if t.Failed() {
		t.Log(body)
	}
}

func TestPublicListenerDoesNotServeMetrics(t *testing.T) {
	stack := newMetricsTestStack(t)
	for _, path := range []string{constants.MetricsPath, constants.MetricsPath + "/anything"} {
		response := stack.serve(httptest.NewRequest(http.MethodGet, "https://grom.example"+path, nil), "192.0.2.10:1000")
		if response.Code != http.StatusNotFound || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s: expected a JSON 404 on the public listener, got %d %q", path, response.Code, response.Header().Get("Content-Type"))
		}
		if strings.Contains(response.Body.String(), "grom_") {
			t.Fatalf("%s: the public listener exposed metrics", path)
		}
	}
}
