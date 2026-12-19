package telemetry

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/prometheus/client_golang/prometheus"
)

// storageMetrics holds the latest storage measurements. Values are refreshed
// in the background, never during a scrape, because physical measurement
// walks the whole Distribution volume.
type storageMetrics struct {
	physical          *measurement
	accounted         *accountedCollector
	accountedMeasured *measurement
	refreshFailures   *prometheus.CounterVec
	refreshSkipped    prometheus.Counter
}

func newStorageMetrics() storageMetrics {
	return storageMetrics{
		physical: newMeasurement(
			prometheus.BuildFQName(namespace, "storage", "physical_used_bytes"),
			"Regular-file bytes in local Distribution storage at the latest measurement.",
			prometheus.BuildFQName(namespace, "storage", "physical_measured_timestamp_seconds"),
			"Unix time of the latest physical storage measurement.",
		),
		accounted: newAccountedCollector(),
		accountedMeasured: newMeasurement("", "",
			prometheus.BuildFQName(namespace, "storage", "accounted_measured_timestamp_seconds"),
			"Unix time of the latest accounted-usage refresh.",
		),
		refreshFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "storage", Name: "refresh_failures_total",
			Help: "Failed background storage measurements by source (physical, accounted).",
		}, []string{"source"}),
		refreshSkipped: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "storage", Name: "refresh_skipped_total",
			Help: "Background storage refreshes skipped because backup or garbage-collection maintenance was active.",
		}),
	}
}

func (s storageMetrics) collectors() []prometheus.Collector {
	return []prometheus.Collector{
		s.physical, s.accounted, s.accountedMeasured, s.refreshFailures, s.refreshSkipped,
	}
}

func (s storageMetrics) setPhysical(bytes int64) {
	if bytes >= 0 {
		s.physical.set(float64(bytes), time.Now())
	}
}

// measurement exposes a value and the time it was measured, and nothing at
// all before the first measurement, so an installation without a source
// never reports a misleading zero. An empty value name exposes only the
// timestamp.
type measurement struct {
	mu        sync.Mutex
	measured  bool
	value     float64
	at        time.Time
	valueDesc *prometheus.Desc
	timeDesc  *prometheus.Desc
}

func newMeasurement(valueName, valueHelp, timeName, timeHelp string) *measurement {
	m := &measurement{timeDesc: prometheus.NewDesc(timeName, timeHelp, nil, nil)}
	if valueName != "" {
		m.valueDesc = prometheus.NewDesc(valueName, valueHelp, nil, nil)
	}
	return m
}

func (m *measurement) set(value float64, at time.Time) {
	m.mu.Lock()
	m.measured, m.value, m.at = true, value, at
	m.mu.Unlock()
}

func (m *measurement) Describe(descriptions chan<- *prometheus.Desc) {
	if m.valueDesc != nil {
		descriptions <- m.valueDesc
	}
	descriptions <- m.timeDesc
}

func (m *measurement) Collect(metrics chan<- prometheus.Metric) {
	m.mu.Lock()
	measured, value, at := m.measured, m.value, m.at
	m.mu.Unlock()
	if !measured {
		return
	}
	if m.valueDesc != nil {
		metrics <- prometheus.MustNewConstMetric(m.valueDesc, prometheus.GaugeValue, value)
	}
	metrics <- prometheus.MustNewConstMetric(m.timeDesc, prometheus.GaugeValue, float64(at.UnixNano())/1e9)
}

// StorageSources configures the background storage refresh. Physical and
// Accounted may each be nil when that source is unavailable. Admit takes a
// maintenance admission, like a request, and reports false while backup or
// garbage collection holds the installation; the refresh keeps it until both
// measurements finish, so maintenance waits for the refresh to drain instead
// of overlapping it.
type StorageSources struct {
	Physical  func(context.Context) (int64, error)
	Accounted func(context.Context) (map[string]int64, error)
	Admit     func() (release func(), admitted bool)
	Interval  time.Duration
	Logger    *slog.Logger
}

// RunStorageRefresh measures storage immediately and then on every interval
// until ctx ends. A failed or skipped refresh is retried after at most
// MinMetricsStorageInterval, so a maintenance agent that starts after Grom or
// a long maintenance operation does not leave the gauges empty for a whole
// interval. Errors are counted and logged without their details reaching
// metric labels.
func (m *Metrics) RunStorageRefresh(ctx context.Context, sources StorageSources) {
	if m == nil || (sources.Physical == nil && sources.Accounted == nil) || sources.Interval <= 0 {
		return
	}
	logger := sources.Logger
	if logger == nil {
		logger = slog.Default()
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		delay := sources.Interval
		if !m.refreshStorage(ctx, sources, logger) {
			delay = min(delay, constants.MinMetricsStorageInterval)
		}
		timer.Reset(delay)
	}
}

// refreshStorage reports whether every configured source was measured.
func (m *Metrics) refreshStorage(ctx context.Context, sources StorageSources, logger *slog.Logger) bool {
	if sources.Admit != nil {
		release, admitted := sources.Admit()
		if !admitted {
			m.storage.refreshSkipped.Inc()
			return false
		}
		defer release()
	}
	complete := true
	measureCtx, cancel := context.WithTimeout(ctx, min(sources.Interval, constants.MetricsStorageMeasureTimeout))
	defer cancel()
	if sources.Physical != nil {
		bytes, err := sources.Physical(measureCtx)
		if err != nil {
			complete = false
			m.storage.refreshFailures.WithLabelValues("physical").Inc()
			logger.WarnContext(ctx, "measure physical storage for metrics", "error", err)
		} else {
			m.storage.setPhysical(bytes)
		}
	}
	if sources.Accounted != nil {
		usages, err := sources.Accounted(measureCtx)
		if err != nil {
			complete = false
			m.storage.refreshFailures.WithLabelValues("accounted").Inc()
			logger.WarnContext(ctx, "read accounted storage for metrics", "error", err)
		} else {
			m.storage.accounted.replace(usages)
			m.storage.accountedMeasured.set(0, time.Now())
		}
	}
	return complete
}

// accountedCollector exposes the latest per-project accounted usage as one
// atomic snapshot, so deleted projects disappear and a scrape never sees a
// half-updated set. At most MaxMetricsProjectLabels projects get their own
// series, chosen by size; the rest are summed into the overflow label.
type accountedCollector struct {
	mu       sync.Mutex
	snapshot map[string]int64
	desc     *prometheus.Desc
}

func newAccountedCollector() *accountedCollector {
	return &accountedCollector{
		snapshot: map[string]int64{},
		desc: prometheus.NewDesc(
			prometheus.BuildFQName(namespace, "storage", "accounted_bytes"),
			"Logical bytes of live OCI content per project; shared digests count in every project that references them.",
			[]string{"project"}, nil,
		),
	}
}

func (c *accountedCollector) replace(usages map[string]int64) {
	type usage struct {
		project string
		bytes   int64
	}
	ordered := make([]usage, 0, len(usages))
	for project, bytes := range usages {
		if project != "" && bytes >= 0 {
			ordered = append(ordered, usage{project, bytes})
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].bytes != ordered[j].bytes {
			return ordered[i].bytes > ordered[j].bytes
		}
		return ordered[i].project < ordered[j].project
	})
	snapshot := make(map[string]int64, min(len(ordered), constants.MaxMetricsProjectLabels+1))
	for index, entry := range ordered {
		if index < constants.MaxMetricsProjectLabels {
			snapshot[entry.project] = entry.bytes
			continue
		}
		snapshot[constants.MetricsOverflowProject] += entry.bytes
	}
	c.mu.Lock()
	c.snapshot = snapshot
	c.mu.Unlock()
}

func (c *accountedCollector) Describe(descriptions chan<- *prometheus.Desc) {
	descriptions <- c.desc
}

func (c *accountedCollector) Collect(metrics chan<- prometheus.Metric) {
	c.mu.Lock()
	snapshot := c.snapshot
	c.mu.Unlock()
	for project, bytes := range snapshot {
		metrics <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(bytes), project)
	}
}

// funcGauge reports a value read from a replaceable source at scrape time.
// Sources must be in-memory and cheap.
type funcGauge struct {
	mu     sync.Mutex
	source func() int
	desc   *prometheus.Desc
}

func newFuncGauge(name, help string) *funcGauge {
	return &funcGauge{desc: prometheus.NewDesc(name, help, nil, nil)}
}

func (g *funcGauge) set(source func() int) {
	g.mu.Lock()
	g.source = source
	g.mu.Unlock()
}

func (g *funcGauge) Describe(descriptions chan<- *prometheus.Desc) {
	descriptions <- g.desc
}

func (g *funcGauge) Collect(metrics chan<- prometheus.Metric) {
	g.mu.Lock()
	source := g.source
	g.mu.Unlock()
	value := 0
	if source != nil {
		value = source()
	}
	metrics <- prometheus.MustNewConstMetric(g.desc, prometheus.GaugeValue, float64(value))
}
