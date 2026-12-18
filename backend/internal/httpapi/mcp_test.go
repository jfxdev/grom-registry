package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/uptrace/bun"

	auditapp "github.com/jfxdev/grom/backend/internal/audit/application"
	auditdomain "github.com/jfxdev/grom/backend/internal/audit/domain"
	auditstore "github.com/jfxdev/grom/backend/internal/audit/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identitystore "github.com/jfxdev/grom/backend/internal/identity/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/mcp"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	projectstore "github.com/jfxdev/grom/backend/internal/projects/infrastructure/persistence/bun"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	registrystore "github.com/jfxdev/grom/backend/internal/registry/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/registry/infrastructure/signing"
)

const (
	mcpOldDigest     = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	mcpSubjectDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mcpSBOMDigest    = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type mcpTestStack struct {
	server       *Server
	audit        *serverTestAuditStore
	maintenance  *maintenance.Controller
	identity     *identityapp.Service
	readerKey    string
	accountID    foundation.ID
	keyID        foundation.ID
	adminRef     foundation.PrincipalRef
	projects     *projectapp.Service
	registry     *registryapp.RepositoryService
	store        *registrystore.Store
	db           *bun.DB
	adminSession string
}

func newMCPTestStack(t *testing.T, failureLimit int) *mcpTestStack {
	t.Helper()
	ctx := context.Background()
	db, kind, err := database.Open(ctx, "sqlite://file:httpapi-mcp-"+foundation.NewID().String()+"?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := database.Migrate(ctx, db, kind, time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}
	identity := identityapp.New(identitystore.New(db), time.Hour)
	identity.SetLifecycleKeyTransaction(func(ctx context.Context, write func(context.Context, identityapp.LifecycleKeyWriter, identityapp.LifecycleKeyAuditRecorder) error) error {
		return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			return write(ctx, identitystore.New(tx), auditapp.New(auditstore.New(tx)))
		})
	})
	if err := identity.BootstrapAdmin(ctx, "admin@example.com", "admin", "secret-password"); err != nil {
		t.Fatal(err)
	}
	adminSession, admin, err := identity.Login(ctx, "admin@example.com", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	adminRef := principalForUser(admin)
	projects := projectapp.New(projectstore.New(db))
	for _, slug := range []string{"alpha", "beta"} {
		if _, err := projects.Create(ctx, adminRef, true, slug, slug, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	account, err := identity.CreateServiceAccount(ctx, "Agent", "agent", "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.CreateServiceAccountAPIToken(ctx, account.ID, "mcp", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	accountRef := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: account.ID}
	if err := projects.SetMembership(ctx, adminRef, true, "alpha", accountRef, constants.RoleReader); err != nil {
		t.Fatal(err)
	}
	store := registrystore.New(db)
	repositories := registryapp.NewRepositoryService(store)
	repositories.SetRetentionPolicyTransaction(func(ctx context.Context, write func(context.Context, registrydomain.RetentionPolicyWriter, registryapp.AuditRecorder) error) error {
		return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			return write(ctx, registrystore.New(tx), auditapp.New(auditstore.New(tx)))
		})
	})
	inventory := registryapp.NewInventoryService(store)
	alpha, err := projects.Find(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	repository, err := repositories.Create(ctx, alpha.ID, "api", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, observation := range []registrydomain.ManifestObservation{
		{Digest: mcpSubjectDigest, ManifestSize: 10, Tag: "v1", ArtifactRelationship: constants.ArtifactRelationshipPrimary},
		{Digest: mcpSBOMDigest, ManifestSize: 5, SubjectDigest: mcpSubjectDigest, ArtifactType: "application/spdx+json", ArtifactRelationship: constants.ArtifactRelationshipReferrer},
	} {
		if err := store.UpsertManifestObservation(ctx, repository.ID, observation, now); err != nil {
			t.Fatal(err)
		}
	}
	auditStore := &serverTestAuditStore{}
	audit := auditapp.New(auditStore)
	controller := maintenance.New()
	server, err := New(
		identity, audit, projects, repositories, inventory,
		registryapp.NewArtifactDeletionService(store, repositories, inventory, nil, audit),
		registryapp.NewLifecycleService(store, inventory, nil, audit, repositories),
		nil, nil, http.NotFoundHandler(), slog.New(slog.NewTextHandler(io.Discard, nil)),
		"https://grom.example", true, false, "strict", false,
		SecurityOptions{AuthFailureLimit: failureLimit, AuthFailureWindow: time.Minute, AuthBlockDuration: time.Minute},
		OperationalOptions{Database: "sqlite", Maintenance: controller, Version: "test"},
	)
	if err != nil {
		t.Fatal(err)
	}
	return &mcpTestStack{
		server: server, audit: auditStore, maintenance: controller, identity: identity,
		readerKey: key.Secret, accountID: account.ID, keyID: key.Token.ID,
		adminRef: adminRef, projects: projects, registry: repositories, store: store, db: db, adminSession: adminSession,
	}
}

func mcpRequest(body string, headers map[string]string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "https://grom.example/mcp", strings.NewReader(body))
	request.RemoteAddr = "192.0.2.10:4000"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}

const mcpInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

func TestMCPRejectsMissingAndInvalidBearerCredentials(t *testing.T) {
	stack := newMCPTestStack(t, 10)
	for name, headers := range map[string]map[string]string{
		"missing":      nil,
		"basic":        {"Authorization": "Basic YWdlbnQ6c2VjcmV0"},
		"invalid":      {"Authorization": "Bearer grm_unknown_secret"},
		"session only": {"Cookie": constants.SessionCookieName + "=grms_x_y", "Origin": "https://grom.example"},
		"empty bearer": {"Authorization": "Bearer "},
		"overlong":     {"Authorization": "Bearer " + strings.Repeat("a", constants.MCPMaxBearerLength)},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, headers))
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d: %s", response.Code, response.Body.String())
			}
			if got := response.Header().Get("WWW-Authenticate"); got != `Bearer realm="Grom MCP"` {
				t.Fatalf("WWW-Authenticate = %q", got)
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("expected no-store on MCP responses")
			}
		})
	}
	stack.audit.mu.Lock()
	defer stack.audit.mu.Unlock()
	if len(stack.audit.events) == 0 {
		t.Fatal("expected authentication failures to be audited")
	}
	for _, event := range stack.audit.events {
		if event.Action != constants.AuditRegistryAuthFailed || !strings.Contains(event.MetadataJSON, `"channel":"mcp"`) {
			t.Fatalf("unexpected audit event: %#v", event)
		}
		if strings.Contains(event.MetadataJSON, "grm_") || strings.Contains(event.MetadataJSON, "secret") {
			t.Fatalf("audit metadata leaked a credential: %s", event.MetadataJSON)
		}
	}
}

func TestMCPSharesTheRegistryAuthenticationLimiter(t *testing.T) {
	stack := newMCPTestStack(t, 2)
	for range 2 {
		response := httptest.NewRecorder()
		stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": "Bearer grm_bad_secret"}))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", response.Code)
		}
	}
	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": "Bearer " + stack.readerKey}))
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("expected the blocked client to receive 429, got %d", response.Code)
	}
	tokenRequest := httptest.NewRequest(http.MethodGet, "https://grom.example/auth/token", nil)
	tokenRequest.RemoteAddr = "192.0.2.10:4000"
	tokenRequest.SetBasicAuth("agent", stack.readerKey)
	response = httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, tokenRequest)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("expected /auth/token to share the block, got %d", response.Code)
	}
}

func TestMCPTransportGuards(t *testing.T) {
	stack := newMCPTestStack(t, 10)
	bearer := map[string]string{"Authorization": "Bearer " + stack.readerKey}

	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": bearer["Authorization"], "Origin": "https://evil.example"}))
	if response.Code != http.StatusForbidden {
		t.Fatalf("disallowed origin: expected 403, got %d", response.Code)
	}

	response = httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": bearer["Authorization"], "Cookie": constants.SessionCookieName + "=grms_x_y"}))
	if response.Code != http.StatusForbidden {
		t.Fatalf("cookie without origin: expected 403, got %d", response.Code)
	}

	get := httptest.NewRequest(http.MethodGet, "https://grom.example/mcp", nil)
	get.Header.Set("Authorization", bearer["Authorization"])
	get.Header.Set("Accept", "application/json, text/event-stream")
	response = httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, get)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("stateless GET: expected 405, got %d", response.Code)
	}

	response = httptest.NewRecorder()
	oversized := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"padding":"` + strings.Repeat("x", constants.MCPMaxRequestBytes) + `"}}`
	stack.server.Handler().ServeHTTP(response, mcpRequest(oversized, bearer))
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: expected 413, got %d", response.Code)
	}

	for _, path := range []string{"/mcp/extra", "/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"} {
		response = httptest.NewRecorder()
		stack.server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://grom.example"+path, nil))
		if response.Code != http.StatusNotFound || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s: expected JSON 404, got %d %q", path, response.Code, response.Header().Get("Content-Type"))
		}
	}

	leave, err := stack.maintenance.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, bearer))
	leave()
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("backup quiescence: expected 503, got %d", response.Code)
	}
}

type bearerTransport struct {
	token string
}

func (b bearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(request)
}

func connectMCP(t *testing.T, stack *mcpTestStack) *mcpsdk.ClientSession {
	t.Helper()
	return connectMCPWithKey(t, stack, stack.readerKey)
}

func connectMCPWithKey(t *testing.T, stack *mcpTestStack, key string) *mcpsdk.ClientSession {
	t.Helper()
	httpServer := httptest.NewServer(stack.server.Handler())
	t.Cleanup(httpServer.Close)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "grom-test", Version: "test"}, nil)
	session, err := client.Connect(context.Background(), &mcpsdk.StreamableClientTransport{
		Endpoint:             httpServer.URL + constants.MCPPath,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: key}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func issueMCPTestAccessKey(t *testing.T, stack *mcpTestStack, input string, wantStatus int) identityapp.CreatedToken {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "https://grom.example/api/v1/service-accounts/"+stack.accountID.String()+"/tokens", strings.NewReader(input))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://grom.example")
	request.AddCookie(&http.Cookie{Name: constants.SessionCookieName, Value: stack.adminSession})
	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, request)
	if response.Code != wantStatus {
		t.Fatalf("issue access key: got %d, want %d", response.Code, wantStatus)
	}
	var key identityapp.CreatedToken
	if wantStatus == http.StatusCreated {
		if err := json.Unmarshal(response.Body.Bytes(), &key); err != nil {
			t.Fatal(err)
		}
	} else if strings.Contains(response.Body.String(), "\"secret\"") || strings.Contains(response.Body.String(), "reject test audit") {
		t.Fatal("failed issuance exposed a secret or an internal error")
	}
	return key
}

func TestMCPRetentionConfigurationRoundTrip(t *testing.T) {
	ctx := context.Background()
	stack := newMCPTestStack(t, 20)
	account := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: stack.accountID}
	if err := stack.projects.SetMembership(ctx, stack.adminRef, true, "alpha", account, constants.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	issue := func(input string, wantStatus int) identityapp.CreatedToken {
		t.Helper()
		return issueMCPTestAccessKey(t, stack, input, wantStatus)
	}
	issue(`{"name":"invalid","access":"push","lifecycleConfig":true}`, http.StatusBadRequest)
	issue(`{"name":"invalid","access":"metadata","lifecycleConfiguration":true}`, http.StatusBadRequest)
	if _, err := stack.db.ExecContext(ctx, `CREATE TRIGGER reject_issuance_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'reject test audit'); END`); err != nil {
		t.Fatal(err)
	}
	issue(`{"name":"must roll back","access":"metadata","lifecycleConfig":true}`, http.StatusInternalServerError)
	if count, err := stack.identity.CountActiveServiceAccountAPITokens(ctx, stack.accountID); err != nil || count != 1 {
		t.Fatalf("issuance failure left %d active keys, want one: %v", count, err)
	}
	if _, err := stack.db.ExecContext(ctx, "DROP TRIGGER reject_issuance_audit"); err != nil {
		t.Fatal(err)
	}
	key := issue(`{"name":"retention","access":"metadata","lifecycleConfig":true}`, http.StatusCreated)
	events, err := auditstore.New(stack.db).List(ctx, auditdomain.Filter{Action: constants.AuditAccessKeyCreated}, foundation.PageRequest{Limit: 10})
	if err != nil || len(events.Items) != 1 {
		t.Fatalf("expected exactly one persisted grant issuance event, got %d: %v", len(events.Items), err)
	}
	issuance := events.Items[0]
	if issuance.ActorID != stack.adminRef.ID || issuance.ResourceID != stack.accountID ||
		!strings.Contains(string(issuance.Metadata), key.Token.ID.String()) ||
		!strings.Contains(string(issuance.Metadata), `"lifecycleConfig":true`) || strings.Contains(string(issuance.Metadata), key.Secret) {
		t.Fatal("grant issuance was not attributed to the administrator and key")
	}
	readonly := issue(`{"name":"read-only","access":"metadata"}`, http.StatusCreated)
	if !key.Token.LifecycleConfig || readonly.Token.LifecycleConfig {
		t.Fatal("key grant was not returned as provisioned")
	}
	if _, err := stack.identity.AuthenticateRegistry(ctx, "agent", key.Secret); err != identityapp.ErrRegistryAccessNotGranted {
		t.Fatalf("lifecycle key registry access = %v", err)
	}
	project, err := stack.projects.Find(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	repository, err := stack.registry.Find(ctx, project.ID, "api")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-7 * 24 * time.Hour)
	if err := stack.store.UpsertManifestObservation(ctx, repository.ID, registrydomain.ManifestObservation{
		Digest: mcpOldDigest, Tag: "v-old", PushedAt: &old,
	}, old); err != nil {
		t.Fatal(err)
	}
	days := 2
	before, err := stack.registry.ReplacePolicies(ctx, project.ID, repository.ID, repository.PolicyVersion, []registrydomain.Policy{
		{Type: constants.RepositoryPolicyTagProtection, Enabled: true, PreventDeletion: true, TagPatterns: []string{"prod"}},
		{Type: constants.RepositoryPolicyRetention, Enabled: true, ExcludeFromLifecycle: true, TagPatterns: []string{"stable-*"}, ExpireAfterDays: &days},
	}, nil, stack.adminRef)
	if err != nil {
		t.Fatal(err)
	}
	session := connectMCPWithKey(t, stack, key.Secret)
	call := func(session *mcpsdk.ClientSession, tool string, args any) (*mcpsdk.CallToolResult, error) {
		return session.CallTool(ctx, &mcpsdk.CallToolParams{Name: tool, Arguments: args})
	}
	read := func(session *mcpsdk.ClientSession, tool string, args any, output any) {
		t.Helper()
		result, err := call(session, tool, args)
		if err != nil || result.IsError {
			t.Fatalf("%s: err=%v, result=%#v", tool, err, result)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, output); err != nil {
			t.Fatal(err)
		}
	}
	wantToolError := func(session *mcpsdk.ClientSession, tool string, args any, message string) string {
		t.Helper()
		result, err := call(session, tool, args)
		if err != nil || !result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s: expected a tool error, err=%v result=%#v", tool, err, result)
		}
		got := result.Content[0].(*mcpsdk.TextContent).Text
		if !strings.Contains(got, message) {
			t.Fatalf("%s: want %q in %q", tool, message, got)
		}
		return got
	}
	base := mcp.RepositoryInput{Project: "alpha", Repository: "api"}
	var config mcp.RetentionConfig
	read(session, "get_retention_config", base, &config)
	if !config.CanSave || config.PolicyVersion != before.PolicyVersion || len(config.Rules) != 0 || len(config.FixedRules) != 1 {
		t.Fatalf("initial config = %#v", config)
	}
	version := config.PolicyVersion
	rules := []mcp.RetentionRule{{Enabled: true, TagPatterns: []string{"v*"}, ExpireAfterDays: &days}}
	change := mcp.ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: version, Rules: rules}
	for _, secret := range []string{stack.readerKey, readonly.Secret} {
		readOnlySession := connectMCPWithKey(t, stack, secret)
		read(readOnlySession, "get_retention_config", base, &config)
		if config.CanSave {
			t.Fatal("a key without the grant can save")
		}
		wantToolError(readOnlySession, "replace_retention_config", change, "lifecycle configuration grant is required")
	}
	hidden := change
	hidden.Project = "beta"
	hiddenMessage := wantToolError(session, "replace_retention_config", hidden, "project not found")
	hidden.Project = "missing"
	if missing := wantToolError(session, "replace_retention_config", hidden, "project not found"); missing != hiddenMessage {
		t.Fatal("hidden and missing projects report different errors")
	}

	var draft mcp.RetentionSimulation
	read(session, "simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base, ExpectedVersion: &version, Rules: &rules, Limit: 1}, &draft)
	if draft.EligibleCount != 1 || draft.BlockedCount != 2 || len(draft.Items) != 1 || draft.NextAfterDigest != mcpSubjectDigest {
		t.Fatalf("draft simulation = %#v", draft)
	}
	var next mcp.RetentionSimulation
	read(session, "simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base, ExpectedVersion: &version, Rules: &rules, AfterDigest: draft.NextAfterDigest}, &next)
	if len(next.Items) != 2 || next.Items[0].Digest != mcpSBOMDigest || next.Items[1].Digest != mcpOldDigest ||
		next.Items[1].Decision != constants.LifecycleDecisionEligible || next.NextAfterDigest != "" {
		t.Fatalf("simulation second page = %#v", next)
	}
	invalidRules := []mcp.RetentionRule{{Enabled: true, TagPatterns: []string{"["}, ExpireAfterDays: &days}}
	wantToolError(session, "simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base, ExpectedVersion: &version, Rules: &invalidRules}, "invalid retention rules")
	read(session, "get_retention_config", base, &config)
	if config.PolicyVersion != version || len(config.Rules) != 0 {
		t.Fatalf("simulation saved a draft: %#v", config)
	}

	type attempt struct {
		result *mcpsdk.CallToolResult
		err    error
	}
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			result, err := call(session, "replace_retention_config", change)
			attempts <- attempt{result, err}
		}()
	}
	savedCount := 0
	for range 2 {
		result := <-attempts
		if result.err != nil {
			t.Fatal(result.err)
		}
		if !result.result.IsError {
			savedCount++
		} else if message := result.result.Content[0].(*mcpsdk.TextContent).Text; !strings.Contains(message, "expectedVersion") {
			t.Fatalf("unexpected concurrent save error: %s", message)
		}
	}
	if savedCount != 1 {
		t.Fatalf("concurrent saves committed %d times", savedCount)
	}
	read(session, "get_retention_config", base, &config)
	if config.PolicyVersion != version+1 || len(config.Rules) != 1 || *config.Rules[0].ExpireAfterDays != days {
		t.Fatalf("saved config = %#v", config)
	}
	var saved mcp.RetentionSimulation
	read(session, "simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base}, &saved)
	if saved.BlockedCount != draft.BlockedCount || saved.EligibleCount != draft.EligibleCount {
		t.Fatalf("saved simulation = %#v; draft = %#v", saved, draft)
	}
	stored, err := stack.registry.Find(ctx, project.ID, "api")
	if err != nil || len(stored.Policies) != 3 {
		t.Fatalf("untouched policies have changed: %#v, %v", stored, err)
	}
	for _, policy := range before.Policies {
		found := false
		for _, current := range stored.Policies {
			if current.ID == policy.ID && current.Type == policy.Type && current.Version == policy.Version {
				found = true
			}
		}
		if !found {
			t.Fatalf("untouched policy %s was replaced", policy.ID)
		}
	}
	audits, err := auditstore.New(stack.db).List(ctx, auditdomain.Filter{Action: constants.AuditRepositoryPoliciesUpdated}, foundation.PageRequest{Limit: 10})
	if err != nil || len(audits.Items) != 1 {
		t.Fatalf("policy replacement audit = %#v, %v", audits.Items, err)
	}
	event := audits.Items[0]
	if event.ActorID != account.ID || event.ResourceID != repository.ID ||
		!strings.Contains(string(event.Metadata), key.Token.ID.String()) || strings.Contains(string(event.Metadata), key.Secret) {
		t.Fatalf("invalid policy audit metadata: %s", event.Metadata)
	}

	if _, err := stack.db.ExecContext(ctx, `CREATE TRIGGER reject_policy_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'test rejects audit'); END`); err != nil {
		t.Fatal(err)
	}
	clear := mcp.ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: config.PolicyVersion, Rules: []mcp.RetentionRule{}}
	wantToolError(session, "replace_retention_config", clear, "temporarily unavailable")
	read(session, "get_retention_config", base, &config)
	if config.PolicyVersion != clear.ExpectedVersion || len(config.Rules) != 1 {
		t.Fatalf("audit failure changed repository policies: %#v", config)
	}
	if _, err := stack.db.ExecContext(ctx, "DROP TRIGGER reject_policy_audit"); err != nil {
		t.Fatal(err)
	}
	read(session, "replace_retention_config", clear, &config)
	if len(config.Rules) != 0 || len(config.FixedRules) != 1 || config.PolicyVersion != clear.ExpectedVersion+1 {
		t.Fatalf("explicit clear removed fixed rules or failed to clear editable rules: %#v", config)
	}

	viewer, err := stack.identity.CreateUser(ctx, "viewer@example.com", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stack.identity.CompletePasswordReset(ctx, viewer.RegistrationLink.Token, "viewer-test-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := stack.identity.PromoteUserToSystemViewer(ctx, viewer.User.ID); err != nil {
		t.Fatal(err)
	}
	if err := stack.projects.SetMembership(ctx, stack.adminRef, true, "alpha", foundation.PrincipalRef{Kind: constants.PrincipalUser, ID: viewer.User.ID}, constants.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	viewerKey, err := stack.identity.CreateViewerRegistryToken(ctx, viewer.User.ID, "viewer", nil)
	if err != nil {
		t.Fatal(err)
	}
	change.ExpectedVersion = config.PolicyVersion
	wantToolError(connectMCPWithKey(t, stack, viewerKey.Secret), "replace_retention_config", change, "lifecycle configuration grant is required")

	if err := stack.projects.SetMembership(ctx, stack.adminRef, true, "alpha", account, constants.RoleWriter); err != nil {
		t.Fatal(err)
	}
	wantToolError(session, "replace_retention_config", change, "project not found")
	if err := stack.identity.RevokeServiceAccountAPIToken(ctx, stack.accountID, key.Token.ID); err != nil {
		t.Fatal(err)
	}
	expired := issue(`{"name":"expired","access":"metadata","lifecycleConfig":true,"expiresAt":"2020-01-01T00:00:00Z"}`, http.StatusCreated)
	for _, inactive := range []string{key.Secret, expired.Secret} {
		response := httptest.NewRecorder()
		stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": "Bearer " + inactive}))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("inactive grant returned HTTP %d", response.Code)
		}
	}
}

// A registry key may also carry the lifecycle configuration grant. It must
// keep exactly its registry permissions and add only retention saves for
// projects where the account is currently an Admin.
func TestMCPRegistryKeyWithLifecycleConfigurationGrant(t *testing.T) {
	ctx := context.Background()
	stack := newMCPTestStack(t, 20)
	signer, err := signing.LoadOrCreate(filepath.Join(t.TempDir(), "key.pem"), filepath.Join(t.TempDir(), "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	tokens := registryapp.NewTokenService(stack.projects, stack.registry, signer, time.Minute)
	stack.server.registryTokens = tokens
	account := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: stack.accountID}
	setRole := func(role string) {
		t.Helper()
		if err := stack.projects.SetMembership(ctx, stack.adminRef, true, "alpha", account, role); err != nil {
			t.Fatal(err)
		}
	}
	setRole(constants.RoleAdmin)

	key := issueMCPTestAccessKey(t, stack, `{"name":"pipeline","access":"registry","lifecycleConfig":true}`, http.StatusCreated)
	if key.Token.Access != constants.APITokenAccessRegistry || !key.Token.LifecycleConfig {
		t.Fatalf("issued key = %#v", key.Token)
	}
	events, err := auditstore.New(stack.db).List(ctx, auditdomain.Filter{Action: constants.AuditAccessKeyCreated}, foundation.PageRequest{Limit: 10})
	if err != nil || len(events.Items) != 1 {
		t.Fatalf("expected one persisted grant issuance event, got %d: %v", len(events.Items), err)
	}
	if issuance := events.Items[0]; issuance.ActorID != stack.adminRef.ID || issuance.ResourceID != stack.accountID ||
		!strings.Contains(string(issuance.Metadata), key.Token.ID.String()) ||
		!strings.Contains(string(issuance.Metadata), `"access":"registry"`) ||
		!strings.Contains(string(issuance.Metadata), `"lifecycleConfig":true`) || strings.Contains(string(issuance.Metadata), key.Secret) {
		t.Fatalf("grant issuance audit = %s", issuance.Metadata)
	}

	exchange := func(secret string) (int, string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "https://grom.example/auth/token?service=grom-registry&scope=repository:alpha/api:pull,push,delete", nil)
		request.RemoteAddr = "192.0.2.30:4000"
		request.SetBasicAuth("agent", secret)
		response := httptest.NewRecorder()
		stack.server.Handler().ServeHTTP(response, request)
		var body struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		return response.Code, body.Token
	}
	wantRegistryAccess := func(secret string, push bool) {
		t.Helper()
		status, raw := exchange(secret)
		if status != http.StatusOK {
			t.Fatalf("token exchange returned HTTP %d", status)
		}
		if !tokens.HasAccess(raw, "alpha/api", constants.RegistryActionPull) ||
			tokens.HasAccess(raw, "alpha/api", constants.RegistryActionPush) != push ||
			tokens.HasAccess(raw, "alpha/api", constants.RegistryActionDelete) {
			t.Fatalf("registry access does not match the account role (push=%t)", push)
		}
	}
	wantRegistryAccess(key.Secret, true)

	base := mcp.RepositoryInput{Project: "alpha", Repository: "api"}
	days := 3
	rules := []mcp.RetentionRule{{Enabled: true, TagPatterns: []string{"v*"}, ExpireAfterDays: &days}}
	call := func(session *mcpsdk.ClientSession, tool string, args any) *mcpsdk.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	read := func(session *mcpsdk.ClientSession, tool string, args any, output any) {
		t.Helper()
		result := call(session, tool, args)
		if result.IsError {
			t.Fatalf("%s: %#v", tool, result.Content)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, output); err != nil {
			t.Fatal(err)
		}
	}
	wantToolError := func(session *mcpsdk.ClientSession, tool string, args any, message string) {
		t.Helper()
		result := call(session, tool, args)
		if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].(*mcpsdk.TextContent).Text, message) {
			t.Fatalf("%s: expected %q, got %#v", tool, message, result.Content)
		}
	}

	session := connectMCPWithKey(t, stack, key.Secret)
	var config mcp.RetentionConfig
	read(session, "get_retention_config", base, &config)
	if !config.CanSave {
		t.Fatal("a registry key with the grant cannot save as project Admin")
	}
	version := config.PolicyVersion
	var simulation mcp.RetentionSimulation
	read(session, "simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base, ExpectedVersion: &version, Rules: &rules}, &simulation)
	read(session, "replace_retention_config", mcp.ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: version, Rules: rules}, &config)
	if config.PolicyVersion != version+1 || len(config.Rules) != 1 {
		t.Fatalf("saved config = %#v", config)
	}
	audits, err := auditstore.New(stack.db).List(ctx, auditdomain.Filter{Action: constants.AuditRepositoryPoliciesUpdated}, foundation.PageRequest{Limit: 10})
	if err != nil || len(audits.Items) != 1 || audits.Items[0].ActorID != account.ID ||
		!strings.Contains(string(audits.Items[0].Metadata), key.Token.ID.String()) {
		t.Fatalf("retention save audit = %#v, %v", audits.Items, err)
	}
	clear := mcp.ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: config.PolicyVersion, Rules: []mcp.RetentionRule{}}

	// The account's ungranted registry key keeps full registry access but
	// cannot save, although the account is a project Admin.
	plain := connectMCPWithKey(t, stack, stack.readerKey)
	read(plain, "get_retention_config", base, &config)
	if config.CanSave {
		t.Fatal("a registry key without the grant can save")
	}
	wantToolError(plain, "replace_retention_config", clear, "lifecycle configuration grant is required")
	wantRegistryAccess(stack.readerKey, true)

	// Without Admin membership the grant saves nothing, and it never widens
	// registry access beyond the account's role.
	setRole(constants.RoleWriter)
	wantToolError(session, "replace_retention_config", clear, "project not found")
	wantToolError(session, "simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base}, "project not found")
	wantRegistryAccess(key.Secret, true)
	setRole(constants.RoleReader)
	wantToolError(session, "replace_retention_config", clear, "project not found")
	wantRegistryAccess(key.Secret, false)

	if err := stack.identity.RevokeServiceAccountAPIToken(ctx, stack.accountID, key.Token.ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := exchange(key.Secret); status != http.StatusUnauthorized {
		t.Fatalf("revoked key token exchange returned HTTP %d", status)
	}
	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": "Bearer " + key.Secret}))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key at /mcp returned HTTP %d", response.Code)
	}
	setRole(constants.RoleAdmin)
	stored, err := stack.registry.Find(ctx, mustFindProject(t, stack, "alpha"), "api")
	if err != nil {
		t.Fatal(err)
	}
	if editable, _ := registryapp.RetentionRules(stored.Policies); len(editable) != 1 {
		t.Fatalf("revoked or demoted keys changed retention rules: %#v", editable)
	}
}

func mustFindProject(t *testing.T, stack *mcpTestStack, slug string) foundation.ID {
	t.Helper()
	project, err := stack.projects.Find(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func TestMCPEndToEndWithAServiceAccountKey(t *testing.T) {
	stack := newMCPTestStack(t, 10)
	session := connectMCP(t, stack)
	if info := session.InitializeResult().ServerInfo; info.Name != "grom" || info.Version != "test" {
		t.Fatalf("server info = %#v", info)
	}

	decode := func(name string, arguments map[string]any, output any) {
		t.Helper()
		result, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: arguments})
		if err != nil || result.IsError {
			t.Fatalf("%s: err=%v result=%#v", name, err, result)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, output); err != nil {
			t.Fatal(err)
		}
	}
	var projects mcp.ListResult[mcp.Project]
	decode("list_projects", nil, &projects)
	if len(projects.Items) != 1 || projects.Items[0].Slug != "alpha" {
		t.Fatalf("projects = %#v", projects)
	}
	var repositories mcp.ListResult[mcp.Repository]
	decode("list_repositories", map[string]any{"project": "alpha"}, &repositories)
	if len(repositories.Items) != 1 || repositories.Items[0].Name != "api" {
		t.Fatalf("repositories = %#v", repositories)
	}
	var artifact mcp.Artifact
	decode("get_artifact", map[string]any{"project": "alpha", "repository": "api", "digest": mcpSubjectDigest}, &artifact)
	if artifact.Digest != mcpSubjectDigest || len(artifact.Tags) != 1 || artifact.Tags[0] != "v1" {
		t.Fatalf("artifact = %#v", artifact)
	}
	var referrers mcp.ReferrersResult
	decode("list_referrers", map[string]any{"project": "alpha", "repository": "api", "digest": mcpSubjectDigest}, &referrers)
	if len(referrers.Items) != 1 || referrers.Items[0].Digest != mcpSBOMDigest {
		t.Fatalf("referrers = %#v", referrers)
	}
	result, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "get_project", Arguments: map[string]any{"project": "beta"}})
	if err != nil || !result.IsError {
		t.Fatalf("expected a non-member project to be hidden, got err=%v result=%#v", err, result)
	}

	if err := stack.identity.RevokeServiceAccountAPIToken(context.Background(), stack.accountID, stack.keyID); err != nil {
		t.Fatal(err)
	}
	if _, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "list_projects"}); err == nil {
		t.Fatal("expected a revoked key to be rejected on the next request")
	}
}

func TestMCPContinuationCursorsFitForLongestAcceptedArguments(t *testing.T) {
	stack := newMCPTestStack(t, 10)
	ctx := context.Background()
	slug := strings.Repeat("p", 40)
	project, err := stack.projects.Create(ctx, stack.adminRef, true, "Long", slug, "", "")
	if err != nil {
		t.Fatal(err)
	}
	accountRef := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: stack.accountID}
	if err := stack.projects.SetMembership(ctx, stack.adminRef, true, slug, accountRef, constants.RoleReader); err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("r", 200)
	repository, err := stack.registry.Create(ctx, project.ID, name, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	// OCI tag names are at most 128 characters, so the longest query that two
	// distinct tags share is 127 characters.
	query := strings.Repeat("t", 127)
	now := time.Now().UTC()
	for i, digest := range []string{"sha256:" + strings.Repeat("c", 64), "sha256:" + strings.Repeat("d", 64)} {
		observation := registrydomain.ManifestObservation{Digest: digest, ManifestSize: 10, Tag: query + string(rune('a'+i))}
		if err := stack.store.UpsertManifestObservation(ctx, repository.ID, observation, now); err != nil {
			t.Fatal(err)
		}
	}

	session := connectMCP(t, stack)
	seen := map[string]bool{}
	arguments := map[string]any{"project": slug, "repository": name, "q": query, "limit": 1}
	for page := 0; page < 2; page++ {
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "list_artifacts", Arguments: arguments})
		if err != nil || result.IsError {
			t.Fatalf("page %d: err=%v result=%#v", page, err, result)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		var artifacts mcp.ListResult[mcp.Artifact]
		if err := json.Unmarshal(raw, &artifacts); err != nil {
			t.Fatal(err)
		}
		if len(artifacts.Items) != 1 || seen[artifacts.Items[0].Digest] {
			t.Fatalf("page %d = %#v", page, artifacts)
		}
		seen[artifacts.Items[0].Digest] = true
		if page == 0 {
			if artifacts.NextCursor == "" || len(artifacts.NextCursor) > constants.MCPMaxCursorLength {
				t.Fatalf("first page cursor has length %d", len(artifacts.NextCursor))
			}
			arguments["cursor"] = artifacts.NextCursor
		}
	}
}

func TestMetadataAccessKeyReadsMCPButNeverTheRegistry(t *testing.T) {
	stack := newMCPTestStack(t, 10)
	ctx := context.Background()
	// A Writer membership proves the refusal comes from the key, not the role.
	account, err := stack.identity.CreateServiceAccount(ctx, "Metadata", "metadata-agent", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := stack.projects.SetMembership(ctx, stack.adminRef, true, "alpha", foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: account.ID}, constants.RoleWriter); err != nil {
		t.Fatal(err)
	}
	key, err := stack.identity.CreateServiceAccountAPIToken(ctx, account.ID, "gateway", constants.APITokenAccessMetadata, nil)
	if err != nil {
		t.Fatal(err)
	}
	if key.Token.Access != constants.APITokenAccessMetadata {
		t.Fatalf("created key access = %q", key.Token.Access)
	}

	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, mcpRequest(mcpInitialize, map[string]string{"Authorization": "Bearer " + key.Secret}))
	if response.Code != http.StatusOK {
		t.Fatalf("metadata key at /mcp: expected 200, got %d: %s", response.Code, response.Body.String())
	}

	exchange := func(username, secret string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "https://grom.example/auth/token?service=grom-registry&scope=repository:alpha/api:pull,push", nil)
		request.RemoteAddr = "192.0.2.20:4000"
		request.SetBasicAuth(username, secret)
		response := httptest.NewRecorder()
		stack.server.Handler().ServeHTTP(response, request)
		return response
	}
	if response := exchange("metadata-agent", key.Secret); response.Code != http.StatusUnauthorized {
		t.Fatalf("metadata key at /auth/token: expected 401, got %d: %s", response.Code, response.Body.String())
	} else if strings.Contains(response.Body.String(), "metadata") {
		t.Fatalf("refusal disclosed the key's access level: %s", response.Body.String())
	}
	// This stack has no registry token signer, so a registry key that passes
	// authentication fails afterwards; only a 401 would mean it was refused.
	if response := exchange("agent", stack.readerKey); response.Code == http.StatusUnauthorized {
		t.Fatalf("registry key at /auth/token: expected success, got 401: %s", response.Body.String())
	}

	stack.audit.mu.Lock()
	defer stack.audit.mu.Unlock()
	refused := false
	for _, event := range stack.audit.events {
		if strings.Contains(event.MetadataJSON, "grm_") {
			t.Fatalf("audit metadata leaked a credential: %s", event.MetadataJSON)
		}
		if event.Action == constants.AuditRegistryAuthFailed && strings.Contains(event.MetadataJSON, `"reason":"metadata_only_key"`) {
			refused = true
		}
	}
	if !refused {
		t.Fatal("expected the metadata key refusal to be audited with its reason")
	}
}
