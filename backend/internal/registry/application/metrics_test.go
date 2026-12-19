package application

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
)

type recordingMetrics struct {
	mu          sync.Mutex
	resolutions []string
	imports     []string
	lifecycle   []string
	deletions   []string
}

func (m *recordingMetrics) LifecycleRun(trigger, status string, deleted, skipped, failed int, _ time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lifecycle = append(m.lifecycle, trigger+"/"+status+"/"+itoa(deleted)+"/"+itoa(skipped)+"/"+itoa(failed))
}

func (m *recordingMetrics) ArtifactDeletion(status string, deletedManifests int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletions = append(m.deletions, status+"/"+itoa(deletedManifests))
}

func (m *recordingMetrics) PullThroughResolution(upstream, outcome string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolutions = append(m.resolutions, upstream+"/"+outcome)
}

func (m *recordingMetrics) PullThroughImport(upstream, result string, _ time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.imports = append(m.imports, upstream+"/"+result)
}

func itoa(value int) string {
	return strconv.Itoa(value)
}

func TestPullThroughReportsResolutionOutcomesAndImports(t *testing.T) {
	local := &pullThroughLocal{digests: map[string]string{}}
	upstream := &pullThroughUpstream{local: local, digest: "sha256:v1"}
	service, _ := newPullThroughTestService(t, local, upstream)
	metrics := &recordingMetrics{}
	service.SetMetrics(metrics)
	target := pullThroughTarget{upstream: constants.ProjectUpstreamDockerHub, name: "alpine", fullRepository: "dockerhub/alpine", reference: "latest"}
	resolve := func() {
		t.Helper()
		outcome, err := service.ensureOutcome(context.Background(), target)
		service.observeResolution(target.upstream, outcome, err)
	}

	resolve() // first pull imports
	resolve() // unchanged upstream digest is a cache hit
	upstream.resolveErr = errors.New("upstream down")
	resolve() // local copy served while the upstream is down
	upstream.resolveErr = nil
	upstream.digest = "sha256:v2"
	upstream.copyErr = errors.New("copy failed")
	resolve() // refresh fails, local copy is kept
	missing := target
	missing.fullRepository, missing.name = "dockerhub/missing", "missing"
	outcome, err := service.ensureOutcome(context.Background(), missing)
	service.observeResolution(missing.upstream, outcome, err)

	expectedResolutions := []string{
		"dockerhub/imported", "dockerhub/cache_hit", "dockerhub/stale", "dockerhub/stale", "dockerhub/failed",
	}
	if len(metrics.resolutions) != len(expectedResolutions) {
		t.Fatalf("resolutions = %v", metrics.resolutions)
	}
	for index, expected := range expectedResolutions {
		if metrics.resolutions[index] != expected {
			t.Fatalf("resolutions = %v, expected %v", metrics.resolutions, expectedResolutions)
		}
	}
	expectedImports := []string{"dockerhub/success", "dockerhub/failed", "dockerhub/failed"}
	if len(metrics.imports) != len(expectedImports) {
		t.Fatalf("imports = %v, expected %v", metrics.imports, expectedImports)
	}
	for index, expected := range expectedImports {
		if metrics.imports[index] != expected {
			t.Fatalf("imports = %v, expected %v", metrics.imports, expectedImports)
		}
	}
	if service.ImportsInFlight() != 0 {
		t.Fatalf("expected no import slot in use, got %d", service.ImportsInFlight())
	}
}

func TestLifecycleObserveRunCountsItemResults(t *testing.T) {
	metrics := &recordingMetrics{}
	service := &LifecycleService{metrics: metrics}
	started := time.Now()
	completed := started.Add(time.Second)
	service.observeRun(&registrydomain.LifecycleRun{
		Trigger: constants.AutomationTriggerScheduled, Status: constants.LifecycleRunPartiallyCompleted,
		StartedAt: started, CompletedAt: &completed,
		Items: []registrydomain.LifecycleRunItem{
			{ID: foundation.NewID(), Status: constants.LifecycleItemDeleted},
			{ID: foundation.NewID(), Status: constants.LifecycleItemDeleted},
			{ID: foundation.NewID(), Status: constants.LifecycleItemSkipped},
			{ID: foundation.NewID(), Status: constants.LifecycleItemFailed},
		},
	})
	(&LifecycleService{}).observeRun(&registrydomain.LifecycleRun{})
	if len(metrics.lifecycle) != 1 || metrics.lifecycle[0] != "scheduled/partially_completed/2/1/1" {
		t.Fatalf("lifecycle = %v", metrics.lifecycle)
	}
}
