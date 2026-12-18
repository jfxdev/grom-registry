package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	auditdomain "github.com/jfxdev/grom/backend/internal/audit/domain"
	auditstore "github.com/jfxdev/grom/backend/internal/audit/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/mcp"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

type noRetentionJobs struct{}

func (noRetentionJobs) ScheduledRetentionTargets(context.Context) ([]automation.RetentionTarget, error) {
	return nil, nil
}
func (noRetentionJobs) RunScheduledRetention(context.Context, automation.RetentionTarget, int, time.Time) (automation.RetentionResult, error) {
	return automation.RetentionResult{}, nil
}
func (noRetentionJobs) ExecutionActive(context.Context) (bool, error) { return false, nil }
func (noRetentionJobs) LatestManifestDeletion(context.Context) (*time.Time, error) {
	return nil, nil
}

func withTestAutomation(t *testing.T, stack *mcpTestStack, limit int) {
	t.Helper()
	window, err := automation.ParseWindow("03:00", 2*time.Hour, "Europe/Lisbon")
	if err != nil {
		t.Fatal(err)
	}
	stack.server.automation = automation.NewScheduler(automation.Options{
		Window: window, RetentionEnabled: true, GCEnabled: true, RetentionLimit: limit,
	}, automation.NewStore(stack.db), noRetentionJobs{}, nil, stack.maintenance)
	stack.server.mcpHandler = stack.server.newMCPHandler("test")
	stack.server.router = stack.server.routes()
}

func adminJSON(t *testing.T, stack *mcpTestStack, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, "https://grom.example"+path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://grom.example")
	request.AddCookie(&http.Cookie{Name: constants.SessionCookieName, Value: stack.adminSession})
	response := httptest.NewRecorder()
	stack.server.Handler().ServeHTTP(response, request)
	return response
}

func TestWebRetentionScheduleAndMaintenanceStatus(t *testing.T) {
	ctx := context.Background()
	stack := newMCPTestStack(t, 20)
	withTestAutomation(t, stack, 20)
	project, err := stack.projects.Find(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	repository, err := stack.registry.Find(ctx, project.ID, "api")
	if err != nil {
		t.Fatal(err)
	}
	policiesPath := "/api/v1/projects/alpha/repositories/" + repository.ID.String() + "/policies"
	rule := `[{"type":"retention","enabled":true,"keepLast":3,"keepLastEnabled":true}]`

	response := adminJSON(t, stack, http.MethodPut, policiesPath,
		`{"expectedVersion":`+itoa(repository.PolicyVersion)+`,"policies":`+rule+`,"retentionSchedule":{"enabled":true,"maxDeletionsPerRun":40,"cron":"* * * * *"}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown schedule property: got %d %s", response.Code, response.Body.String())
	}
	response = adminJSON(t, stack, http.MethodPut, policiesPath,
		`{"expectedVersion":`+itoa(repository.PolicyVersion)+`,"policies":`+rule+`,"retentionSchedule":{"enabled":true,"maxDeletionsPerRun":1001}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("schedule limit above the maximum: got %d %s", response.Code, response.Body.String())
	}
	response = adminJSON(t, stack, http.MethodPut, policiesPath,
		`{"expectedVersion":`+itoa(repository.PolicyVersion)+`,"policies":`+rule+`,"retentionSchedule":{"enabled":true,"maxDeletionsPerRun":0}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("schedule limit below the minimum: got %d %s", response.Code, response.Body.String())
	}
	response = adminJSON(t, stack, http.MethodPut, policiesPath,
		`{"expectedVersion":`+itoa(repository.PolicyVersion)+`,"policies":`+rule+`,"retentionSchedule":{"maxDeletionsPerRun":10}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("schedule without enabled: got %d %s", response.Code, response.Body.String())
	}
	response = adminJSON(t, stack, http.MethodPut, policiesPath,
		`{"expectedVersion":`+itoa(repository.PolicyVersion)+`,"policies":`+rule+`,"retentionSchedule":{"enabled":true,"maxDeletionsPerRun":40}}`)
	var policySet struct {
		Version           int                              `json:"version"`
		RetentionSchedule registrydomain.RetentionSchedule `json:"retentionSchedule"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &policySet) != nil ||
		!policySet.RetentionSchedule.Enabled || policySet.RetentionSchedule.MaxDeletionsPerRun != 40 {
		t.Fatalf("enable schedule: %d %s", response.Code, response.Body.String())
	}
	// A client that does not know about the schedule keeps it unchanged.
	response = adminJSON(t, stack, http.MethodPut, policiesPath, `{"expectedVersion":`+itoa(policySet.Version)+`,"policies":`+rule+`}`)
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &policySet) != nil || !policySet.RetentionSchedule.Enabled {
		t.Fatalf("legacy replacement: %d %s", response.Code, response.Body.String())
	}

	response = adminJSON(t, stack, http.MethodGet, "/api/v1/projects/alpha/repositories/"+repository.ID.String()+"/retention-automation", "")
	var status struct {
		PolicyVersion               int `json:"policyVersion"`
		EffectiveMaxDeletionsPerRun int `json:"effectiveMaxDeletionsPerRun"`
		Schedule                    struct {
			Enabled   bool       `json:"enabled"`
			NextRunAt *time.Time `json:"nextRunAt"`
			Window    struct {
				Start           string `json:"start"`
				DurationMinutes int    `json:"durationMinutes"`
				Timezone        string `json:"timezone"`
			} `json:"window"`
		} `json:"schedule"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &status) != nil ||
		status.EffectiveMaxDeletionsPerRun != 20 || !status.Schedule.Enabled || status.Schedule.NextRunAt == nil ||
		status.Schedule.Window.Start != "03:00" || status.Schedule.Window.DurationMinutes != 120 ||
		status.Schedule.Window.Timezone != "Europe/Lisbon" || status.PolicyVersion != policySet.Version {
		t.Fatalf("retention automation: %d %s", response.Code, response.Body.String())
	}

	response = adminJSON(t, stack, http.MethodGet, "/api/v1/garbage-collections", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"runs":[]`) ||
		!strings.Contains(response.Body.String(), `"enabled":true`) || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("garbage collection overview: %d %s", response.Code, response.Body.String())
	}
	if response = adminJSON(t, stack, http.MethodPost, "/api/v1/garbage-collections", ""); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("collection without an agent: %d", response.Code)
	}
}

func TestMCPRetentionScheduleRoundTrip(t *testing.T) {
	ctx := context.Background()
	stack := newMCPTestStack(t, 20)
	withTestAutomation(t, stack, 1)
	account := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: stack.accountID}
	if err := stack.projects.SetMembership(ctx, stack.adminRef, true, "alpha", account, constants.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	key := issueMCPTestAccessKey(t, stack, `{"name":"retention","access":"metadata","lifecycleConfig":true}`, http.StatusCreated)
	project, err := stack.projects.Find(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	repository, err := stack.registry.Find(ctx, project.ID, "api")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-7 * 24 * time.Hour)
	for _, digest := range []string{mcpOldDigest, "sha256:" + strings.Repeat("d", 64)} {
		if err := stack.store.UpsertManifestObservation(ctx, repository.ID, registrydomain.ManifestObservation{
			Digest: digest, Tag: "old-" + digest[7:10], PushedAt: &old,
		}, old); err != nil {
			t.Fatal(err)
		}
	}
	session := connectMCPWithKey(t, stack, key.Secret)
	call := func(tool string, args any, output any) string {
		t.Helper()
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError {
			return result.Content[0].(*mcpsdk.TextContent).Text
		}
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, output); err != nil {
			t.Fatal(err)
		}
		return ""
	}
	base := mcp.RepositoryInput{Project: "alpha", Repository: "api"}
	var config mcp.RetentionConfig
	call("get_retention_config", base, &config)
	if config.Schedule.Enabled || config.Schedule.MaxDeletionsPerRun != constants.DefaultRetentionScheduleMaxDeletions ||
		!config.Schedule.InstallationEnabled || config.Schedule.EffectiveMaxDeletionsPerRun != 1 || config.Schedule.NextRunAt != nil {
		t.Fatalf("initial schedule = %#v", config.Schedule)
	}
	days := 2
	rules := []mcp.RetentionRule{{Enabled: true, TagPatterns: []string{"old-*"}, ExpireAfterDays: &days}}
	zero := 0
	if message := call("replace_retention_config", mcp.ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: config.PolicyVersion, Rules: rules,
		Schedule: &mcp.RetentionScheduleInput{Enabled: true, MaxDeletionsPerRun: &zero}}, &config); !strings.Contains(message, "invalid schedule") {
		t.Fatalf("zero limit accepted: %q", message)
	}
	five := 5
	call("replace_retention_config", mcp.ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: config.PolicyVersion, Rules: rules,
		Schedule: &mcp.RetentionScheduleInput{Enabled: true, MaxDeletionsPerRun: &five}}, &config)
	if !config.Schedule.Enabled || config.Schedule.MaxDeletionsPerRun != 5 || config.Schedule.EffectiveMaxDeletionsPerRun != 1 || config.Schedule.NextRunAt == nil {
		t.Fatalf("saved schedule = %#v", config.Schedule)
	}
	// Clients that predate the schedule argument keep the saved schedule.
	if message := call("replace_retention_config", map[string]any{"project": "alpha", "repository": "api",
		"expectedVersion": config.PolicyVersion, "rules": rules}, &config); message != "" || !config.Schedule.Enabled || config.Schedule.MaxDeletionsPerRun != 5 {
		t.Fatalf("legacy replacement: %q %#v", message, config.Schedule)
	}
	var simulation mcp.RetentionSimulation
	call("simulate_retention", base, &simulation)
	if simulation.EligibleCount != 2 || simulation.ScheduledDeletionCount != 1 || simulation.DeferredCount != 1 || !simulation.Schedule.Enabled {
		t.Fatalf("saved schedule simulation = %#v", simulation)
	}
	if message := call("simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base, Schedule: &mcp.RetentionScheduleInput{Enabled: false}}, &simulation); !strings.Contains(message, "expectedVersion") {
		t.Fatalf("proposed schedule without a version: %q", message)
	}
	version := config.PolicyVersion
	call("simulate_retention", mcp.SimulateRetentionInput{RepositoryInput: base, ExpectedVersion: &version, Schedule: &mcp.RetentionScheduleInput{Enabled: false}}, &simulation)
	if simulation.ScheduledDeletionCount != 0 || simulation.Schedule.Enabled {
		t.Fatalf("disabled proposal simulation = %#v", simulation)
	}
	audits, err := auditstore.New(stack.db).List(ctx, auditdomain.Filter{Action: constants.AuditRepositoryPoliciesUpdated}, foundation.PageRequest{Limit: 10})
	if err != nil || len(audits.Items) != 2 || !strings.Contains(string(audits.Items[0].Metadata), `"retentionScheduleEnabled":true`) {
		t.Fatalf("schedule audit = %#v, %v", audits.Items, err)
	}
}

func itoa(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
