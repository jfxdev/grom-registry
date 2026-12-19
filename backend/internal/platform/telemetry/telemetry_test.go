package telemetry

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const scrapeToken = "scrape-token-0123456789abcdefghijklmnop"

func TestRegistryEndpointClassification(t *testing.T) {
	tests := []struct {
		path       string
		endpoint   string
		repository string
	}{
		{"/v2/", EndpointBase, ""},
		{"/v2", EndpointBase, ""},
		{"/v2/_catalog", EndpointCatalog, ""},
		{"/v2/team/app/manifests/latest", EndpointManifest, "team/app"},
		{"/v2/team/app/manifests/sha256:abc", EndpointManifest, "team/app"},
		{"/v2/team/app/blobs/sha256:abc", EndpointBlob, "team/app"},
		{"/v2/team/app/blobs/uploads/", EndpointBlobUpload, "team/app"},
		{"/v2/team/app/blobs/uploads/0f2a", EndpointBlobUpload, "team/app"},
		{"/v2/team/app/tags/list", EndpointTags, "team/app"},
		{"/v2/team/app/referrers/sha256:abc", EndpointReferrers, "team/app"},
		{"/v2/team/manifests/blobs/sha256:abc", EndpointBlob, "team/manifests"},
		{"/v2/team/blobs/x/manifests/latest", EndpointManifest, "team/blobs/x"},
		{"/v2/random-path", otherLabel, ""},
		{"/v2/manifests/latest", otherLabel, ""},
	}
	for _, test := range tests {
		endpoint, repository := registryEndpoint(test.path)
		if endpoint != test.endpoint || repository != test.repository {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", test.path, endpoint, repository, test.endpoint, test.repository)
		}
	}
}

func TestRegistryActionAndOutcome(t *testing.T) {
	for method, want := range map[string]string{
		http.MethodGet: ActionPull, http.MethodHead: ActionPull, http.MethodPut: ActionPush,
		http.MethodPost: ActionPush, http.MethodPatch: ActionPush, http.MethodDelete: ActionDelete,
		http.MethodOptions: otherLabel,
	} {
		if got := registryAction(method); got != want {
			t.Errorf("%s: got %q, want %q", method, got, want)
		}
	}
	for status, want := range map[int]string{
		200: OutcomeSuccess, 202: OutcomeSuccess, 307: OutcomeSuccess, 400: OutcomeClientError,
		401: OutcomeUnauthorized, 403: OutcomeDenied, 404: OutcomeNotFound, 409: OutcomeConflict,
		416: OutcomeClientError, 500: OutcomeServerError, 502: OutcomeServerError,
	} {
		if got := registryOutcome(status, false); got != want {
			t.Errorf("%d: got %q, want %q", status, got, want)
		}
	}
	if got := registryOutcome(200, true); got != OutcomeCanceled {
		t.Errorf("canceled request: got %q", got)
	}
}

func TestInstrumentRegistryRecordsOperationsAndBytes(t *testing.T) {
	metrics := New("test")
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case r.Method == http.MethodPatch:
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(r.URL.Path, "/forbidden/"):
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_, _ = w.Write([]byte("0123456789"))
		}
	})
	resolve := func(r *http.Request, repository string, _ time.Time) string {
		if r.Header.Get("Authorization") != "Bearer valid" {
			return ""
		}
		project, _, _ := strings.Cut(repository, "/")
		return project
	}
	handler := metrics.InstrumentRegistry(backend, resolve)

	serve := func(method, path, auth string, body io.Reader) {
		request := httptest.NewRequest(method, path, body)
		if auth != "" {
			request.Header.Set("Authorization", auth)
		}
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	serve(http.MethodGet, "/v2/team/app/blobs/sha256:abc", "Bearer valid", nil)
	serve(http.MethodPatch, "/v2/team/app/blobs/uploads/1", "Bearer valid", strings.NewReader("abcde"))
	serve(http.MethodGet, "/v2/forbidden/app/manifests/latest", "Bearer forged", nil)
	serve(http.MethodGet, "/v2/", "", nil)

	if got := testutil.ToFloat64(metrics.registryOperations.WithLabelValues("team", ActionPull, OutcomeSuccess)); got != 1 {
		t.Fatalf("expected one successful pull for team, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registryOperations.WithLabelValues("team", ActionPush, OutcomeSuccess)); got != 1 {
		t.Fatalf("expected one successful push for team, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registryOperations.WithLabelValues("", ActionPull, OutcomeUnauthorized)); got != 1 {
		t.Fatalf("expected one unattributed unauthorized pull, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registryOperations.WithLabelValues("", ActionPull, OutcomeSuccess)); got != 1 {
		t.Fatalf("expected the base endpoint to be unattributed, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registrySent.WithLabelValues("team")); got != 10 {
		t.Fatalf("expected 10 sent bytes, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registryReceived.WithLabelValues("team")); got != 5 {
		t.Fatalf("expected 5 received bytes, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registryInFlight.WithLabelValues(ActionPull)); got != 0 {
		t.Fatalf("expected in-flight gauge to return to zero, got %v", got)
	}
	if strings.Contains(scrape(t, metrics, ""), "forbidden") {
		t.Fatal("an unverified project became a label value")
	}
}

func TestInstrumentRegistryIsTransparentWithoutMetrics(t *testing.T) {
	backend := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	var metrics *Metrics
	if handler := metrics.InstrumentRegistry(backend, nil); fmt.Sprintf("%p", handler) != fmt.Sprintf("%p", backend) {
		t.Fatal("disabled metrics must return the gateway unchanged")
	}
	metrics.TokenRequest(TokenIssued)
	metrics.AuthFailure(ChannelWeb, ReasonInvalidCredentials)
	metrics.MaintenanceRejection(SurfaceRegistry)
}

func TestProjectLabelsAreCapped(t *testing.T) {
	labels := newProjectLabels()
	labels.limit = 2
	for _, project := range []string{"a", "b", "a"} {
		if got := labels.label(project); got != project {
			t.Fatalf("expected %q to be admitted, got %q", project, got)
		}
	}
	if got := labels.label("c"); got != constants.MetricsOverflowProject {
		t.Fatalf("expected overflow label, got %q", got)
	}
	if got := labels.label(""); got != "" {
		t.Fatalf("expected empty project to stay empty, got %q", got)
	}
}

func TestLabelNormalisationIsClosed(t *testing.T) {
	metrics := New("v1.2.3 <script>")
	metrics.TokenRequest("surprise")
	metrics.TokenScopeAction("*", true)
	metrics.TokenScopeAction("arbitrary-action", false)
	metrics.AuthFailure("smtp", "password=hunter2")
	metrics.AuthRateLimited("web")
	metrics.AuthLockout("login")
	metrics.MaintenanceRejection("api")
	body := scrape(t, metrics, "")
	for _, unwanted := range []string{"surprise", "arbitrary-action", "smtp", "hunter2", "<script>"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("unbounded label value %q reached the exposition", unwanted)
		}
	}
	for _, wanted := range []string{
		`grom_registry_token_requests_total{result="other"} 1`,
		`grom_registry_token_scope_actions_total{action="all",decision="granted"} 1`,
		`grom_registry_token_scope_actions_total{action="other",decision="denied"} 1`,
		`grom_auth_failures_total{channel="other",reason="other"} 1`,
		`grom_build_info{goversion=`,
		`version="v1.2.3__script_"`,
	} {
		if !strings.Contains(body, wanted) {
			t.Fatalf("expected %q in exposition:\n%s", wanted, body)
		}
	}
}

func TestLimiterGaugeReplacesSource(t *testing.T) {
	metrics := New("test")
	metrics.RegisterLimiter(LimiterLogin, func() int { return 3 })
	metrics.RegisterLimiter(LimiterLogin, func() int { return 7 })
	if !strings.Contains(scrape(t, metrics, ""), `grom_auth_limiter_tracked_clients{limiter="login"} 7`) {
		t.Fatal("expected the latest limiter source to be reported")
	}
}

func TestHandlerRequiresBearerToken(t *testing.T) {
	metrics := New("test")
	handler := metrics.Handler(tokenDigest(scrapeToken))
	tests := []struct {
		name   string
		header []string
		status int
	}{
		{name: "missing", status: http.StatusUnauthorized},
		{name: "wrong", header: []string{"Bearer " + strings.Repeat("x", len(scrapeToken))}, status: http.StatusUnauthorized},
		{name: "prefix", header: []string{"Bearer " + scrapeToken[:10]}, status: http.StatusUnauthorized},
		{name: "basic scheme", header: []string{"Basic " + scrapeToken}, status: http.StatusUnauthorized},
		{name: "duplicated", header: []string{"Bearer " + scrapeToken, "Bearer " + scrapeToken}, status: http.StatusUnauthorized},
		{name: "valid", header: []string{"Bearer " + scrapeToken}, status: http.StatusOK},
		{name: "case-insensitive scheme", header: []string{"bearer " + scrapeToken}, status: http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, constants.MetricsPath, nil)
			for _, value := range test.header {
				request.Header.Add("Authorization", value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("expected %d, got %d", test.status, response.Code)
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("metrics responses must not be cached")
			}
			if test.status == http.StatusUnauthorized {
				if response.Header().Get("WWW-Authenticate") != `Bearer realm="grom-metrics"` {
					t.Fatalf("unexpected challenge %q", response.Header().Get("WWW-Authenticate"))
				}
				if strings.Contains(response.Body.String(), scrapeToken) {
					t.Fatal("the scrape token leaked into the response")
				}
			}
		})
	}
	body := scrape(t, metrics, scrapeToken)
	if !strings.Contains(body, "grom_metrics_scrape_auth_failures_total 5") {
		t.Fatalf("expected five recorded scrape authentication failures:\n%s", body)
	}
	if strings.Contains(body, scrapeToken) {
		t.Fatal("the scrape token leaked into the exposition")
	}
}

func TestHandlerServesOnlyMetricsPathWithReadMethods(t *testing.T) {
	handler := New("test").Handler(nil)
	for _, test := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/metrics", http.StatusOK},
		{http.MethodHead, "/metrics", http.StatusOK},
		{http.MethodPost, "/metrics", http.StatusMethodNotAllowed},
		{http.MethodGet, "/", http.StatusNotFound},
		{http.MethodGet, "/metrics/extra", http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.status {
			t.Errorf("%s %s: expected %d, got %d", test.method, test.path, test.status, response.Code)
		}
	}
}

// TestInstrumentedProxyStreamsUploadsAndDownloads proves the instrumentation
// neither buffers a request body before forwarding it nor holds back flushed
// response bytes: the upstream sees the first upload chunk, and the client sees
// the first download chunk, while the other side is still open.
func TestInstrumentedProxyStreamsUploadsAndDownloads(t *testing.T) {
	firstChunkSeen := make(chan struct{})
	releaseResponse := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseResponse) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			buffer := make([]byte, 5)
			if _, err := io.ReadFull(r.Body, buffer); err != nil || string(buffer) != "first" {
				t.Errorf("upstream did not receive the first chunk: %q %v", buffer, err)
			}
			close(firstChunkSeen)
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = w.Write([]byte("head"))
		_ = http.NewResponseController(w).Flush()
		<-releaseResponse
		_, _ = w.Write([]byte("tail"))
	}))
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) { request.SetURL(target) }}
	proxy.FlushInterval = -1
	metrics := New("test")
	gateway := httptest.NewServer(metrics.InstrumentRegistry(proxy, func(*http.Request, string, time.Time) string { return "team" }))
	t.Cleanup(gateway.Close)

	reader, writer := io.Pipe()
	// Cleanups run in reverse order: unblock both transfers before either
	// server waits for its active requests, so a failed assertion cannot hang.
	t.Cleanup(func() {
		release()
		_ = writer.CloseWithError(io.ErrClosedPipe)
	})
	uploadDone := make(chan *http.Response, 1)
	go func() {
		request, _ := http.NewRequest(http.MethodPatch, gateway.URL+"/v2/team/app/blobs/uploads/1", reader)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Errorf("upload: %v", err)
			uploadDone <- nil
			return
		}
		uploadDone <- response
	}()
	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstChunkSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("upload was buffered: upstream never saw the first chunk while the client was still sending")
	}
	_, _ = writer.Write([]byte("second"))
	_ = writer.Close()
	if response := <-uploadDone; response != nil {
		_ = response.Body.Close()
		if response.StatusCode != http.StatusAccepted {
			t.Fatalf("unexpected upload status %d", response.StatusCode)
		}
	}

	response, err := http.Get(gateway.URL + "/v2/team/app/blobs/sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	head := make([]byte, 4)
	readDone := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(response.Body, head)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err != nil || string(head) != "head" {
			t.Fatalf("unexpected first chunk %q: %v", head, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download was buffered: the flushed first chunk never reached the client")
	}
	release()
	rest, _ := io.ReadAll(response.Body)
	if !bytes.Equal(rest, []byte("tail")) {
		t.Fatalf("unexpected tail %q", rest)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) &&
		testutil.ToFloat64(metrics.registryOperations.WithLabelValues("team", ActionPull, OutcomeSuccess)) != 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := testutil.ToFloat64(metrics.registryReceived.WithLabelValues("team")); got != float64(len("firstsecond")) {
		t.Fatalf("expected streamed upload bytes to be counted, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registrySent.WithLabelValues("team")); got != float64(len("headtail")) {
		t.Fatalf("expected streamed download bytes to be counted, got %v", got)
	}
}

func scrape(t *testing.T, metrics *Metrics, token string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, constants.MetricsPath, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	metrics.Handler(tokenDigest(token)).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("scrape failed with %d", response.Code)
	}
	return response.Body.String()
}

func tokenDigest(token string) []byte {
	if token == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(token))
	return digest[:]
}

// ReverseProxy aborts a failed body copy with http.ErrAbortHandler. The
// instrumentation must still record that transfer, as canceled, attribute it
// with the request's start time, and let the panic reach the HTTP server.
func TestInstrumentRegistryRecordsAbortedTransfers(t *testing.T) {
	metrics := New("test")
	var resolvedAt time.Time
	before := time.Now()
	handler := metrics.InstrumentRegistry(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("partial"))
		time.Sleep(5 * time.Millisecond)
		panic(http.ErrAbortHandler)
	}), func(_ *http.Request, repository string, started time.Time) string {
		resolvedAt = started
		project, _, _ := strings.Cut(repository, "/")
		return project
	})

	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Fatalf("expected the abort panic to propagate, got %v", recovered)
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v2/team/app/blobs/sha256:abc", nil))
	}()

	if got := testutil.ToFloat64(metrics.registryOperations.WithLabelValues("team", ActionPull, OutcomeCanceled)); got != 1 {
		t.Fatalf("expected one canceled pull, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registrySent.WithLabelValues("team")); got != float64(len("partial")) {
		t.Fatalf("expected the partial bytes to be counted, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.registryInFlight.WithLabelValues(ActionPull)); got != 0 {
		t.Fatalf("expected no request left in flight, got %v", got)
	}
	if resolvedAt.Before(before) || time.Since(resolvedAt) < 5*time.Millisecond {
		t.Fatalf("expected attribution at the request start, got %v", resolvedAt)
	}
}
