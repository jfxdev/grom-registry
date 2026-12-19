package constants

import "time"

const (
	// MetricsPath is served only by the dedicated metrics listener. The public
	// listener answers it with a JSON 404.
	MetricsPath           = "/metrics"
	MetricsAuthRealm      = "grom-metrics"
	DefaultMetricsAddress = ":9464"
	// Scrape tokens are compared as SHA-256 digests in constant time; the bounds
	// keep them header-safe and long enough to resist guessing.
	MinMetricsAuthTokenLength = 32
	MaxMetricsAuthTokenLength = 4096
	// MaxMetricsProjectLabels bounds the distinct project label values a
	// process can create. Further projects share MetricsOverflowProject.
	MaxMetricsProjectLabels = 1000
	MetricsOverflowProject  = "_other"
	MetricsScrapeTimeoutSec = 10
	MetricsMaxScrapes       = 4
	// Storage gauges are refreshed in the background because physical
	// measurement walks the whole Distribution volume.
	DefaultMetricsStorageInterval = 15 * time.Minute
	MinMetricsStorageInterval     = time.Minute
	// MetricsStorageMeasureTimeout bounds one refresh. The refresh holds a
	// maintenance admission while it measures, so it must end well within
	// the two-minute drain that backup and garbage collection wait for.
	MetricsStorageMeasureTimeout = time.Minute
)
