package telemetry

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Registry request actions, endpoints, and outcomes.
const (
	ActionPull   = "pull"
	ActionPush   = "push"
	ActionDelete = "delete"

	EndpointBase       = "base"
	EndpointManifest   = "manifest"
	EndpointBlob       = "blob"
	EndpointBlobUpload = "blob_upload"
	EndpointTags       = "tags"
	EndpointReferrers  = "referrers"
	EndpointCatalog    = "catalog"

	OutcomeSuccess      = "success"
	OutcomeUnauthorized = "unauthorized"
	OutcomeDenied       = "denied"
	OutcomeNotFound     = "not_found"
	OutcomeConflict     = "conflict"
	OutcomeClientError  = "client_error"
	OutcomeServerError  = "server_error"
	OutcomeCanceled     = "canceled"
)

// ProjectResolver returns the project slug a completed /v2 request may be
// attributed to, or "" when the request's bearer token did not prove access to
// the addressed repository when the request started. It runs after the
// response is complete so it never delays the start of a streamed transfer.
type ProjectResolver func(r *http.Request, repository string, started time.Time) string

// InstrumentRegistry wraps the /v2 gateway. Request and response bodies stay
// streams: the wrappers only count bytes as they pass and record once the
// request finishes. Recording is deferred so a transfer aborted by a
// http.ErrAbortHandler panic is still counted, as canceled, while the panic
// keeps propagating. Without metrics the handler is returned unchanged.
func (m *Metrics) InstrumentRegistry(next http.Handler, resolve ProjectResolver) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		action := registryAction(r.Method)
		endpoint, repository := registryEndpoint(r.URL.Path)
		inFlight := m.registryInFlight.WithLabelValues(action)
		inFlight.Inc()

		var received *countingBody
		if r.Body != nil && r.Body != http.NoBody {
			received = &countingBody{ReadCloser: r.Body}
			r.Body = received
		}
		recorder := &responseRecorder{ResponseWriter: w}
		completed := false
		defer func() {
			inFlight.Dec()
			outcome := OutcomeCanceled
			if completed {
				outcome = registryOutcome(recorder.statusCode(), r.Context().Err() != nil)
			}
			project := ""
			if repository != "" && resolve != nil {
				project = m.projects.label(resolve(r, repository, started))
			}
			m.registryDuration.WithLabelValues(action, endpoint).Observe(time.Since(started).Seconds())
			m.registryOperations.WithLabelValues(project, action, outcome).Inc()
			if endpoint == EndpointManifest && (r.Method == http.MethodGet || r.Method == http.MethodPut) {
				m.ops.manifestRequests.WithLabelValues(project, action, outcome).Inc()
			}
			if received != nil {
				if bytes := received.count.Load(); bytes > 0 {
					m.registryReceived.WithLabelValues(project).Add(float64(bytes))
				}
			}
			if written := recorder.written; written > 0 {
				m.registrySent.WithLabelValues(project).Add(float64(written))
			}
		}()
		next.ServeHTTP(recorder, r)
		completed = true
	})
}

func registryAction(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead:
		return ActionPull
	case http.MethodPut, http.MethodPost, http.MethodPatch:
		return ActionPush
	case http.MethodDelete:
		return ActionDelete
	default:
		return otherLabel
	}
}

// registryEndpoint classifies a /v2 path and extracts its repository name.
// Repository names may contain any of the endpoint keywords as path
// components, so the last matching marker wins, as in the gateway.
func registryEndpoint(path string) (string, string) {
	target := strings.TrimPrefix(path, "/v2")
	target = strings.TrimPrefix(target, "/")
	if target == "" {
		return EndpointBase, ""
	}
	if target == "_catalog" {
		return EndpointCatalog, ""
	}
	type marker struct {
		value    string
		endpoint string
	}
	best, bestIndex := marker{}, -1
	for _, candidate := range []marker{
		{"/manifests/", EndpointManifest},
		{"/blobs/uploads", EndpointBlobUpload},
		{"/blobs/", EndpointBlob},
		{"/tags/list", EndpointTags},
		{"/referrers/", EndpointReferrers},
	} {
		index := strings.LastIndex(target, candidate.value)
		if index > bestIndex || (index == bestIndex && index >= 0 && len(candidate.value) > len(best.value)) {
			best, bestIndex = candidate, index
		}
	}
	if bestIndex <= 0 {
		return otherLabel, ""
	}
	return best.endpoint, target[:bestIndex]
}

func registryOutcome(status int, canceled bool) string {
	switch {
	case canceled:
		return OutcomeCanceled
	case status < 400:
		return OutcomeSuccess
	case status == http.StatusUnauthorized:
		return OutcomeUnauthorized
	case status == http.StatusForbidden:
		return OutcomeDenied
	case status == http.StatusNotFound:
		return OutcomeNotFound
	case status == http.StatusConflict:
		return OutcomeConflict
	case status < 500:
		return OutcomeClientError
	default:
		return OutcomeServerError
	}
}

type countingBody struct {
	io.ReadCloser
	count atomic.Int64
}

func (b *countingBody) Read(buffer []byte) (int, error) {
	n, err := b.ReadCloser.Read(buffer)
	b.count.Add(int64(n))
	return n, err
}

// responseRecorder observes the final status and body size. It forwards
// interim 1xx responses untouched, flushes through to the underlying writer,
// and exposes Unwrap so http.ResponseController keeps working for the
// gateway's immediate-flush reverse proxy.
type responseRecorder struct {
	http.ResponseWriter
	status  int
	written int64
}

func (w *responseRecorder) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseRecorder) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(body)
	w.written += int64(n)
	return n, err
}

func (w *responseRecorder) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *responseRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *responseRecorder) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
