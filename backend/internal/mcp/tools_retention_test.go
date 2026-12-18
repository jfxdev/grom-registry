package mcp

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

type retentionWriterFunc func(context.Context, foundation.ID, foundation.ID, int, []registrydomain.Policy, *registrydomain.RetentionSchedule, foundation.PrincipalRef, foundation.ID) (*registrydomain.Repository, error)

func (f retentionWriterFunc) ReplaceRetentionRules(ctx context.Context, project, repository foundation.ID, version int, rules []registrydomain.Policy, schedule *registrydomain.RetentionSchedule, actor foundation.PrincipalRef, key foundation.ID) (*registrydomain.Repository, error) {
	return f(ctx, project, repository, version, rules, schedule, actor, key)
}

type retentionSimulatorFunc func(context.Context, *registrydomain.Repository, []registrydomain.Policy) (*registrydomain.LifecyclePreview, error)

func (f retentionSimulatorFunc) SimulateRetention(ctx context.Context, repository *registrydomain.Repository, rules []registrydomain.Policy) (*registrydomain.LifecyclePreview, error) {
	return f(ctx, repository, rules)
}

func TestRetentionToolAuthorizationAndReplacement(t *testing.T) {
	tools := &tools{Deps: newTestDeps()}
	base := RepositoryInput{Project: "alpha", Repository: "api"}
	key := foundation.ID("grant-key")
	ctx := WithAccessKey(context.Background(), admin, key, true)
	limit := 5
	const currentVersion = 3
	rule := RetentionRule{Enabled: true, KeepLast: &limit, TagPatterns: []string{"dev-*"}}
	input := ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: currentVersion, Rules: []RetentionRule{rule}}
	calls := 0
	var transactionErr error
	tools.RetentionWriter = retentionWriterFunc(func(_ context.Context, project, repository foundation.ID, version int, rules []registrydomain.Policy, _ *registrydomain.RetentionSchedule, actor foundation.PrincipalRef, keyID foundation.ID) (*registrydomain.Repository, error) {
		calls++
		if project != alphaProject.ID || repository != "api-id" || version != currentVersion || actor != admin || keyID != key ||
			len(rules) != 1 || rules[0].Type != constants.RepositoryPolicyRetention || rules[0].ExcludeFromLifecycle {
			t.Fatalf("unexpected replacement request")
		}
		return &registrydomain.Repository{PolicyVersion: version + 1, Policies: rules}, transactionErr
	})
	for _, tc := range []struct {
		name      string
		principal foundation.PrincipalRef
		ctx       context.Context
		input     ReplaceRetentionInput
		want      error
	}{
		{"reader with the grant", reader, WithAccessKey(context.Background(), reader, key, true), input, errProjectNotFound},
		{"Viewer with project Admin role", viewerAdmin, WithAccessKey(context.Background(), viewerAdmin, key, true), input, errRetentionGrantRequired},
		{"admin without the grant", admin, WithAccessKey(context.Background(), admin, key, false), input, errRetentionGrantRequired},
		{"nil rule list", admin, ctx, ReplaceRetentionInput{RepositoryInput: base}, errRetentionRulesRequired},
		{"stale version", admin, ctx, ReplaceRetentionInput{RepositoryInput: base, ExpectedVersion: 1, Rules: input.Rules}, errRetentionVersion},
		{"missing repository", admin, ctx, ReplaceRetentionInput{RepositoryInput: RepositoryInput{Project: "alpha", Repository: "missing"}, Rules: input.Rules}, errRepositoryNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tools.replaceRetentionConfig(tc.ctx, tc.principal, tc.input); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	if calls != 0 {
		t.Fatal("a rejected tool call reached the writer")
	}
	config, err := tools.getRetentionConfig(ctx, admin, base)
	if err != nil || !config.CanSave || config.PolicyVersion != currentVersion {
		t.Fatalf("unexpected config: %#v, %v", config, err)
	}
	config, err = tools.replaceRetentionConfig(ctx, admin, input)
	if err != nil || !config.CanSave || config.PolicyVersion != currentVersion+1 || !reflect.DeepEqual(config.Rules, input.Rules) {
		t.Fatalf("unexpected saved config: %#v, %v", config, err)
	}
	transactionErr = registrydomain.ErrPolicyVersionChanged
	if _, err := tools.replaceRetentionConfig(ctx, admin, input); !errors.Is(err, errRetentionVersion) {
		t.Fatalf("raced replacement returned %v", err)
	}
	transactionErr = registryapp.ErrRepositoryPolicyBusy
	if _, err := tools.replaceRetentionConfig(ctx, admin, input); !errors.Is(err, errRetentionBusy) {
		t.Fatalf("replacement during lifecycle returned %v", err)
	}
}

func TestRetentionSimulationExplicitClearAndPagination(t *testing.T) {
	tools := &tools{Deps: newTestDeps()}
	ctx := context.Background()
	rules := []RetentionRule{}
	version := 3
	input := SimulateRetentionInput{RepositoryInput: RepositoryInput{Project: "alpha", Repository: "api"}, Rules: &rules, ExpectedVersion: &version, Limit: 1}
	tools.RetentionSimulator = retentionSimulatorFunc(func(_ context.Context, target *registrydomain.Repository, proposal []registrydomain.Policy) (*registrydomain.LifecyclePreview, error) {
		if target.ID != "api-id" || proposal == nil || len(proposal) != 0 {
			t.Fatalf("explicit clear was not passed to the evaluator: %#v", proposal)
		}
		return &registrydomain.LifecyclePreview{
			BlockedCount: 1, EligibleCount: 1, Items: []registrydomain.LifecyclePreviewItem{
				{Digest: subjectDigest, Decision: constants.LifecycleDecisionEligible, ChildDigests: []string{missingDigest}},
				{Digest: sbomDigest, Decision: constants.LifecycleDecisionBlocked, Reasons: []string{"OCI referrer"}},
			},
		}, nil
	})
	initial, err := tools.simulateRetention(ctx, admin, input)
	if err != nil || initial.NextAfterDigest != subjectDigest || len(initial.Items) != 1 ||
		len(initial.Items[0].ChildDigests) != 1 || initial.Items[0].ChildDigests[0] != missingDigest {
		t.Fatalf("first page = %#v, %v", initial, err)
	}
	input.AfterDigest = initial.NextAfterDigest
	last, err := tools.simulateRetention(ctx, admin, input)
	if err != nil || last.NextAfterDigest != "" || len(last.Items) != 1 || last.Items[0].Digest != sbomDigest ||
		last.BlockedCount != initial.BlockedCount || last.EligibleCount != initial.EligibleCount {
		t.Fatalf("second page = %#v, %v", last, err)
	}
	input.ExpectedVersion = nil
	if _, err := tools.simulateRetention(ctx, admin, input); !errors.Is(err, errRetentionVersion) {
		t.Fatalf("proposal with no version returned %v", err)
	}
	input.ExpectedVersion = &version
	tools.RetentionSimulator = retentionSimulatorFunc(func(context.Context, *registrydomain.Repository, []registrydomain.Policy) (*registrydomain.LifecyclePreview, error) {
		return nil, registryapp.ErrInvalidRetentionRules
	})
	if _, err := tools.simulateRetention(ctx, admin, input); !errors.Is(err, errInvalidRetentionRules) {
		t.Fatalf("invalid proposal returned %v", err)
	}
}
