package main

import (
	"context"
	"errors"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	"github.com/jfxdev/grom/backend/internal/platform/registrymaintenance"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
	projectdomain "github.com/jfxdev/grom/backend/internal/projects/domain"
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

// projectLister and projectUsageReader are the narrow Projects and Registry
// capabilities the accounted-storage refresh needs.
type projectLister interface {
	List(context.Context, foundation.PrincipalRef, bool) ([]projectdomain.Project, error)
}

type projectUsageReader interface {
	ProjectUsages(context.Context, []foundation.ID) map[foundation.ID]foundation.AccountedStorageUsage
}

// errAccountedUsageUnavailable makes the refresh keep the previous series and
// retry sooner instead of publishing a partial snapshot.
var errAccountedUsageUnavailable = errors.New("accounted storage usage is unavailable")

// accountedStorageSource reads the stored per-project accounted-usage
// snapshots through the Projects and Registry application services.
func accountedStorageSource(projects projectLister, inventory projectUsageReader) func(context.Context) (map[string]int64, error) {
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
		return readyAccountedBytes(slugs, inventory.ProjectUsages(ctx, ids))
	}
}

// readyAccountedBytes keeps only ready snapshots. Pending and stale projects are
// left out rather than reported with an unreconciled value, and an unavailable
// or unknown status fails the whole refresh.
func readyAccountedBytes(slugs map[foundation.ID]string, usages map[foundation.ID]foundation.AccountedStorageUsage) (map[string]int64, error) {
	result := make(map[string]int64, len(usages))
	for id, usage := range usages {
		switch usage.Status {
		case constants.StorageUsageReady:
			slug, known := slugs[id]
			if known && usage.AccountedBytes != nil {
				result[slug] = *usage.AccountedBytes
			}
		case constants.StorageUsagePending, constants.StorageUsageStale:
		default:
			return nil, errAccountedUsageUnavailable
		}
	}
	return result, nil
}

// The telemetry sink satisfies the narrow metrics interfaces of the services
// it observes.
var (
	_ registryapp.OperationMetrics        = (*telemetry.Metrics)(nil)
	_ automation.GarbageCollectionMetrics = (*telemetry.Metrics)(nil)
	_ registryapp.ScopeDecisionObserver   = (*telemetry.Metrics)(nil).TokenScopeAction
)
