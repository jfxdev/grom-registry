package main

import (
	"context"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
)

// scheduledRetention adapts Registry and Projects application services to the
// scheduler's narrow capability, resolving project slugs through Projects.
type scheduledRetention struct {
	lifecycle *registryapp.LifecycleService
	projects  *projectapp.Service
	slugs     map[foundation.ID]string
}

func (r *scheduledRetention) ScheduledRetentionTargets(ctx context.Context) ([]automation.RetentionTarget, error) {
	repositories, err := r.lifecycle.ListScheduledRetention(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := r.projects.List(ctx, foundation.PrincipalRef{Kind: constants.SystemPrincipalKind, ID: foundation.ID(constants.SystemPrincipalID)}, true)
	if err != nil {
		return nil, err
	}
	r.slugs = make(map[foundation.ID]string, len(projects))
	for _, project := range projects {
		r.slugs[project.ID] = project.Slug
	}
	targets := make([]automation.RetentionTarget, 0, len(repositories))
	for _, repository := range repositories {
		if _, ok := r.slugs[repository.ProjectID]; ok {
			targets = append(targets, automation.RetentionTarget{RepositoryID: repository.ID, ProjectID: repository.ProjectID})
		}
	}
	return targets, nil
}

func (r *scheduledRetention) RunScheduledRetention(ctx context.Context, target automation.RetentionTarget, limit int, window time.Time) (automation.RetentionResult, error) {
	outcome, err := r.lifecycle.RunScheduledRetention(ctx, target.RepositoryID, r.slugs[target.ProjectID], limit, window)
	return automation.RetentionResult{
		Status: outcome.Status, Message: outcome.Message, RunID: outcome.RunID.String(), Retry: outcome.Retry,
	}, err
}

func (r *scheduledRetention) ExecutionActive(ctx context.Context) (bool, error) {
	return r.lifecycle.ExecutionActive(ctx)
}

func (r *scheduledRetention) LatestManifestDeletion(ctx context.Context) (*time.Time, error) {
	return r.lifecycle.LatestManifestDeletion(ctx)
}
