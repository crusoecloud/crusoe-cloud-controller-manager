// Package metrics instruments the CCM's outbound calls to the Crusoe Cloud API.
//
// The metrics are registered in the component-base legacy registry, which the
// cloud-controller-manager framework already serves on its /metrics endpoint
// alongside the standard workqueue and rest_client metrics.
package metrics

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/component-base/metrics"
	"k8s.io/component-base/metrics/legacyregistry"
)

const (
	namespace = "crusoe_ccm"
	subsystem = "cloud_api"

	// codeTransportError mirrors the client-go convention for requests that
	// never produced an HTTP response (DNS failure, connection refused, timeout).
	codeTransportError = "<error>"

	// Reasons a request was sent with the user API keys instead of the
	// service account, for the service_account_auth_fallback_total metric.

	// FallbackUnauthorized means the API answered 401 to the service account token.
	FallbackUnauthorized = "unauthorized"
	// FallbackForbidden means the API answered 403 to the service account token.
	FallbackForbidden = "forbidden"
	// FallbackTokenRejected means the token endpoint refused the client credentials.
	FallbackTokenRejected = "token_rejected"
	// FallbackTokenRateLimited means the token endpoint answered 429.
	FallbackTokenRateLimited = "token_rate_limited"
	// FallbackBreakerOpen means the service account was skipped after a recent rejection.
	FallbackBreakerOpen = "breaker_open"
	// maxPathSegments bounds the operation label so an unexpected URL shape
	// cannot explode cardinality. The deepest v1alpha5 route in client-go is
	// 9 segments after the /v1alpha5 prefix, so 12 keeps every real route intact.
	maxPathSegments = 12
)

//nolint:gochecknoglobals // prometheus metrics are process-wide by design
var (
	uuidRe   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	digitsRe = regexp.MustCompile(`^\d+$`)

	registerOnce sync.Once

	requestsTotal = metrics.NewCounterVec(
		&metrics.CounterOpts{
			Namespace:      namespace,
			Subsystem:      subsystem,
			Name:           "requests_total",
			Help:           "Number of HTTP requests from the CCM to the Crusoe Cloud API, by method, operation, and code.",
			StabilityLevel: metrics.ALPHA,
		},
		[]string{"method", "operation", "code"},
	)

	requestDuration = metrics.NewHistogramVec(
		&metrics.HistogramOpts{
			Namespace:      namespace,
			Subsystem:      subsystem,
			Name:           "request_duration_seconds",
			Help:           "Latency of HTTP requests the CCM made to the Crusoe Cloud API, by method and operation.",
			Buckets:        []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
			StabilityLevel: metrics.ALPHA,
		},
		[]string{"method", "operation"},
	)

	// serviceAccountAuthSuccessTotal is the denominator for the fallback
	// counter: zero fallbacks only means the user API keys can be removed
	// when this is non-zero.
	serviceAccountAuthSuccessTotal = metrics.NewCounter(
		&metrics.CounterOpts{
			Namespace: namespace,
			Subsystem: subsystem,
			Name:      "service_account_auth_success_total",
			Help: "Number of Crusoe Cloud API requests the API accepted with the cluster's " +
				"service account token.",
			StabilityLevel: metrics.ALPHA,
		},
	)

	serviceAccountAuthFallbackTotal = metrics.NewCounterVec(
		&metrics.CounterOpts{
			Namespace: namespace,
			Subsystem: subsystem,
			Name:      "service_account_auth_fallback_total",
			Help: "Number of Crusoe Cloud API requests sent with the user API keys instead of " +
				"the service account, by reason.",
			StabilityLevel: metrics.ALPHA,
		},
		[]string{"reason"},
	)

	serviceAccountBreakerOpen = metrics.NewGauge(
		&metrics.GaugeOpts{
			Namespace: namespace,
			Subsystem: subsystem,
			Name:      "service_account_breaker_open",
			Help: "1 from a service account rejection until the API next accepts the service " +
				"account, 0 otherwise. While the breaker is open the CCM skips the service account.",
			StabilityLevel: metrics.ALPHA,
		},
	)
)

// Register adds the Crusoe Cloud API metrics to the legacy registry. It is
// safe to call more than once; only the first call registers.
func Register() {
	registerOnce.Do(func() {
		legacyregistry.MustRegister(requestsTotal)
		legacyregistry.MustRegister(requestDuration)
		legacyregistry.MustRegister(serviceAccountAuthSuccessTotal)
		legacyregistry.MustRegister(serviceAccountAuthFallbackTotal)
		legacyregistry.MustRegister(serviceAccountBreakerOpen)
		// Export every fallback series at zero, so "no fallbacks" can be told
		// apart from a missing scrape.
		for _, reason := range []string{
			FallbackUnauthorized, FallbackForbidden, FallbackTokenRejected,
			FallbackTokenRateLimited, FallbackBreakerOpen,
		} {
			serviceAccountAuthFallbackTotal.WithLabelValues(reason)
		}
	})
}

// ServiceAccountAuthSuccess counts a request the API accepted with the
// service account token.
func ServiceAccountAuthSuccess() {
	serviceAccountAuthSuccessTotal.Inc()
}

// ServiceAccountAuthFallback counts a request sent with the user API keys
// instead of the service account. reason is one of the Fallback constants.
func ServiceAccountAuthFallback(reason string) {
	serviceAccountAuthFallbackTotal.WithLabelValues(reason).Inc()
}

// SetServiceAccountBreakerOpen records whether the service account breaker
// is open.
func SetServiceAccountBreakerOpen(open bool) {
	if open {
		serviceAccountBreakerOpen.Set(1)
	} else {
		serviceAccountBreakerOpen.Set(0)
	}
}

// Transport is an http.RoundTripper that records a counter and a latency
// histogram for every request it forwards.
type Transport struct {
	next http.RoundTripper
}

// NewTransport wraps r so every request through it is recorded. A nil r falls
// back to http.DefaultTransport. Calling NewTransport also registers the metrics.
func NewTransport(r http.RoundTripper) *Transport {
	if r == nil {
		r = http.DefaultTransport
	}
	Register()

	return &Transport{next: r}
}

// RoundTrip forwards the request and records its latency and response code.
func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	operation := OperationFromPath(r.URL.Path)
	start := time.Now()

	resp, err := t.next.RoundTrip(r)

	requestDuration.WithLabelValues(r.Method, operation).Observe(time.Since(start).Seconds())
	requestsTotal.WithLabelValues(r.Method, operation, codeLabel(resp, err)).Inc()

	//nolint:wrapcheck // transport errors must be forwarded unchanged to the caller.
	return resp, err
}

func codeLabel(resp *http.Response, err error) string {
	if err != nil || resp == nil {
		return codeTransportError
	}

	return strconv.Itoa(resp.StatusCode)
}

// OperationFromPath turns a concrete request path into a low-cardinality
// operation label by replacing identifier segments with "{id}". For example
// "/v1alpha5/projects/6b1e.../compute/vms/instances" becomes
// "/v1alpha5/projects/{id}/compute/vms/instances".
func OperationFromPath(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) > maxPathSegments {
		segments = segments[:maxPathSegments]
	}
	for i, s := range segments {
		if uuidRe.MatchString(s) || digitsRe.MatchString(s) {
			segments[i] = "{id}"
		}
	}

	return "/" + strings.Join(segments, "/")
}
