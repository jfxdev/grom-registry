package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
	projectdomain "github.com/jfxdev/grom/backend/internal/projects/domain"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
)

// The services report outcome strings that telemetry normalises against its
// own closed sets; a drift would silently turn every value into "other".
func TestReportedOutcomesMatchTelemetryLabels(t *testing.T) {
	for _, pair := range [][2]string{
		{automation.CollectionCompleted, telemetry.GCCompleted},
		{automation.CollectionFailed, telemetry.GCFailed},
		{automation.CollectionBusy, telemetry.GCBusy},
		{automation.CollectionNotStarted, telemetry.GCNotStarted},
		{registryapp.PullThroughOutcomeCacheHit, telemetry.PullThroughCacheHit},
		{registryapp.PullThroughOutcomeImported, telemetry.PullThroughImported},
		{registryapp.PullThroughOutcomeStale, telemetry.PullThroughStale},
		{registryapp.PullThroughOutcomeFailed, telemetry.PullThroughFailed},
		{registryapp.PullThroughImportSucceeded, telemetry.ImportSuccess},
		{registryapp.PullThroughImportFailed, telemetry.ImportFailed},
	} {
		if pair[0] != pair[1] {
			t.Errorf("reported outcome %q does not match telemetry label %q", pair[0], pair[1])
		}
	}
}

type fakeProjectLister struct {
	projects []projectdomain.Project
	err      error
	actor    foundation.PrincipalRef
	admin    bool
}

func (f *fakeProjectLister) List(_ context.Context, actor foundation.PrincipalRef, systemAdmin bool) ([]projectdomain.Project, error) {
	f.actor, f.admin = actor, systemAdmin
	return f.projects, f.err
}

type fakeUsageReader map[foundation.ID]foundation.AccountedStorageUsage

func (f fakeUsageReader) ProjectUsages(_ context.Context, ids []foundation.ID) map[foundation.ID]foundation.AccountedStorageUsage {
	result := make(map[foundation.ID]foundation.AccountedStorageUsage, len(ids))
	for _, id := range ids {
		result[id] = f[id]
	}
	return result
}

func accountedUsage(status string, bytes int64) foundation.AccountedStorageUsage {
	return foundation.AccountedStorageUsage{Status: status, AccountedBytes: &bytes}
}

func TestAccountedStorageSourceExportsOnlyReadySnapshots(t *testing.T) {
	lister := &fakeProjectLister{projects: []projectdomain.Project{
		{ID: "p1", Slug: "alpha"}, {ID: "p2", Slug: "beta"}, {ID: "p3", Slug: "gamma"}, {ID: "p4", Slug: "delta"},
	}}
	usages := fakeUsageReader{
		"p1": accountedUsage(constants.StorageUsageReady, 10),
		"p2": accountedUsage(constants.StorageUsagePending, 20),
		"p3": accountedUsage(constants.StorageUsageStale, 0),
		"p4": foundation.PendingStorageUsage(),
	}
	got, err := accountedStorageSource(lister, usages)(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := map[string]int64{"alpha": 10}; !reflect.DeepEqual(got, want) {
		t.Fatalf("accounted bytes = %v, want %v", got, want)
	}
	if lister.actor.Kind != constants.SystemPrincipalKind || !lister.admin {
		t.Fatalf("projects listed as %+v (systemAdmin=%v), want the system principal", lister.actor, lister.admin)
	}
}

func TestAccountedStorageSourceFailsWhenAnySnapshotIsUnavailable(t *testing.T) {
	lister := &fakeProjectLister{projects: []projectdomain.Project{{ID: "p1", Slug: "alpha"}, {ID: "p2", Slug: "beta"}}}
	usages := fakeUsageReader{
		"p1": accountedUsage(constants.StorageUsageReady, 10),
		"p2": {Status: constants.StorageUsageUnavailable},
	}
	if _, err := accountedStorageSource(lister, usages)(context.Background()); !errors.Is(err, errAccountedUsageUnavailable) {
		t.Fatalf("error = %v, want errAccountedUsageUnavailable", err)
	}
}

func TestAccountedStorageSourcePropagatesListErrorsAndAcceptsNoProjects(t *testing.T) {
	failure := errors.New("list failed")
	if _, err := accountedStorageSource(&fakeProjectLister{err: failure}, fakeUsageReader{})(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("error = %v, want the list error", err)
	}
	got, err := accountedStorageSource(&fakeProjectLister{}, fakeUsageReader{})(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("empty installation = %v, %v; want an empty successful result", got, err)
	}
}

func TestPhysicalStorageSourceIsAbsentWithoutTheMaintenanceAgent(t *testing.T) {
	if physicalStorageSource(nil) != nil {
		t.Fatal("physical storage source without an agent must be nil")
	}
}
