package main

import (
	"testing"

	"github.com/jfxdev/grom/backend/internal/platform/automation"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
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
