package mcp

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

type RetentionWriter interface {
	ReplaceRetentionRules(context.Context, foundation.ID, foundation.ID, int, []registrydomain.Policy, *registrydomain.RetentionSchedule, foundation.PrincipalRef, foundation.ID) (*registrydomain.Repository, error)
}

// RetentionScheduleInfo describes the installation-wide background scheduler
// and, for one repository, the next window in which it is still due.
type RetentionScheduleInfo interface {
	RetentionScheduleInfo(ctx context.Context, repositoryID foundation.ID, repositoryEnabled bool) (enabled bool, installationLimit int, nextRunAt *time.Time, err error)
}

type RetentionSimulator interface {
	SimulateRetention(context.Context, *registrydomain.Repository, []registrydomain.Policy) (*registrydomain.LifecyclePreview, error)
}

type RetentionRule struct {
	Enabled                  bool     `json:"enabled" jsonschema:"whether this rule is active"`
	TagPatterns              []string `json:"tagPatterns,omitempty" jsonschema:"globs for tagged digests; omit to match all tags; untagged grace applies across the repository"`
	ExpireAfterDays          *int     `json:"expireAfterDays,omitempty" jsonschema:"minimum age in days from the last known push or first observation (1-3650)"`
	ExpireAfterDaysEnabled   *bool    `json:"expireAfterDaysEnabled,omitempty" jsonschema:"defaults to whether the corresponding limit is present"`
	KeepLast                 *int     `json:"keepLast,omitempty" jsonschema:"retain this many of the newest distinct matching manifest digests (1-10000)"`
	KeepLastEnabled          *bool    `json:"keepLastEnabled,omitempty" jsonschema:"defaults to whether the corresponding limit is present"`
	UntaggedGraceDays        *int     `json:"untaggedGraceDays,omitempty" jsonschema:"days since a digest lost its last tag or was first observed without tags (1-3650)"`
	UntaggedGraceDaysEnabled *bool    `json:"untaggedGraceDaysEnabled,omitempty" jsonschema:"defaults to whether the corresponding limit is present"`
}

type RetentionConfig struct {
	PolicyVersion int               `json:"policyVersion"`
	CanSave       bool              `json:"canSave"`
	Rules         []RetentionRule   `json:"rules"`
	FixedRules    []RetentionRule   `json:"fixedRules" jsonschema:"retention rules that also protect tags; managed in the web interface and included in simulation"`
	Schedule      RetentionSchedule `json:"schedule" jsonschema:"opt-in unattended execution of these rules in the installation's maintenance window"`
}

type RetentionSchedule struct {
	Enabled                     bool       `json:"enabled" jsonschema:"whether this repository's retention runs automatically"`
	MaxDeletionsPerRun          int        `json:"maxDeletionsPerRun" jsonschema:"most eligible digests one scheduled run deletes, oldest first"`
	InstallationEnabled         bool       `json:"installationEnabled" jsonschema:"whether the installation runs scheduled retention at all"`
	EffectiveMaxDeletionsPerRun int        `json:"effectiveMaxDeletionsPerRun" jsonschema:"maxDeletionsPerRun capped by the installation-wide limit"`
	NextRunAt                   *time.Time `json:"nextRunAt,omitempty" jsonschema:"start of the next window in which this repository is due"`
}

type RetentionScheduleInput struct {
	Enabled            bool `json:"enabled" jsonschema:"run these retention rules automatically in each maintenance window"`
	MaxDeletionsPerRun *int `json:"maxDeletionsPerRun,omitempty" jsonschema:"1-1000; defaults to the current value"`
}

type ReplaceRetentionInput struct {
	RepositoryInput
	ExpectedVersion int                     `json:"expectedVersion" jsonschema:"current policyVersion returned by get_retention_config"`
	Rules           []RetentionRule         `json:"rules" jsonschema:"complete replacement for editable retention rules; [] clears them"`
	Schedule        *RetentionScheduleInput `json:"schedule,omitempty" jsonschema:"scheduled-retention setting; omit to keep the current one"`
}

type SimulateRetentionInput struct {
	RepositoryInput
	ExpectedVersion *int                    `json:"expectedVersion,omitempty" jsonschema:"current policyVersion; required when supplying proposed rules or schedule"`
	Rules           *[]RetentionRule        `json:"rules,omitempty" jsonschema:"proposed replacement; omit to evaluate saved rules; [] simulates clearing editable rules"`
	Schedule        *RetentionScheduleInput `json:"schedule,omitempty" jsonschema:"proposed scheduled-retention setting; omit to use the saved one"`
	AfterDigest     string                  `json:"afterDigest,omitempty" jsonschema:"nextAfterDigest from the previous page; reuse the same rules and version"`
	Limit           int                     `json:"limit,omitempty" jsonschema:"maximum digests to return, 1-100, default 25"`
}

type RetentionDecision struct {
	Digest       string   `json:"digest"`
	Tags         []string `json:"tags"`
	Decision     string   `json:"decision" jsonschema:"eligible, retained, or blocked"`
	Reasons      []string `json:"reasons"`
	ChildDigests []string `json:"childDigests,omitempty"`
}

type RetentionSimulation struct {
	PolicyVersion          int                 `json:"policyVersion"`
	EvaluatorVersion       int                 `json:"evaluatorVersion"`
	EvaluatedAt            time.Time           `json:"evaluatedAt"`
	EligibleCount          int                 `json:"eligibleCount"`
	RetainedCount          int                 `json:"retainedCount"`
	BlockedCount           int                 `json:"blockedCount"`
	Schedule               RetentionSchedule   `json:"schedule" jsonschema:"saved or proposed scheduled-retention setting"`
	ScheduledDeletionCount int                 `json:"scheduledDeletionCount" jsonschema:"eligible digests the next scheduled run would delete; 0 when the schedule or the installation scheduler is off"`
	DeferredCount          int                 `json:"deferredCount" jsonschema:"eligible digests beyond the per-run limit, left for later windows"`
	Items                  []RetentionDecision `json:"items"`
	NextAfterDigest        string              `json:"nextAfterDigest,omitempty"`
}

var (
	errRetentionGrantRequired = errors.New("a service-account key with the lifecycle configuration grant is required")
	errRetentionRulesRequired = errors.New("rules must be an array; use [] to clear editable rules")
	errRetentionVersion       = errors.New("expectedVersion must match the current policyVersion; reload the retention configuration")
	errInvalidRetentionRules  = errors.New("invalid retention rules: check enabled limits, tag globs, and the total limit of 16 repository policies")
	errRetentionBusy          = errors.New("lifecycle execution is in progress; retry after it finishes")
	errRetentionSchedule      = errors.New("invalid schedule: maxDeletionsPerRun must be between 1 and 1000")
)

func (t *tools) getRetentionConfig(ctx context.Context, principal foundation.PrincipalRef, input RepositoryInput) (RetentionConfig, error) {
	target, err := t.retentionRepository(ctx, principal, input)
	if err != nil {
		return RetentionConfig{}, err
	}
	return t.retentionConfigDTO(ctx, target, t.RetentionWriter != nil && lifecycleConfigKeyID(ctx) != "")
}

func (t *tools) replaceRetentionConfig(ctx context.Context, principal foundation.PrincipalRef, input ReplaceRetentionInput) (RetentionConfig, error) {
	target, err := t.retentionRepository(ctx, principal, input.RepositoryInput)
	if err != nil {
		return RetentionConfig{}, err
	}
	keyID := lifecycleConfigKeyID(ctx)
	if keyID == "" {
		return RetentionConfig{}, errRetentionGrantRequired
	}
	if input.Rules == nil {
		return RetentionConfig{}, errRetentionRulesRequired
	}
	if input.ExpectedVersion != target.PolicyVersion {
		return RetentionConfig{}, errRetentionVersion
	}
	schedule, err := proposedSchedule(target.RetentionSchedule, input.Schedule)
	if err != nil {
		return RetentionConfig{}, err
	}
	if t.RetentionWriter == nil {
		return RetentionConfig{}, errUnavailable
	}
	saved, err := t.RetentionWriter.ReplaceRetentionRules(ctx, target.ProjectID, target.ID, input.ExpectedVersion, retentionPolicies(input.Rules), schedule, principal, keyID)
	if err != nil {
		return RetentionConfig{}, t.retentionError(ctx, "replace retention rules", err)
	}
	return t.retentionConfigDTO(ctx, saved, true)
}

// proposedSchedule converts a tool argument, keeping the current deletion
// limit when it is omitted. A nil argument keeps the whole saved setting.
func proposedSchedule(current registrydomain.RetentionSchedule, input *RetentionScheduleInput) (*registrydomain.RetentionSchedule, error) {
	if input == nil {
		return nil, nil
	}
	schedule := registrydomain.RetentionSchedule{Enabled: input.Enabled, MaxDeletionsPerRun: current.MaxDeletionsPerRun}
	if input.MaxDeletionsPerRun != nil {
		schedule.MaxDeletionsPerRun = *input.MaxDeletionsPerRun
	}
	if schedule.MaxDeletionsPerRun == 0 && input.MaxDeletionsPerRun == nil {
		schedule.MaxDeletionsPerRun = constants.DefaultRetentionScheduleMaxDeletions
	}
	if schedule.MaxDeletionsPerRun < 1 || schedule.MaxDeletionsPerRun > constants.MaxRetentionScheduleDeletions {
		return nil, errRetentionSchedule
	}
	return &schedule, nil
}

func (t *tools) retentionScheduleDTO(ctx context.Context, repositoryID foundation.ID, schedule registrydomain.RetentionSchedule) (RetentionSchedule, error) {
	output := RetentionSchedule{
		Enabled: schedule.Enabled, MaxDeletionsPerRun: schedule.MaxDeletionsPerRun,
		EffectiveMaxDeletionsPerRun: schedule.MaxDeletionsPerRun,
	}
	if t.RetentionSchedule == nil {
		return output, nil
	}
	enabled, limit, next, err := t.RetentionSchedule.RetentionScheduleInfo(ctx, repositoryID, schedule.Enabled)
	if err != nil {
		return RetentionSchedule{}, t.internal(ctx, "read retention schedule", err)
	}
	output.InstallationEnabled = enabled
	if limit > 0 && limit < output.EffectiveMaxDeletionsPerRun {
		output.EffectiveMaxDeletionsPerRun = limit
	}
	if enabled && schedule.Enabled {
		output.NextRunAt = next
	}
	return output, nil
}

func (t *tools) simulateRetention(ctx context.Context, principal foundation.PrincipalRef, input SimulateRetentionInput) (RetentionSimulation, error) {
	target, err := t.retentionRepository(ctx, principal, input.RepositoryInput)
	if err != nil {
		return RetentionSimulation{}, err
	}
	if ((input.Rules != nil || input.Schedule != nil) && input.ExpectedVersion == nil) ||
		(input.ExpectedVersion != nil && *input.ExpectedVersion != target.PolicyVersion) {
		return RetentionSimulation{}, errRetentionVersion
	}
	page, err := (Page{Limit: input.Limit}).request("")
	if err != nil {
		return RetentionSimulation{}, err
	}
	if input.AfterDigest != "" {
		if err := validDigest(input.AfterDigest); err != nil {
			return RetentionSimulation{}, err
		}
	}
	if t.RetentionSimulator == nil {
		return RetentionSimulation{}, errUnavailable
	}
	schedule, err := proposedSchedule(target.RetentionSchedule, input.Schedule)
	if err != nil {
		return RetentionSimulation{}, err
	}
	if schedule == nil {
		schedule = &target.RetentionSchedule
	}
	var proposed []registrydomain.Policy
	if input.Rules != nil {
		proposed = retentionPolicies(*input.Rules)
	}
	result, err := t.RetentionSimulator.SimulateRetention(ctx, target, proposed)
	if err != nil {
		return RetentionSimulation{}, t.retentionError(ctx, "simulate retention rules", err)
	}
	start := sort.Search(len(result.Items), func(i int) bool { return result.Items[i].Digest > input.AfterDigest })
	end := min(start+page.Limit, len(result.Items))
	scheduleDTO, err := t.retentionScheduleDTO(ctx, target.ID, *schedule)
	if err != nil {
		return RetentionSimulation{}, err
	}
	output := RetentionSimulation{
		PolicyVersion: result.PolicyVersion, EvaluatorVersion: result.EvaluatorVersion, EvaluatedAt: result.InventoryAt,
		EligibleCount: result.EligibleCount, RetainedCount: result.RetainedCount, BlockedCount: result.BlockedCount,
		Schedule: scheduleDTO,
		Items: mapItems(result.Items[start:end], func(item registrydomain.LifecyclePreviewItem) RetentionDecision {
			return RetentionDecision{Digest: item.Digest, Tags: append([]string{}, item.Tags...), Decision: item.Decision, Reasons: item.Reasons, ChildDigests: item.ChildDigests}
		}),
	}
	if end < len(result.Items) {
		output.NextAfterDigest = result.Items[end-1].Digest
	}
	if scheduleDTO.Enabled && scheduleDTO.InstallationEnabled {
		output.ScheduledDeletionCount = min(result.EligibleCount, scheduleDTO.EffectiveMaxDeletionsPerRun)
		output.DeferredCount = result.EligibleCount - output.ScheduledDeletionCount
	}
	return output, nil
}

func (t *tools) retentionRepository(ctx context.Context, principal foundation.PrincipalRef, input RepositoryInput) (*registrydomain.Repository, error) {
	project, err := t.manageableProject(ctx, principal, input.Project)
	if err != nil {
		return nil, err
	}
	if err := validRepository(input.Repository); err != nil {
		return nil, err
	}
	target, err := t.Repositories.Find(ctx, project.ID, input.Repository)
	if err != nil {
		return nil, t.retentionError(ctx, "find retention configuration repository", err)
	}
	return target, nil
}

func (t *tools) retentionError(ctx context.Context, operation string, err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return errRepositoryNotFound
	case errors.Is(err, registrydomain.ErrPolicyVersionChanged):
		return errRetentionVersion
	case errors.Is(err, registryapp.ErrInvalidRetentionRules):
		return errInvalidRetentionRules
	case errors.Is(err, registryapp.ErrRepositoryPolicyBusy):
		return errRetentionBusy
	default:
		return t.internal(ctx, operation, err)
	}
}

func (t *tools) retentionConfigDTO(ctx context.Context, target *registrydomain.Repository, canSave bool) (RetentionConfig, error) {
	schedule, err := t.retentionScheduleDTO(ctx, target.ID, target.RetentionSchedule)
	if err != nil {
		return RetentionConfig{}, err
	}
	editable, fixed := registryapp.RetentionRules(target.Policies)
	return RetentionConfig{PolicyVersion: target.PolicyVersion, CanSave: canSave,
		Rules: mapItems(editable, retentionRuleDTO), FixedRules: mapItems(fixed, retentionRuleDTO),
		Schedule: schedule}, nil
}

func retentionRuleDTO(policy registrydomain.Policy) RetentionRule {
	return RetentionRule{
		Enabled: policy.Enabled, TagPatterns: policy.TagPatterns,
		ExpireAfterDays: policy.ExpireAfterDays, ExpireAfterDaysEnabled: policy.ExpireAfterDaysEnabled,
		KeepLast: policy.KeepLast, KeepLastEnabled: policy.KeepLastEnabled,
		UntaggedGraceDays: policy.UntaggedGraceDays, UntaggedGraceDaysEnabled: policy.UntaggedGraceDaysEnabled,
	}
}

func retentionPolicies(rules []RetentionRule) []registrydomain.Policy {
	return mapItems(rules, func(rule RetentionRule) registrydomain.Policy {
		return registrydomain.Policy{
			Type: constants.RepositoryPolicyRetention, Enabled: rule.Enabled, TagPatterns: rule.TagPatterns,
			ExpireAfterDays: rule.ExpireAfterDays, ExpireAfterDaysEnabled: rule.ExpireAfterDaysEnabled,
			KeepLast: rule.KeepLast, KeepLastEnabled: rule.KeepLastEnabled,
			UntaggedGraceDays: rule.UntaggedGraceDays, UntaggedGraceDaysEnabled: rule.UntaggedGraceDaysEnabled,
		}
	})
}
