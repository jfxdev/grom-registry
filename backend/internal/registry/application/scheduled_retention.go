package application

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

// ScheduledRetentionOutcome summarizes one scheduled retention attempt. Its
// message is safe to show to project administrators. Retry reports a
// transient conflict that should be attempted again in the same window.
type ScheduledRetentionOutcome struct {
	Status   string
	Message  string
	RunID    foundation.ID
	Deleted  int
	Skipped  int
	Failed   int
	Deferred int
	Retry    bool
}

func systemPrincipal() foundation.PrincipalRef {
	return foundation.PrincipalRef{Kind: constants.SystemPrincipalKind, ID: foundation.ID(constants.SystemPrincipalID)}
}

// ListScheduledRetention returns repositories that opted into scheduled
// retention.
func (s *LifecycleService) ListScheduledRetention(ctx context.Context) ([]registrydomain.Repository, error) {
	return s.store.ListScheduledRetentionRepositories(ctx)
}

// ExecutionActive reports whether any process holds a non-stale lifecycle
// lock, so blob collection can wait for running deletions.
func (s *LifecycleService) ExecutionActive(ctx context.Context) (bool, error) {
	return s.store.LifecycleLockActive(ctx, s.now().Add(-constants.LifecycleLockStaleAfter))
}

// LatestManifestDeletion returns when Grom last recorded a manifest deletion.
func (s *LifecycleService) LatestManifestDeletion(ctx context.Context) (*time.Time, error) {
	return s.store.LatestManifestDeletion(ctx)
}

// RunScheduledRetention evaluates and executes a repository's retention rules
// as the system principal. It uses the same stored preview, revalidation,
// protections, and per-digest audit trail as a manual execution, deletes at
// most min(repository limit, installationLimit) eligible digests, oldest
// first, and refuses to execute when the policy set changed after the
// repository was selected for this window.
func (s *LifecycleService) RunScheduledRetention(
	ctx context.Context,
	repositoryID foundation.ID,
	projectSlug string,
	installationLimit int,
	window time.Time,
) (ScheduledRetentionOutcome, error) {
	target, err := s.store.FindRepositoryByID(ctx, repositoryID)
	if err != nil {
		return ScheduledRetentionOutcome{}, err
	}
	if !target.RetentionSchedule.Enabled {
		return ScheduledRetentionOutcome{Status: constants.AutomationStatusSkipped, Message: "Scheduled retention is disabled for this repository."}, nil
	}
	if len(enabledRetentionPolicies(target.Policies)) == 0 {
		return ScheduledRetentionOutcome{Status: constants.AutomationStatusSkipped, Message: "The repository has no enabled retention rule."}, nil
	}
	limit := target.RetentionSchedule.MaxDeletionsPerRun
	if installationLimit > 0 && installationLimit < limit {
		limit = installationLimit
	}
	runID := foundation.NewID()
	release, err := s.lockRepository(ctx, target.ID, runID, s.now())
	if errors.Is(err, ErrRepositoryPolicyBusy) || errors.Is(err, registrydomain.ErrLifecycleRunActive) {
		return ScheduledRetentionOutcome{
			Status: constants.AutomationStatusWaiting, Retry: true,
			Message: "Another lifecycle execution or policy update is in progress; retrying in this window.",
		}, nil
	}
	if err != nil {
		return ScheduledRetentionOutcome{}, err
	}
	defer release()

	actor := systemPrincipal()
	preview, err := s.CreatePreview(ctx, target.ProjectID, projectSlug, target.Name, actor)
	if err != nil {
		return ScheduledRetentionOutcome{Status: constants.AutomationStatusFailed, Message: "Retention evaluation failed; see the server log."}, err
	}
	if preview.PolicyVersion != target.PolicyVersion {
		_ = s.store.SetLifecyclePreviewStatus(ctx, preview.ID, constants.LifecyclePreviewExpired)
		return ScheduledRetentionOutcome{
			Status: constants.AutomationStatusSkipped, Retry: true,
			Message: "The retention configuration changed during evaluation; retrying with the new version.",
		}, nil
	}
	if preview.EligibleCount == 0 {
		_ = s.store.SetLifecyclePreviewStatus(ctx, preview.ID, constants.LifecyclePreviewExpired)
		return ScheduledRetentionOutcome{Status: constants.AutomationStatusCompleted, Message: "No digest was eligible for deletion."}, nil
	}
	selected, deferred, err := s.oldestEligible(ctx, target.ID, preview.Items, limit)
	if err != nil {
		return ScheduledRetentionOutcome{Status: constants.AutomationStatusFailed, Message: "Retention evaluation failed; see the server log."}, err
	}
	reason := fmt.Sprintf("Scheduled retention for the maintenance window starting %s", window.UTC().Format(time.RFC3339))
	run, err := s.execute(ctx, target.ProjectID, projectSlug, preview.ID, reason, actor, lifecycleExecution{
		trigger: constants.AutomationTriggerScheduled, runID: runID, selected: selected,
		metadata: map[string]any{"windowAt": window.UTC(), "maxDeletions": limit, "deferred": deferred},
	})
	if errors.Is(err, ErrLifecycleRulesChanged) {
		_ = s.store.SetLifecyclePreviewStatus(ctx, preview.ID, constants.LifecyclePreviewExpired)
		return ScheduledRetentionOutcome{
			Status: constants.AutomationStatusSkipped, Retry: true,
			Message: "The retention configuration changed during evaluation; retrying with the new version.",
		}, nil
	}
	outcome := ScheduledRetentionOutcome{Deferred: deferred}
	if run != nil {
		outcome.RunID = run.ID
		for _, item := range run.Items {
			switch item.Status {
			case constants.LifecycleItemDeleted:
				outcome.Deleted++
			case constants.LifecycleItemFailed:
				outcome.Failed++
			default:
				outcome.Skipped++
			}
		}
		outcome.Status = run.Status
	}
	if err != nil {
		outcome.Status = constants.AutomationStatusFailed
		outcome.Message = "Retention execution failed; see the run history and server log."
		return outcome, err
	}
	outcome.Message = fmt.Sprintf("%d deleted, %d skipped, %d failed, %d deferred to a later window.",
		outcome.Deleted, outcome.Skipped, outcome.Failed, outcome.Deferred)
	return outcome, nil
}

// oldestEligible selects up to limit eligible digests by their last push or
// first observation, oldest first, and reports how many were left for later.
func (s *LifecycleService) oldestEligible(
	ctx context.Context, repositoryID foundation.ID, items []registrydomain.LifecyclePreviewItem, limit int,
) (map[string]struct{}, int, error) {
	inventory, err := s.store.ListManifestInventory(ctx, repositoryID)
	if err != nil {
		return nil, 0, err
	}
	ages := make(map[string]time.Time, len(inventory))
	for _, manifest := range inventory {
		ages[manifest.Digest] = lifecycleTime(manifest)
	}
	var eligible []string
	for _, item := range items {
		if item.Decision == constants.LifecycleDecisionEligible {
			eligible = append(eligible, item.Digest)
		}
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		left, right := ages[eligible[i]], ages[eligible[j]]
		if left.Equal(right) {
			return eligible[i] < eligible[j]
		}
		return left.Before(right)
	})
	selected := map[string]struct{}{}
	for index, digest := range eligible {
		if index >= limit {
			break
		}
		selected[digest] = struct{}{}
	}
	return selected, len(eligible) - len(selected), nil
}
