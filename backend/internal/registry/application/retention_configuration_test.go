package application

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

type retentionPolicyWriterFunc func(context.Context, foundation.ID, int, []foundation.ID, []registrydomain.Policy, time.Time) (int, error)

func (f retentionPolicyWriterFunc) ReplaceRetentionPolicies(ctx context.Context, repository foundation.ID, version int, removed []foundation.ID, policies []registrydomain.Policy, _ *registrydomain.RetentionSchedule, at time.Time) (int, error) {
	return f(ctx, repository, version, removed, policies, at)
}

type retentionPolicyAuditFunc func(context.Context, foundation.PrincipalRef, string, string, foundation.ID, map[string]any) error

func (f retentionPolicyAuditFunc) Record(ctx context.Context, actor foundation.PrincipalRef, action, kind string, resource foundation.ID, metadata map[string]any) error {
	return f(ctx, actor, action, kind, resource, metadata)
}

func TestReplaceRetentionRulesPersistsAndAuditsOnlyEditableRules(t *testing.T) {
	ctx := context.Background()
	actor := foundation.PrincipalRef{Kind: constants.PrincipalServiceAccount, ID: "agent"}
	const project, repositoryID, key = foundation.ID("project"), foundation.ID("api"), foundation.ID("key")
	age := 2
	rule := registrydomain.Policy{ID: "old", Type: constants.RepositoryPolicyRetention, Enabled: true, ExpireAfterDays: &age}
	fixed := rule
	fixed.ID, fixed.ExcludeFromLifecycle, fixed.TagPatterns = "fixed", true, []string{"stable"}
	protected := registrydomain.Policy{ID: "protected", Type: constants.RepositoryPolicyTagProtection, Enabled: true, PreventDeletion: true, TagPatterns: []string{"prod"}}
	store := &repositoryLifecycleStore{repository: &registrydomain.Repository{
		ID: repositoryID, ProjectID: project, PolicyVersion: 3, Policies: []registrydomain.Policy{rule, fixed, protected},
	}}
	service := NewRepositoryService(store)
	var writeCalls, auditCalls int
	var writeErr error
	service.SetRetentionPolicyTransaction(func(ctx context.Context, write func(context.Context, registrydomain.RetentionPolicyWriter, AuditRecorder) error) error {
		return write(ctx, retentionPolicyWriterFunc(func(_ context.Context, id foundation.ID, version int, removed []foundation.ID, rules []registrydomain.Policy, at time.Time) (int, error) {
			writeCalls++
			if id != repositoryID || version != 3 || !slices.Equal(removed, []foundation.ID{"old"}) || len(rules) != 1 ||
				rules[0].ID == "" || rules[0].ID == rule.ID || rules[0].Version != 4 ||
				rules[0].RepositoryID != repositoryID || !rules[0].CreatedAt.Equal(at) {
				t.Fatalf("unexpected policy write: %#v, replacing %v at %v", rules, removed, at)
			}
			return 4, writeErr
		}), retentionPolicyAuditFunc(func(_ context.Context, principal foundation.PrincipalRef, action, kind string, id foundation.ID, metadata map[string]any) error {
			auditCalls++
			if principal != actor || action != constants.AuditRepositoryPoliciesUpdated || kind != constants.AuditResourceRepository ||
				id != repositoryID || metadata["tokenId"] != key || metadata["previousVersion"] != 3 ||
				metadata["version"] != 4 || metadata["policyCount"] != 3 {
				t.Fatalf("unexpected audit: %v %s %s %s %v", principal, action, kind, id, metadata)
			}
			return nil
		}))
	})
	for _, tc := range []struct {
		project foundation.ID
		version int
		rule    registrydomain.Policy
		want    error
	}{
		{"other-project", 3, rule, sql.ErrNoRows},
		{project, 2, rule, registrydomain.ErrPolicyVersionChanged},
		{project, 3, fixed, ErrInvalidRetentionRules},
		{project, 3, registrydomain.Policy{Type: constants.RepositoryPolicyRetention, Enabled: true}, ErrInvalidRetentionRules},
	} {
		if _, err := service.ReplaceRetentionRules(ctx, tc.project, repositoryID, tc.version, []registrydomain.Policy{tc.rule}, nil, actor, key); !errors.Is(err, tc.want) {
			t.Fatalf("expected %v, got %v", tc.want, err)
		}
	}
	if writeCalls != 0 || auditCalls != 0 {
		t.Fatal("invalid requests changed state")
	}
	writeErr = registrydomain.ErrPolicyVersionChanged
	if _, err := service.ReplaceRetentionRules(ctx, project, repositoryID, 3, []registrydomain.Policy{rule}, nil, actor, key); !errors.Is(err, writeErr) || auditCalls != 0 {
		t.Fatalf("failed persistence must not audit a save: err=%v audits=%d", err, auditCalls)
	}
	writeErr = nil
	saved, err := service.ReplaceRetentionRules(ctx, project, repositoryID, 3, []registrydomain.Policy{rule}, nil, actor, key)
	if err != nil || auditCalls != 1 || saved.PolicyVersion != 4 {
		t.Fatalf("save = %#v, %v, audits=%d", saved, err, auditCalls)
	}
	editable, preserved := RetentionRules(saved.Policies)
	if len(editable) != 1 || editable[0].ID == "old" || len(preserved) != 1 || preserved[0].ID != "fixed" ||
		!slices.ContainsFunc(saved.Policies, func(policy registrydomain.Policy) bool { return policy.ID == "protected" }) {
		t.Fatalf("unexpected rule set: %#v", saved.Policies)
	}
}

func TestSimulateRetentionUsesInventoryAndPreservesProtection(t *testing.T) {
	now := time.Now().UTC()
	repository := &registrydomain.Repository{ID: "api", PolicyVersion: 4, Policies: []registrydomain.Policy{
		{Type: constants.RepositoryPolicyTagProtection, Enabled: true, PreventDeletion: true, TagPatterns: []string{"prod"}},
	}}
	store := &lifecycleExecutionStore{repository: repository, inventory: []registrydomain.ManifestInventory{
		{Digest: "sha256:protected", Tags: []string{"prod", "dev-one"}, State: constants.InventoryStateActive, FirstSeenAt: now.Add(-72 * time.Hour)},
		{Digest: "sha256:eligible", Tags: []string{"dev-two"}, State: constants.InventoryStateActive, FirstSeenAt: now.Add(-72 * time.Hour)},
	}}
	service := NewLifecycleService(store, nil, nil, nil, NewRepositoryService(store))
	service.now = func() time.Time { return now }
	ctx := context.Background()
	age := 2
	proposal := []registrydomain.Policy{{Type: constants.RepositoryPolicyRetention, Enabled: true, ExpireAfterDays: &age, TagPatterns: []string{"dev-*"}}}
	preview, err := service.SimulateRetention(ctx, repository, proposal)
	if err != nil || preview.ID != "" || preview.PolicyVersion != 4 || preview.EligibleCount != 1 || preview.BlockedCount != 1 {
		t.Fatalf("unexpected draft result: %#v, %v", preview, err)
	}
	saved, err := service.SimulateRetention(ctx, repository, nil)
	if err != nil || saved.EligibleCount != 0 || saved.BlockedCount != 1 || saved.RetainedCount != 1 || len(repository.Policies) != 1 {
		t.Fatalf("simulation modified saved rules: %#v, %v", saved, err)
	}
	proposal[0].TagPatterns = []string{"["}
	if _, err := service.SimulateRetention(ctx, repository, proposal); !errors.Is(err, ErrInvalidRetentionRules) {
		t.Fatalf("invalid proposal returned %v", err)
	}
}
