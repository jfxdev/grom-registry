package main

import (
	"context"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	"github.com/jfxdev/grom/backend/internal/platform/registrymaintenance"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
)

// physicalStorageSource measures regular-file bytes through the registry
// maintenance agent, or is nil when the agent is not configured.
func physicalStorageSource(client *registrymaintenance.Client) func(context.Context) (int64, error) {
	if client == nil {
		return nil
	}
	return func(ctx context.Context) (int64, error) {
		storage, err := client.Storage(ctx)
		return storage.UsedBytes, err
	}
}

// accountedStorageSource reads the stored per-project accounted-usage
// snapshots through the Projects and Registry application services. Projects
// whose snapshot is still pending are left out rather than reported as zero.
func accountedStorageSource(projects *projectapp.Service, inventory *registryapp.InventoryService) func(context.Context) (map[string]int64, error) {
	system := foundation.PrincipalRef{Kind: constants.SystemPrincipalKind, ID: foundation.ID(constants.SystemPrincipalID)}
	return func(ctx context.Context) (map[string]int64, error) {
		all, err := projects.List(ctx, system, true)
		if err != nil {
			return nil, err
		}
		ids := make([]foundation.ID, 0, len(all))
		slugs := make(map[foundation.ID]string, len(all))
		for _, project := range all {
			ids = append(ids, project.ID)
			slugs[project.ID] = project.Slug
		}
		result := make(map[string]int64, len(ids))
		for id, usage := range inventory.ProjectUsages(ctx, ids) {
			if usage.AccountedBytes != nil {
				result[slugs[id]] = *usage.AccountedBytes
			}
		}
		return result, nil
	}
}

// The telemetry sink satisfies the narrow metrics interfaces of the services
// it observes.
var (
	_ registryapp.OperationMetrics        = (*telemetry.Metrics)(nil)
	_ automation.GarbageCollectionMetrics = (*telemetry.Metrics)(nil)
	_ registryapp.ScopeDecisionObserver   = (*telemetry.Metrics)(nil).TokenScopeAction
)
