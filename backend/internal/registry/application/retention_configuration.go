package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

var ErrInvalidRetentionRules = errors.New("invalid retention rules")

// RetentionPolicyTransaction commits the versioned replacement and its audit
// event together, using stores bound to the same database transaction.
type RetentionPolicyTransaction func(context.Context, func(context.Context, registrydomain.RetentionPolicyWriter, AuditRecorder) error) error

func (s *RepositoryService) SetRetentionPolicyTransaction(transaction RetentionPolicyTransaction) {
	s.retentionPolicyTransaction = transaction
}

func (s *RepositoryService) ReplaceRetentionRules(
	ctx context.Context, projectID, repositoryID foundation.ID, expectedVersion int,
	rules []registrydomain.Policy, actor foundation.PrincipalRef, keyID foundation.ID,
) (*registrydomain.Repository, error) {
	if s.retentionPolicyTransaction == nil {
		return nil, errors.New("retention policy transaction is unavailable")
	}
	target, err := s.store.FindRepositoryByID(ctx, repositoryID)
	if err != nil {
		return nil, err
	}
	if target.ProjectID != projectID {
		return nil, sql.ErrNoRows
	}
	if target.PolicyVersion != expectedVersion {
		return nil, registrydomain.ErrPolicyVersionChanged
	}
	rules = append([]registrydomain.Policy(nil), rules...)
	combined, removed, err := retentionPolicyReplacement(target.Policies, rules)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	version := expectedVersion + 1
	for index := range rules {
		rule := &rules[index]
		rule.ID = foundation.NewID()
		rule.RepositoryID = repositoryID
		rule.Version = version
		rule.CreatedAt = now
		rule.UpdatedAt = now
	}
	release, err := s.policyGate.acquire(repositoryID, false)
	if err != nil {
		return nil, err
	}
	defer release()
	err = s.retentionPolicyTransaction(ctx, func(ctx context.Context, store registrydomain.RetentionPolicyWriter, audit AuditRecorder) error {
		if _, err := store.ReplaceRetentionPolicies(ctx, repositoryID, expectedVersion, removed, rules, now); err != nil {
			return err
		}
		return audit.Record(ctx, actor, constants.AuditRepositoryPoliciesUpdated, constants.AuditResourceRepository, repositoryID, map[string]any{
			"channel": "mcp", "tokenId": keyID, "previousVersion": expectedVersion,
			"version": version, "policyCount": len(combined), "retentionRuleCount": len(rules),
		})
	})
	if err != nil {
		return nil, err
	}
	target.Policies = append(combined[:len(combined)-len(rules)], rules...)
	target.PolicyVersion = version
	target.UpdatedAt = now
	return target, nil
}

// RetentionRules separates rules editable through MCP from retention policies
// that also provide an exclusion and must be maintained through the web API.
func RetentionRules(policies []registrydomain.Policy) (editable, fixed []registrydomain.Policy) {
	for _, policy := range policies {
		if policy.Type == constants.RepositoryPolicyRetention {
			if policy.ExcludeFromLifecycle {
				fixed = append(fixed, policy)
			} else {
				editable = append(editable, policy)
			}
		}
	}
	return editable, fixed
}

func retentionPolicyReplacement(existing, proposed []registrydomain.Policy) ([]registrydomain.Policy, []foundation.ID, error) {
	combined := make([]registrydomain.Policy, 0, len(existing)+len(proposed))
	var removed []foundation.ID
	for _, policy := range existing {
		if policy.Type == constants.RepositoryPolicyRetention && !policy.ExcludeFromLifecycle {
			removed = append(removed, policy.ID)
		} else {
			combined = append(combined, policy)
		}
	}
	for _, policy := range proposed {
		if policy.Type != constants.RepositoryPolicyRetention || policy.ExcludeFromLifecycle {
			return nil, nil, ErrInvalidRetentionRules
		}
	}
	combined = append(combined, proposed...)
	if err := validatePolicies(combined); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidRetentionRules, err)
	}
	return combined, removed, nil
}

// SimulateRetention uses recorded inventory and never creates an executable
// preview. A nil proposal selects the repository's saved rules.
func (s *LifecycleService) SimulateRetention(
	ctx context.Context, repository *registrydomain.Repository, proposal []registrydomain.Policy,
) (*registrydomain.LifecyclePreview, error) {
	policies := repository.Policies
	if proposal != nil {
		var err error
		policies, _, err = retentionPolicyReplacement(policies, proposal)
		if err != nil {
			return nil, err
		}
	}
	inventory, err := s.store.ListManifestInventory(ctx, repository.ID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	result := &registrydomain.LifecyclePreview{
		PolicyVersion: repository.PolicyVersion, EvaluatorVersion: constants.LifecycleEvaluatorVersion,
		InventoryAt: now, Items: evaluateLifecycleRules(policies, enabledRetentionPolicies(policies), inventory, now),
	}
	for _, item := range result.Items {
		countLifecycleDecision(result, item.Decision)
	}
	return result, nil
}
