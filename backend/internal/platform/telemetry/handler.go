package telemetry

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Handler serves only GET and HEAD on constants.MetricsPath. When authToken is
// non-empty every scrape must present it as "Authorization: Bearer <token>".
// The token is kept only as a SHA-256 digest and compared in constant time, so
// neither its value nor its length is observable.
func (m *Metrics) Handler(authToken string) http.Handler {
	exposition := promhttp.HandlerFor(m.Gatherer(), promhttp.HandlerOpts{
		ErrorHandling:       promhttp.ContinueOnError,
		MaxRequestsInFlight: constants.MetricsMaxScrapes,
		Timeout:             constants.MetricsScrapeTimeoutSec * time.Second,
	})
	var expected []byte
	if authToken != "" {
		digest := sha256.Sum256([]byte(authToken))
		expected = digest[:]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != constants.MetricsPath {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if expected != nil && !bearerMatches(r, expected) {
			if m != nil {
				m.scrapeAuthFailures.Inc()
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+constants.MetricsAuthRealm+`"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		exposition.ServeHTTP(w, r)
	})
}

func bearerMatches(r *http.Request, expected []byte) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 || len(values[0]) > constants.MaxMetricsAuthTokenLength+len("Bearer ") {
		return false
	}
	scheme, token, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return subtle.ConstantTimeCompare(digest[:], expected) == 1
}
