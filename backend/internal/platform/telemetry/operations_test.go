package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestGarbageCollectionMetrics(t *testing.T) {
	metrics := New("test")
	metrics.GarbageCollection(constants.AutomationTriggerManual, GCCompleted, 90*time.Second, 2048, 10_000)
	metrics.GarbageCollection(constants.AutomationTriggerScheduled, GCFailed, time.Second, 0, 0)
	metrics.GarbageCollection(constants.AutomationTriggerScheduled, GCBusy, 0, 0, 0)
	metrics.GarbageCollection("cron", "exploded", 0, 0, 0)

	body := scrape(t, metrics, "")
	for _, expected := range []string{
		`grom_gc_runs_total{result="completed",trigger="manual"} 1`,
		`grom_gc_runs_total{result="failed",trigger="scheduled"} 1`,
		`grom_gc_runs_total{result="busy",trigger="scheduled"} 1`,
		`grom_gc_runs_total{result="other",trigger="other"} 1`,
		`grom_gc_reclaimed_bytes_total 2048`,
		`grom_gc_duration_seconds_count{trigger="manual"} 1`,
		`grom_storage_physical_used_bytes 10000`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("expected %q", expected)
		}
	}
	if testutil.ToFloat64(metrics.ops.gcLastSuccess) == 0 {
		t.Error("expected the last success timestamp to be set")
	}
	if !strings.Contains(body, "grom_storage_physical_measured_timestamp_seconds ") {
		t.Error("a completed collection must refresh the physical measurement time")
	}
	if strings.Contains(body, `grom_gc_duration_seconds_count{trigger="scheduled"} 2`) {
		t.Error("a busy collection must not observe a duration")
	}
}

func TestLifecycleAndArtifactDeletionMetrics(t *testing.T) {
	metrics := New("test")
	metrics.LifecycleRun(constants.AutomationTriggerScheduled, constants.LifecycleRunPartiallyCompleted, 3, 1, 0, 2*time.Second)
	metrics.LifecycleRun(constants.AutomationTriggerManual, constants.LifecycleRunFailed, 0, 0, 2, time.Second)
	metrics.ArtifactDeletion(constants.ArtifactDeletionCompleted, 3)
	metrics.ArtifactDeletion(constants.ArtifactDeletionFailed, 0)

	body := scrape(t, metrics, "")
	for _, expected := range []string{
		`grom_lifecycle_runs_total{status="partially_completed",trigger="scheduled"} 1`,
		`grom_lifecycle_runs_total{status="failed",trigger="manual"} 1`,
		`grom_lifecycle_manifests_total{result="deleted",trigger="scheduled"} 3`,
		`grom_lifecycle_manifests_total{result="skipped",trigger="scheduled"} 1`,
		`grom_lifecycle_manifests_total{result="failed",trigger="manual"} 2`,
		`grom_lifecycle_run_duration_seconds_count{trigger="scheduled"} 1`,
		`grom_registry_artifact_deletions_total{status="completed"} 1`,
		`grom_registry_artifact_deletions_total{status="failed"} 1`,
		`grom_registry_artifact_deleted_manifests_total 3`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("expected %q", expected)
		}
	}
}

func TestPullThroughMetrics(t *testing.T) {
	metrics := New("test")
	metrics.PullThroughResolution(constants.ProjectUpstreamDockerHub, PullThroughImported)
	metrics.PullThroughResolution(constants.ProjectUpstreamGHCR, PullThroughCacheHit)
	metrics.PullThroughResolution("quay", "weird")
	metrics.PullThroughImport(constants.ProjectUpstreamDockerHub, ImportSuccess, 3*time.Second)
	metrics.RegisterPullThroughImports(func() int { return 2 })

	body := scrape(t, metrics, "")
	for _, expected := range []string{
		`grom_pull_through_requests_total{outcome="imported",upstream="dockerhub"} 1`,
		`grom_pull_through_requests_total{outcome="cache_hit",upstream="ghcr"} 1`,
		`grom_pull_through_requests_total{outcome="other",upstream="other"} 1`,
		`grom_pull_through_imports_total{result="success",upstream="dockerhub"} 1`,
		`grom_pull_through_import_duration_seconds_count{upstream="dockerhub"} 1`,
		`grom_pull_through_imports_in_flight 2`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("expected %q", expected)
		}
	}
	if strings.Contains(body, "quay") {
		t.Error("an unknown upstream became a label value")
	}
}

func TestManifestRequestsCountOnlyArtifactLevelPullsAndPushes(t *testing.T) {
	metrics := New("test")
	handler := metrics.InstrumentRegistry(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
	}), func(*http.Request, string, time.Time) string { return "team" })
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/v2/team/app/manifests/latest"},
		{http.MethodHead, "/v2/team/app/manifests/latest"},
		{http.MethodPut, "/v2/team/app/manifests/v1"},
		{http.MethodGet, "/v2/team/app/blobs/sha256:abc"},
	} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(request.method, request.path, strings.NewReader("")))
	}
	if got := testutil.ToFloat64(metrics.ops.manifestRequests.WithLabelValues("team", ActionPull, OutcomeSuccess)); got != 1 {
		t.Fatalf("expected one manifest pull (HEAD and blobs excluded), got %v", got)
	}
	if got := testutil.ToFloat64(metrics.ops.manifestRequests.WithLabelValues("team", ActionPush, OutcomeSuccess)); got != 1 {
		t.Fatalf("expected one manifest push, got %v", got)
	}
}

func TestStorageMeasurementsAreAbsentUntilMeasured(t *testing.T) {
	body := scrape(t, New("test"), "")
	for _, absent := range []string{
		"grom_storage_physical_used_bytes ", "grom_storage_physical_measured_timestamp_seconds ",
		"grom_storage_accounted_measured_timestamp_seconds ",
	} {
		if strings.Contains(body, absent) {
			t.Errorf("%q must not be exposed before a measurement", absent)
		}
	}
}

func TestStorageRefreshMeasuresSkipsAndCountsFailures(t *testing.T) {
	metrics := New("test")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gate := maintenance.New()
	sources := StorageSources{
		Physical: func(context.Context) (int64, error) { return 4096, nil },
		Accounted: func(context.Context) (map[string]int64, error) {
			return map[string]int64{"alpha": 100, "beta": 50}, nil
		},
		Admit:    gate.Enter,
		Interval: time.Minute,
		Logger:   logger,
	}
	if !metrics.refreshStorage(context.Background(), sources, logger) {
		t.Fatal("a refresh with every source measured must report success")
	}
	body := scrape(t, metrics, "")
	for _, expected := range []string{
		`grom_storage_physical_used_bytes 4096`,
		`grom_storage_accounted_bytes{project="alpha"} 100`,
		`grom_storage_accounted_bytes{project="beta"} 50`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("expected %q", expected)
		}
	}

	endMaintenance, err := gate.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sources.Accounted = func(context.Context) (map[string]int64, error) { return map[string]int64{"alpha": 1}, nil }
	metrics.refreshStorage(context.Background(), sources, logger)
	if got := testutil.ToFloat64(metrics.storage.refreshSkipped); got != 1 {
		t.Fatalf("expected one skipped refresh during maintenance, got %v", got)
	}

	endMaintenance()
	sources.Physical = func(context.Context) (int64, error) { return 0, errors.New("walk failed: /var/lib/registry") }
	if metrics.refreshStorage(context.Background(), sources, logger) {
		t.Fatal("a refresh with a failed source must report failure so it is retried sooner")
	}
	body = scrape(t, metrics, "")
	if !strings.Contains(body, `grom_storage_refresh_failures_total{source="physical"} 1`) {
		t.Error("expected a physical refresh failure")
	}
	if !strings.Contains(body, `grom_storage_physical_used_bytes 4096`) {
		t.Error("a failed measurement must keep the previous value")
	}
	if strings.Contains(body, `project="beta"`) {
		t.Error("a project missing from the latest snapshot must disappear")
	}
	if strings.Contains(body, "/var/lib/registry") {
		t.Error("error details leaked into the exposition")
	}
}

func TestAccountedUsageIsCappedBySize(t *testing.T) {
	collector := newAccountedCollector()
	usages := map[string]int64{}
	for index := range constants.MaxMetricsProjectLabels + 5 {
		usages[fmt.Sprintf("project-%04d", index)] = int64(index + 1)
	}
	collector.replace(usages)
	if len(collector.snapshot) != constants.MaxMetricsProjectLabels+1 {
		t.Fatalf("expected %d series, got %d", constants.MaxMetricsProjectLabels+1, len(collector.snapshot))
	}
	if got := collector.snapshot[constants.MetricsOverflowProject]; got != 1+2+3+4+5 {
		t.Fatalf("expected the five smallest projects in the overflow series, got %d", got)
	}
	if _, ok := collector.snapshot["project-0000"]; ok {
		t.Fatal("the smallest project should have been folded into the overflow series")
	}
}

func TestRunStorageRefreshStopsWithContext(t *testing.T) {
	metrics := New("test")
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		metrics.RunStorageRefresh(ctx, StorageSources{
			Physical: func(context.Context) (int64, error) { calls.Add(1); return 1, nil },
			Interval: time.Hour,
		})
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("storage refresh did not stop")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected an immediate measurement, got %d", calls.Load())
	}
}

// Maintenance that starts while a refresh is measuring must wait for it to
// finish, exactly as it drains an in-flight request.
func TestStorageRefreshHoldsMaintenanceAdmissionWhileMeasuring(t *testing.T) {
	metrics := New("test")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gate := maintenance.New()
	measuring := make(chan struct{})
	finish := make(chan struct{})
	sources := StorageSources{
		Physical: func(context.Context) (int64, error) {
			close(measuring)
			<-finish
			return 1, nil
		},
		Admit:    gate.Enter,
		Interval: time.Minute,
		Logger:   logger,
	}
	refreshed := make(chan bool, 1)
	go func() { refreshed <- metrics.refreshStorage(context.Background(), sources, logger) }()
	<-measuring

	began := make(chan func(), 1)
	go func() {
		end, err := gate.Begin(context.Background())
		if err != nil {
			t.Errorf("begin maintenance: %v", err)
		}
		began <- end
	}()
	select {
	case <-began:
		t.Fatal("maintenance began while storage was being measured")
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	if !<-refreshed {
		t.Fatal("expected the refresh to succeed")
	}
	select {
	case end := <-began:
		if end != nil {
			end()
		}
	case <-time.After(5 * time.Second):
		t.Fatal("maintenance never began after the refresh finished")
	}
}
