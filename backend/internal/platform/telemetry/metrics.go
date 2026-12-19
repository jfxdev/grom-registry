// Package telemetry owns Grom's Prometheus instrumentation. It exposes a
// dedicated registry, a bounded set of metrics, and the scrape handler served by
// the separate metrics listener. Callers record through nil-safe methods so the
// rest of the process behaves identically when metrics are disabled.
//
// Every label value is either a closed enum normalised here or a project slug
// proven by a verified registry token. Tags, digests, usernames, tokens,
// addresses, and request paths never become label values.
package telemetry

import (
	"database/sql"
	"runtime"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

const namespace = "grom"

// Metrics is safe for concurrent use. A nil *Metrics records nothing.
type Metrics struct {
	registry *prometheus.Registry
	projects *projectLabels

	registryOperations *prometheus.CounterVec
	registryDuration   *prometheus.HistogramVec
	registryInFlight   *prometheus.GaugeVec
	registryReceived   *prometheus.CounterVec
	registrySent       *prometheus.CounterVec

	tokenRequests     *prometheus.CounterVec
	tokenScopeActions *prometheus.CounterVec

	authFailures    *prometheus.CounterVec
	authRateLimited *prometheus.CounterVec
	authLockouts    *prometheus.CounterVec
	limiters        *limiterCollector

	maintenanceRejections *prometheus.CounterVec
	scrapeAuthFailures    prometheus.Counter

	ops     operationMetrics
	storage storageMetrics

	databaseOnce sync.Once
}

// New creates an isolated registry with the process, Go runtime, and build
// information collectors plus Grom's own metrics.
func New(version string) *Metrics {
	registry := prometheus.NewRegistry()
	m := &Metrics{
		registry: registry,
		projects: newProjectLabels(),
		registryOperations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "operations_total",
			Help: "Completed /v2 gateway requests by project, action, and outcome.",
		}, []string{"project", "action", "outcome"}),
		registryDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "registry", Name: "request_duration_seconds",
			Help:    "Duration of /v2 gateway requests, including streamed transfer time.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600},
		}, []string{"action", "endpoint"}),
		registryInFlight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "registry", Name: "requests_in_flight",
			Help: "/v2 gateway requests currently being served.",
		}, []string{"action"}),
		registryReceived: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "received_bytes_total",
			Help: "Request body bytes streamed from registry clients through the /v2 gateway.",
		}, []string{"project"}),
		registrySent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "sent_bytes_total",
			Help: "Response body bytes streamed to registry clients through the /v2 gateway.",
		}, []string{"project"}),
		tokenRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "token_requests_total",
			Help: "/auth/token exchanges by result.",
		}, []string{"result"}),
		tokenScopeActions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "registry", Name: "token_scope_actions_total",
			Help: "Repository actions requested in issued registry tokens, by decision.",
		}, []string{"action", "decision"}),
		authFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "auth", Name: "failures_total",
			Help: "Rejected credentials by channel and reason.",
		}, []string{"channel", "reason"}),
		authRateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "auth", Name: "rate_limited_total",
			Help: "Authentication requests refused by the failure limiter, by channel.",
		}, []string{"channel"}),
		authLockouts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "auth", Name: "lockouts_total",
			Help: "Client addresses that crossed the failure limit and became blocked, by limiter.",
		}, []string{"limiter"}),
		limiters: newLimiterCollector(),
		maintenanceRejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "maintenance", Name: "rejections_total",
			Help: "Requests refused with 503 while backup or garbage-collection maintenance was active, by surface.",
		}, []string{"surface"}),
		scrapeAuthFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "metrics", Name: "scrape_auth_failures_total",
			Help: "Metrics scrapes rejected for a missing or invalid bearer token.",
		}),
		ops:     newOperationMetrics(),
		storage: newStorageMetrics(),
	}
	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: "build_info",
		Help:        "Grom build information.",
		ConstLabels: prometheus.Labels{"version": boundedVersion(version), "goversion": runtime.Version()},
	})
	buildInfo.Set(1)
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		buildInfo,
		m.registryOperations, m.registryDuration, m.registryInFlight, m.registryReceived, m.registrySent,
		m.tokenRequests, m.tokenScopeActions,
		m.authFailures, m.authRateLimited, m.authLockouts, m.limiters,
		m.maintenanceRejections, m.scrapeAuthFailures,
	)
	registry.MustRegister(m.ops.collectors()...)
	registry.MustRegister(m.storage.collectors()...)
	return m
}

// Gatherer exposes the registry for tests and the scrape handler.
func (m *Metrics) Gatherer() prometheus.Gatherer {
	if m == nil {
		return prometheus.NewRegistry()
	}
	return m.registry
}

// RegisterDatabase adds connection-pool statistics and the migration state
// read once after startup migrations. Scrapes never query the database. Only
// the first call registers; later calls are ignored.
func (m *Metrics) RegisterDatabase(db *sql.DB, engine, migrationVersion string, appliedMigrations int) {
	if m == nil || db == nil {
		return
	}
	m.databaseOnce.Do(func() {
		info := prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "database", Name: "info",
			Help:        "Database engine and the latest migration applied at startup.",
			ConstLabels: prometheus.Labels{"engine": oneOf(engine, "sqlite", "postgres"), "migration": boundedVersion(migrationVersion)},
		})
		info.Set(1)
		applied := prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "database", Name: "migrations_applied",
			Help: "Number of schema migrations applied at startup.",
		})
		applied.Set(float64(appliedMigrations))
		m.registry.MustRegister(collectors.NewDBStatsCollector(db, "grom"), info, applied)
	})
}

// RegisterLimiter reports how many client addresses a failure limiter tracks.
// Registering the same name again replaces its source.
func (m *Metrics) RegisterLimiter(name string, trackedClients func() int) {
	if m == nil || trackedClients == nil {
		return
	}
	m.limiters.set(oneOf(name, LimiterLogin, LimiterRegistry), trackedClients)
}

// Token request results.
const (
	TokenIssued          = "issued"
	TokenUnauthenticated = "unauthenticated"
	TokenRateLimited     = "rate_limited"
	TokenError           = "error"
)

func (m *Metrics) TokenRequest(result string) {
	if m == nil {
		return
	}
	m.tokenRequests.WithLabelValues(oneOf(result, TokenIssued, TokenUnauthenticated, TokenRateLimited, TokenError)).Inc()
}

// TokenScopeAction records one requested repository action and whether the
// issued token grants it.
func (m *Metrics) TokenScopeAction(action string, granted bool) {
	if m == nil {
		return
	}
	decision := "denied"
	if granted {
		decision = "granted"
	}
	m.tokenScopeActions.WithLabelValues(scopeAction(action), decision).Inc()
}

// Authentication channels, failure reasons, and limiter names.
const (
	ChannelWeb      = "web"
	ChannelRegistry = "registry"
	ChannelMCP      = "mcp"

	ReasonMissingCredentials = "missing_credentials"
	ReasonInvalidCredentials = "invalid_credentials"
	ReasonMetadataOnlyKey    = "metadata_only_key"
	ReasonOIDCRejected       = "oidc_rejected"

	LimiterLogin    = "login"
	LimiterRegistry = "registry"
)

func (m *Metrics) AuthFailure(channel, reason string) {
	if m == nil {
		return
	}
	m.authFailures.WithLabelValues(
		oneOf(channel, ChannelWeb, ChannelRegistry, ChannelMCP),
		oneOf(reason, ReasonMissingCredentials, ReasonInvalidCredentials, ReasonMetadataOnlyKey, ReasonOIDCRejected),
	).Inc()
}

func (m *Metrics) AuthRateLimited(channel string) {
	if m == nil {
		return
	}
	m.authRateLimited.WithLabelValues(oneOf(channel, ChannelWeb, ChannelRegistry, ChannelMCP)).Inc()
}

func (m *Metrics) AuthLockout(limiter string) {
	if m == nil {
		return
	}
	m.authLockouts.WithLabelValues(oneOf(limiter, LimiterLogin, LimiterRegistry)).Inc()
}

// Maintenance rejection surfaces.
const (
	SurfaceRegistry = "registry"
	SurfaceToken    = "token"
	SurfaceMCP      = "mcp"
	SurfaceAPI      = "api"
)

func (m *Metrics) MaintenanceRejection(surface string) {
	if m == nil {
		return
	}
	m.maintenanceRejections.WithLabelValues(oneOf(surface, SurfaceRegistry, SurfaceToken, SurfaceMCP, SurfaceAPI)).Inc()
}

type limiterCollector struct {
	mu      sync.Mutex
	sources map[string]func() int
	desc    *prometheus.Desc
}

func newLimiterCollector() *limiterCollector {
	return &limiterCollector{
		sources: make(map[string]func() int),
		desc: prometheus.NewDesc(
			prometheus.BuildFQName(namespace, "auth", "limiter_tracked_clients"),
			"Client addresses currently tracked by an authentication failure limiter.",
			[]string{"limiter"}, nil,
		),
	}
}

func (c *limiterCollector) set(name string, source func() int) {
	c.mu.Lock()
	c.sources[name] = source
	c.mu.Unlock()
}

func (c *limiterCollector) Describe(descriptions chan<- *prometheus.Desc) {
	descriptions <- c.desc
}

func (c *limiterCollector) Collect(metrics chan<- prometheus.Metric) {
	c.mu.Lock()
	sources := make(map[string]func() int, len(c.sources))
	for name, source := range c.sources {
		sources[name] = source
	}
	c.mu.Unlock()
	for name, source := range sources {
		metrics <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(source()), name)
	}
}
