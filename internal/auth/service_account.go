package auth

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/metrics"
	"golang.org/x/oauth2"
	"k8s.io/klog/v2"
)

const (
	// breakerInitialBackoff is how long the service account is skipped after a
	// rejection. Each rejection in a row doubles it, up to breakerMaxBackoff,
	// and a request the API accepts resets it.
	//
	// The token endpoint blocks a source IP for 10 minutes after 10 rejected
	// requests (401 or 429) in a minute. Every tenant's CCM on a cell shares
	// the cell's egress IPs, so one cluster with a dead credential must not
	// keep asking, or it blocks token fetches for the whole cell.
	breakerInitialBackoff = 5 * time.Minute
	breakerMaxBackoff     = 30 * time.Minute

	// logInterval limits how often each kind of fallback is logged.
	logInterval = time.Minute
)

// ErrServiceAccountBackoff is returned, without contacting the token
// endpoint, while the breaker is open and there are no user API keys to fall
// back to.
var ErrServiceAccountBackoff = errors.New("service account skipped after a recent rejection")

// recorder receives the service account metrics. Tests replace it.
type recorder interface {
	success()
	fallback(reason string)
	breakerOpen(open bool)
}

type metricsRecorder struct{}

func (metricsRecorder) success()               { metrics.ServiceAccountAuthSuccess() }
func (metricsRecorder) fallback(reason string) { metrics.ServiceAccountAuthFallback(reason) }
func (metricsRecorder) breakerOpen(open bool)  { metrics.SetServiceAccountBreakerOpen(open) }

// serviceAccountTransport authenticates each request with the service
// account's bearer token. With user API keys, it replays a rejected request
// once, signed with the keys. A request counts as rejected when:
//
//   - the API answers 401 or 403, or
//   - the token endpoint refuses the client credentials (400, 401 or 403) or
//     answers 429.
//
// Network errors, timeouts and 5xx responses, from the API or the token
// endpoint, are returned as they are: an outage must not quietly move the
// fleet back to the user keys.
//
// A token endpoint refusal or 429 opens the breaker. While it is open,
// requests skip the service account: they go straight to the user keys, or,
// without keys, fail without contacting the token endpoint. With user keys,
// an API 401 opens the breaker too, to save a wasted round trip per request:
// a 401 to a valid token usually means service account auth is off for the
// org. A 403 does not open it, because it can mean one missing permission.
type serviceAccountTransport struct {
	// token adds the bearer token: client-go's oauth2 transport, which fetches
	// a token on first use, caches it and refreshes it shortly before expiry.
	token http.RoundTripper
	// userKeys signs with the user API keys. It is nil when there are none.
	userKeys http.RoundTripper
	breaker  *breaker
	logs     *logLimiter
	rec      recorder
	// accepted records whether the API has accepted the token yet, to log the
	// first time it does.
	accepted atomic.Bool
}

func newServiceAccountTransport(
	token, userKeys http.RoundTripper, now func() time.Time, rec recorder,
) *serviceAccountTransport {
	return &serviceAccountTransport{
		token:    token,
		userKeys: userKeys,
		breaker:  newBreaker(now),
		logs:     newLogLimiter(now),
		rec:      rec,
	}
}

// RoundTrip implements http.RoundTripper.
func (t *serviceAccountTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if remaining, open := t.breaker.isOpen(); open {
		return t.skipServiceAccount(req, remaining)
	}

	// The token transport closes the request body, so take the replay copy
	// before the first attempt.
	var (
		retry      *http.Request
		replayable bool
	)
	if t.userKeys != nil {
		retry, replayable = cloneForRetry(req)
	}

	resp, err := t.token.RoundTrip(req)
	res := classify(resp, err)
	t.record(res)

	switch {
	case res.reason == "":
		//nolint:wrapcheck // transport errors are forwarded unchanged, like every RoundTripper
		return resp, err
	case t.userKeys == nil:
		t.logRejection(res, req, err, "no-keys",
			"Service account rejected and there are no user API keys to fall back to")

		//nolint:wrapcheck // transport errors are forwarded unchanged, like every RoundTripper
		return resp, err
	case !replayable:
		t.logRejection(res, req, err, "no-replay",
			"Service account rejected, but the request body cannot be replayed with the user API keys")

		//nolint:wrapcheck // transport errors are forwarded unchanged, like every RoundTripper
		return resp, err
	}

	drainAndClose(resp)
	t.rec.fallback(res.reason)
	t.logRejection(res, req, err, "fallback", "Service account rejected, retrying with the user API keys")

	//nolint:wrapcheck // transport errors are forwarded unchanged, like every RoundTripper
	return t.userKeys.RoundTrip(retry)
}

// skipServiceAccount sends req while the breaker is open.
func (t *serviceAccountTransport) skipServiceAccount(
	req *http.Request, remaining time.Duration,
) (*http.Response, error) {
	if t.userKeys == nil {
		if req.Body != nil {
			_ = req.Body.Close() // a RoundTripper must close the body, even on error
		}

		return nil, fmt.Errorf("%w (retrying in %s)", ErrServiceAccountBackoff, remaining.Round(time.Second))
	}

	t.rec.fallback(metrics.FallbackBreakerOpen)
	if suppressed, ok := t.logs.allow(metrics.FallbackBreakerOpen); ok {
		klog.InfoS("Service account breaker open, using the user API keys",
			"method", req.Method, "path", req.URL.Path,
			"retryIn", remaining.Round(time.Second), "suppressed", suppressed)
	}

	//nolint:wrapcheck // transport errors are forwarded unchanged, like every RoundTripper
	return t.userKeys.RoundTrip(req)
}

// record updates the metrics and the breaker for one service account attempt.
func (t *serviceAccountTransport) record(res result) {
	switch {
	case res.accepted:
		t.rec.success()
		if t.accepted.CompareAndSwap(false, true) {
			klog.InfoS("Crusoe API accepted the service account token")
		}
		if t.breaker.reset() {
			t.rec.breakerOpen(false)
			klog.InfoS("Crusoe API accepted the service account again, breaker closed")
		}
	case t.opensBreaker(res):
		if backoff := t.breaker.trip(); backoff > 0 {
			t.rec.breakerOpen(true)
			klog.InfoS("Service account rejected, breaker open",
				"reason", res.reason, "status", res.status, "backoff", backoff,
				"meanwhile", t.whileOpen())
		}
	}
}

func (t *serviceAccountTransport) opensBreaker(res result) bool {
	switch res.reason {
	case metrics.FallbackTokenRejected, metrics.FallbackTokenRateLimited:
		return true
	case metrics.FallbackUnauthorized:
		return t.userKeys != nil
	default:
		return false
	}
}

func (t *serviceAccountTransport) whileOpen() string {
	if t.userKeys != nil {
		return "using the user API keys"
	}

	return "failing requests without contacting the token endpoint"
}

// logRejection logs a rejected service account attempt, at most once per
// logInterval for each kind and reason.
func (t *serviceAccountTransport) logRejection(res result, req *http.Request, err error, kind, msg string) {
	if suppressed, ok := t.logs.allow(kind + "/" + res.reason); ok {
		klog.InfoS(msg, "reason", res.reason, "status", res.status,
			"method", req.Method, "path", req.URL.Path, "err", err, "suppressed", suppressed)
	}
}

// result is what one service account attempt says about the service account.
type result struct {
	// accepted means the API accepted the token.
	accepted bool
	// reason says why the service account was rejected, as a metrics.Fallback
	// value. It is empty when it was not rejected.
	reason string
	// status is the HTTP status of the rejection, from the API or the token
	// endpoint.
	status int
}

func classify(resp *http.Response, err error) result {
	if err != nil {
		return classifyError(err)
	}

	switch status := resp.StatusCode; {
	case status == http.StatusUnauthorized:
		return result{reason: metrics.FallbackUnauthorized, status: status}
	case status == http.StatusForbidden:
		return result{reason: metrics.FallbackForbidden, status: status}
	case status >= http.StatusInternalServerError:
		return result{} // says nothing about the token
	default:
		return result{accepted: true}
	}
}

// classifyError classifies a request that got no API response: either the
// token endpoint answered with an error, or something failed on the way.
func classifyError(err error) result {
	var retrieveErr *oauth2.RetrieveError
	if !errors.As(err, &retrieveErr) || retrieveErr.Response == nil {
		return result{} // network error or timeout
	}

	status := retrieveErr.Response.StatusCode
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		// 400 carries OAuth2's invalid_client and invalid_grant errors.
		return result{reason: metrics.FallbackTokenRejected, status: status}
	case http.StatusTooManyRequests:
		return result{reason: metrics.FallbackTokenRateLimited, status: status}
	default:
		return result{} // token endpoint outage
	}
}

// cloneForRetry returns a copy of req that can be sent after req itself. It
// reports false when the body cannot be reproduced.
func cloneForRetry(req *http.Request) (*http.Request, bool) {
	clone := req.Clone(req.Context())
	if req.Body == nil || req.Body == http.NoBody {
		return clone, true
	}
	if req.GetBody == nil {
		return nil, false
	}

	body, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	clone.Body = body

	return clone, true
}

func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes)); err != nil {
		klog.V(4).InfoS("Draining a rejected Crusoe API response", "err", err)
	}
	_ = resp.Body.Close()
}

// breaker remembers service account rejections, so a rejected credential is
// not sent to the token endpoint on every request.
type breaker struct {
	mu        sync.Mutex
	now       func() time.Time
	openUntil time.Time
	// backoff is the period the next trip applies.
	backoff time.Duration
	// tripped records a rejection since the API last accepted the service
	// account. It outlives openUntil: after the backoff, the next request tries
	// the service account again, and only an accepted request closes the
	// breaker for good.
	tripped bool
}

func newBreaker(now func() time.Time) *breaker {
	return &breaker{now: now, backoff: breakerInitialBackoff}
}

// isOpen reports whether to skip the service account, and for how long.
func (b *breaker) isOpen() (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	remaining := b.openUntil.Sub(b.now())

	return remaining, remaining > 0
}

// trip opens the breaker for the current backoff and doubles the backoff for
// the next trip. It returns the backoff applied, or zero if the breaker was
// already open, which happens to a request that started before it opened.
func (b *breaker) trip() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	if now.Before(b.openUntil) {
		return 0
	}

	applied := b.backoff
	b.openUntil = now.Add(applied)
	b.backoff = min(2*applied, breakerMaxBackoff)
	b.tripped = true

	return applied
}

// reset closes the breaker and restores the initial backoff. It reports
// whether the breaker had been tripped.
func (b *breaker) reset() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	wasTripped := b.tripped
	b.openUntil = time.Time{}
	b.backoff = breakerInitialBackoff
	b.tripped = false

	return wasTripped
}

// logLimiter allows one log line per key per logInterval.
type logLimiter struct {
	mu         sync.Mutex
	now        func() time.Time
	last       map[string]time.Time
	suppressed map[string]int
}

func newLogLimiter(now func() time.Time) *logLimiter {
	return &logLimiter{now: now, last: map[string]time.Time{}, suppressed: map[string]int{}}
}

// allow reports whether to log key now, and how many lines for key were
// suppressed since the last one.
func (l *logLimiter) allow(key string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if last, ok := l.last[key]; ok && now.Sub(last) < logInterval {
		l.suppressed[key]++

		return 0, false
	}

	suppressed := l.suppressed[key]
	l.last[key] = now
	l.suppressed[key] = 0

	return suppressed, true
}
