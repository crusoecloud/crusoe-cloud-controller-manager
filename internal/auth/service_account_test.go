package auth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clientauth "github.com/crusoecloud/client-go/auth"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/auth"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/metrics"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

const (
	testAccessKey    = "test-access-key"
	testClientID     = "test-client-id"
	testClientSecret = "test-client-secret"
	testAudience     = "https://api.cloud.crusoe.test"
	testToken        = "test-jwt"

	authToken = "token" // the request carried the service account token
	authKeys  = "keys"  // the request was signed with the user API keys
)

//nolint:gochecknoglobals // a fixed test value that cannot be a constant
var testSecretKey = base64.RawURLEncoding.EncodeToString([]byte("test-secret"))

// fakeClock drives the breaker and the log limiter.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// tokenServer is a fake OAuth2 token endpoint. It issues testToken for the
// test client credentials and audience, unless status is set.
type tokenServer struct {
	*httptest.Server
	status    atomic.Int64
	hits      atomic.Int64
	userAgent atomic.Value // the User-Agent of the last token request
}

func newTokenServer(t *testing.T) *tokenServer {
	t.Helper()

	ts := &tokenServer{}
	ts.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.hits.Add(1)
		ts.userAgent.Store(r.UserAgent())
		w.Header().Set("Content-Type", "application/json")

		status, body := ts.answer(r)
		w.WriteHeader(status)
		if _, err := io.WriteString(w, body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(ts.Close)

	return ts
}

// answer returns the token endpoint's status and body for r.
func (ts *tokenServer) answer(r *http.Request) (status int, body string) {
	id, secret, ok := r.BasicAuth()
	if err := r.ParseForm(); err != nil || !ok || id != testClientID || secret != testClientSecret {
		return http.StatusUnauthorized, `{"error":"invalid_client"}`
	}
	if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("audience") != testAudience {
		return http.StatusBadRequest, `{"error":"invalid_request"}`
	}
	if forced := int(ts.status.Load()); forced != 0 {
		return forced, `{"error":"rejected"}`
	}

	return http.StatusOK, fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, testToken)
}

func (ts *tokenServer) Hits() int { return int(ts.hits.Load()) }

// apiServer is a fake Crusoe API. It records how each request was
// authenticated and its body, and answers tokenStatus to token requests and
// 200 to signed ones.
type apiServer struct {
	*httptest.Server
	tokenStatus atomic.Int64
	mu          sync.Mutex
	auths       []string
	bodies      []string
}

func newAPIServer(t *testing.T) *apiServer {
	t.Helper()

	api := &apiServer{}
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		header := r.Header.Get("Authorization")
		kind := "none"
		switch {
		case header == "Bearer "+testToken:
			kind = authToken
		case strings.HasPrefix(header, "Bearer 1.0:"+testAccessKey+":"):
			kind = authKeys
		}

		api.mu.Lock()
		api.auths = append(api.auths, kind)
		api.bodies = append(api.bodies, string(body))
		api.mu.Unlock()

		if status := int(api.tokenStatus.Load()); kind == authToken && status != 0 {
			w.WriteHeader(status)

			return
		}
		if kind == "none" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(api.Close)

	return api
}

func (api *apiServer) Auths() []string {
	api.mu.Lock()
	defer api.mu.Unlock()

	return append([]string(nil), api.auths...)
}

func (api *apiServer) Bodies() []string {
	api.mu.Lock()
	defer api.mu.Unlock()

	return append([]string(nil), api.bodies...)
}

func credsFor(tokenURL string, serviceAccount, userKeys bool) *auth.Credentials {
	creds := &auth.Credentials{}
	if serviceAccount {
		creds.ClientID = testClientID
		creds.ClientSecret = testClientSecret
		creds.TokenURL = tokenURL
		creds.Audience = testAudience
	}
	if userKeys {
		creds.AccessKey = testAccessKey
		creds.SecretKey = testSecretKey
	}

	return creds
}

type harness struct {
	token  *tokenServer
	api    *apiServer
	clock  *fakeClock
	rec    *auth.FakeRecorder
	client *http.Client
}

func newHarness(t *testing.T, serviceAccount, userKeys bool) *harness {
	t.Helper()

	h := &harness{
		token: newTokenServer(t),
		api:   newAPIServer(t),
		clock: newFakeClock(),
		rec:   &auth.FakeRecorder{},
	}
	// The token endpoint's test certificate is trusted only by its own client.
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, h.token.Client())
	transport, err := auth.NewTransportForTest(ctx,
		credsFor(h.token.URL+"/oauth2/token", serviceAccount, userKeys), h.clock.Now, h.rec)
	require.NoError(t, err)
	h.client = &http.Client{Transport: transport}

	return h
}

// get sends a GET to the fake API and returns the status, or an error.
func (h *harness) get(t *testing.T) (int, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		h.api.URL+"/v1alpha5/projects/p/compute/vms/instances", http.NoBody)
	require.NoError(t, err)

	resp, err := h.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("GET: %w", err)
	}
	require.NoError(t, resp.Body.Close())

	return resp.StatusCode, nil
}

func (h *harness) mustGet(t *testing.T) int {
	t.Helper()

	status, err := h.get(t)
	require.NoError(t, err)

	return status
}

func TestTransportSelection(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		serviceAccount, userKeys bool
		wantAuth                 string
		wantSuccesses            int
		wantTokenHits            int
	}{
		"user keys only": {
			userKeys: true, wantAuth: authKeys,
		},
		"service account only": {
			serviceAccount: true, wantAuth: authToken, wantSuccesses: 1, wantTokenHits: 1,
		},
		"service account and user keys": {
			serviceAccount: true, userKeys: true, wantAuth: authToken, wantSuccesses: 1, wantTokenHits: 1,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, tc.serviceAccount, tc.userKeys)
			require.Equal(t, 0, h.token.Hits(), "a token was fetched before the first request")

			require.Equal(t, http.StatusOK, h.mustGet(t))
			require.Equal(t, http.StatusOK, h.mustGet(t))

			require.Equal(t, []string{tc.wantAuth, tc.wantAuth}, h.api.Auths())
			require.Equal(t, 2*tc.wantSuccesses, h.rec.Successes())
			require.Equal(t, tc.wantTokenHits, h.token.Hits(), "the token is cached between requests")
			require.Zero(t, h.rec.TotalFallbacks())
		})
	}
}

func TestFallbackOnAPIRejection(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		status       int
		reason       string
		opensBreaker bool
	}{
		// A 401 to a valid token means service account auth is off for the
		// org: skip the service account for a while.
		"401": {status: http.StatusUnauthorized, reason: metrics.FallbackUnauthorized, opensBreaker: true},
		// A 403 can mean one missing permission: keep trying the service account.
		"403": {status: http.StatusForbidden, reason: metrics.FallbackForbidden},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, true, true)
			h.api.tokenStatus.Store(int64(tc.status))

			require.Equal(t, http.StatusOK, h.mustGet(t))
			require.Equal(t, []string{authToken, authKeys}, h.api.Auths())
			require.Equal(t, 1, h.rec.Fallbacks(tc.reason))
			require.Zero(t, h.rec.Successes())
			require.Equal(t, tc.opensBreaker, h.rec.IsBreakerOpen())

			require.Equal(t, http.StatusOK, h.mustGet(t))
			if tc.opensBreaker {
				require.Equal(t, []string{authToken, authKeys, authKeys}, h.api.Auths())
				require.Equal(t, 1, h.rec.Fallbacks(metrics.FallbackBreakerOpen))
			} else {
				require.Equal(t, []string{authToken, authKeys, authToken, authKeys}, h.api.Auths())
				require.Equal(t, 2, h.rec.Fallbacks(tc.reason))
			}
		})
	}
}

func TestFallbackOnTokenRejection(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		status int
		reason string
	}{
		"400 invalid_client": {status: http.StatusBadRequest, reason: metrics.FallbackTokenRejected},
		"401":                {status: http.StatusUnauthorized, reason: metrics.FallbackTokenRejected},
		"403":                {status: http.StatusForbidden, reason: metrics.FallbackTokenRejected},
		"429":                {status: http.StatusTooManyRequests, reason: metrics.FallbackTokenRateLimited},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, true, true)
			h.token.status.Store(int64(tc.status))

			require.Equal(t, http.StatusOK, h.mustGet(t))
			require.Equal(t, []string{authKeys}, h.api.Auths(), "the API never saw a token")
			require.Equal(t, 1, h.rec.Fallbacks(tc.reason))
			require.True(t, h.rec.IsBreakerOpen())
			require.Equal(t, 1, h.token.Hits())

			// While the breaker is open the token endpoint is not contacted.
			require.Equal(t, http.StatusOK, h.mustGet(t))
			require.Equal(t, []string{authKeys, authKeys}, h.api.Auths())
			require.Equal(t, 1, h.rec.Fallbacks(metrics.FallbackBreakerOpen))
			require.Equal(t, 1, h.token.Hits())
		})
	}
}

func TestFallbackWithBadClientSecret(t *testing.T) {
	t.Parallel()

	tokenSrv := newTokenServer(t)
	api := newAPIServer(t)
	rec := &auth.FakeRecorder{}
	creds := credsFor(tokenSrv.URL, true, true)
	creds.ClientSecret = "wrong"
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, tokenSrv.Client())
	transport, err := auth.NewTransportForTest(ctx, creds, newFakeClock().Now, rec)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, api.URL, http.NoBody)
	require.NoError(t, err)
	resp, err := (&http.Client{Transport: transport}).Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, []string{authKeys}, api.Auths())
	require.Equal(t, 1, rec.Fallbacks(metrics.FallbackTokenRejected))
}

func TestNoFallbackOnOutage(t *testing.T) {
	t.Parallel()

	t.Run("API 5xx", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, true, true)
		h.api.tokenStatus.Store(http.StatusServiceUnavailable)

		require.Equal(t, http.StatusServiceUnavailable, h.mustGet(t))
		require.Equal(t, []string{authToken}, h.api.Auths())
		require.Zero(t, h.rec.TotalFallbacks())
		require.Zero(t, h.rec.Successes())
		require.False(t, h.rec.IsBreakerOpen())
	})

	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway} {
		t.Run(fmt.Sprintf("token endpoint %d", status), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, true, true)
			h.token.status.Store(int64(status))

			_, err := h.get(t)
			require.Error(t, err)
			require.Empty(t, h.api.Auths())
			require.Zero(t, h.rec.TotalFallbacks())
			require.False(t, h.rec.IsBreakerOpen())

			// Nothing is remembered: the next request asks again.
			_, err = h.get(t)
			require.Error(t, err)
			require.Equal(t, 2, h.token.Hits())
		})
	}

	t.Run("token endpoint unreachable", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, true, true)
		h.token.Close()

		_, err := h.get(t)
		require.Error(t, err)
		require.Empty(t, h.api.Auths())
		require.Zero(t, h.rec.TotalFallbacks())
		require.False(t, h.rec.IsBreakerOpen())
	})

	t.Run("API unreachable", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, true, true)
		h.api.Close()

		_, err := h.get(t)
		require.Error(t, err)
		require.Zero(t, h.rec.TotalFallbacks())
		require.Equal(t, 1, h.token.Hits())
	})
}

func TestFallbackReplaysBody(t *testing.T) {
	t.Parallel()

	h := newHarness(t, true, true)
	h.api.tokenStatus.Store(http.StatusUnauthorized)

	// A bytes.Reader body gets a GetBody, so it can be replayed.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		h.api.URL, bytes.NewReader([]byte(`{"name":"node-1"}`)))
	require.NoError(t, err)
	resp, err := h.client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, []string{authToken, authKeys}, h.api.Auths())
	require.Equal(t, []string{`{"name":"node-1"}`, `{"name":"node-1"}`}, h.api.Bodies())
}

func TestNoFallbackWithUnreplayableBody(t *testing.T) {
	t.Parallel()

	h := newHarness(t, true, true)
	h.api.tokenStatus.Store(http.StatusUnauthorized)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		h.api.URL, io.NopCloser(strings.NewReader("stream")))
	require.NoError(t, err)
	require.Nil(t, req.GetBody)
	resp, err := h.client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, http.StatusUnauthorized, resp.StatusCode, "the rejection is returned as is")
	require.Equal(t, []string{authToken}, h.api.Auths())
	require.Zero(t, h.rec.TotalFallbacks())
}

func TestBreakerBackoffDoublesAndResets(t *testing.T) {
	t.Parallel()

	h := newHarness(t, true, true)
	h.token.status.Store(http.StatusUnauthorized)

	require.Equal(t, http.StatusOK, h.mustGet(t))
	require.Equal(t, 1, h.token.Hits())

	// Each rejection in a row doubles the backoff, up to the maximum.
	backoff := auth.BreakerInitialBackoff
	for probe := 2; probe <= 6; probe++ {
		h.clock.Advance(backoff - time.Second)
		require.Equal(t, http.StatusOK, h.mustGet(t))
		require.Equal(t, probe-1, h.token.Hits(), "token endpoint contacted %s into a %s backoff",
			backoff-time.Second, backoff)

		h.clock.Advance(time.Second)
		require.Equal(t, http.StatusOK, h.mustGet(t))
		require.Equal(t, probe, h.token.Hits(), "no probe after a %s backoff", backoff)
		require.True(t, h.rec.IsBreakerOpen())

		backoff = min(2*backoff, auth.BreakerMaxBackoff)
	}
	require.Equal(t, auth.BreakerMaxBackoff, backoff)

	// The credential works again: the next probe closes the breaker.
	h.token.status.Store(0)
	h.clock.Advance(backoff)
	require.Equal(t, http.StatusOK, h.mustGet(t))
	require.False(t, h.rec.IsBreakerOpen())
	require.Equal(t, 1, h.rec.Successes())
	require.Equal(t, authToken, h.api.Auths()[len(h.api.Auths())-1])

	// The backoff is back to its initial value after a success.
	h.api.tokenStatus.Store(http.StatusUnauthorized)
	require.Equal(t, http.StatusOK, h.mustGet(t))
	require.True(t, h.rec.IsBreakerOpen())
	h.api.tokenStatus.Store(0)
	h.clock.Advance(auth.BreakerInitialBackoff)
	require.Equal(t, http.StatusOK, h.mustGet(t))
	require.False(t, h.rec.IsBreakerOpen())
	require.Equal(t, 2, h.rec.Successes())
}

func TestServiceAccountOnlyBreakerFailsFast(t *testing.T) {
	t.Parallel()

	h := newHarness(t, true, false)
	h.token.status.Store(http.StatusUnauthorized)

	_, err := h.get(t)
	var retrieveErr *oauth2.RetrieveError
	require.ErrorAs(t, err, &retrieveErr)
	require.True(t, h.rec.IsBreakerOpen())
	require.Equal(t, 1, h.token.Hits())

	_, err = h.get(t)
	require.ErrorIs(t, err, auth.ErrServiceAccountBackoff)
	require.Equal(t, 1, h.token.Hits(), "the token endpoint was contacted while the breaker was open")
	require.Empty(t, h.api.Auths())
	require.Zero(t, h.rec.TotalFallbacks(), "nothing to fall back to")

	h.token.status.Store(0)
	h.clock.Advance(auth.BreakerInitialBackoff)
	require.Equal(t, http.StatusOK, h.mustGet(t))
	require.False(t, h.rec.IsBreakerOpen())
}

func TestServiceAccountOnlyAPIRejectionKeepsTrying(t *testing.T) {
	t.Parallel()

	h := newHarness(t, true, false)
	h.api.tokenStatus.Store(http.StatusUnauthorized)

	require.Equal(t, http.StatusUnauthorized, h.mustGet(t))
	require.Equal(t, http.StatusUnauthorized, h.mustGet(t))
	require.Equal(t, []string{authToken, authToken}, h.api.Auths())
	require.False(t, h.rec.IsBreakerOpen(), "an API 401 costs no token endpoint traffic")
	require.Equal(t, 1, h.token.Hits())
}

func TestNewTransportRejectsBadSettings(t *testing.T) {
	t.Parallel()

	_, err := auth.NewTransportForTest(context.Background(),
		credsFor("http://auth.cloud.crusoe.test/oauth2/token", true, true), time.Now, &auth.FakeRecorder{})
	require.ErrorIs(t, err, clientauth.ErrInsecureTokenURL)

	_, err = auth.NewTransportForTest(context.Background(),
		credsFor("", true, true), time.Now, &auth.FakeRecorder{})
	require.ErrorIs(t, err, auth.ErrMissingTokenEndpoint)
}

func TestNewCrusoeClientRejectsInvalidCredentials(t *testing.T) {
	t.Parallel()

	client, err := auth.NewCrusoeClient(context.Background(), "https://api.crusoe.test",
		&auth.Credentials{ClientID: testClientID}, "test-agent")
	require.ErrorIs(t, err, auth.ErrIncompleteServiceAccount)
	require.Nil(t, client)
}

func TestTokenRequestsCarryUserAgent(t *testing.T) {
	t.Parallel()

	const userAgent = "crusoe-cloud-controller-manager/test"
	tokenSrv := newTokenServer(t)
	api := newAPIServer(t)

	// The test token server's certificate is trusted only by its own client's
	// transport, so that is the base the user agent wrapper goes over.
	ctx := auth.WithTokenHTTPClientForTest(context.Background(), tokenSrv.Client().Transport, userAgent)
	hc, ok := ctx.Value(oauth2.HTTPClient).(*http.Client)
	require.True(t, ok)
	require.Equal(t, auth.TokenFetchTimeout, hc.Timeout, "token requests keep client-go's bound")

	transport, err := auth.NewTransportForTest(ctx, credsFor(tokenSrv.URL, true, true), time.Now, &auth.FakeRecorder{})
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, api.URL, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("User-Agent", "api-client/1.0")
	resp, err := (&http.Client{Transport: transport}).Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, 1, tokenSrv.Hits())
	require.Equal(t, userAgent, tokenSrv.userAgent.Load())
	require.Equal(t, []string{authToken}, api.Auths())
	require.Equal(t, "api-client/1.0", req.Header.Get("User-Agent"), "the caller's request is not modified")
}

func TestWithTokenHTTPClientKeepsAnExistingClient(t *testing.T) {
	t.Parallel()

	existing := &http.Client{}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, existing)
	got := auth.WithTokenHTTPClientForTest(ctx, http.DefaultTransport, "agent")
	require.Same(t, existing, got.Value(oauth2.HTTPClient))

	// No user agent: leave client-go's default in place.
	require.Nil(t, auth.WithTokenHTTPClientForTest(context.Background(), http.DefaultTransport, "").
		Value(oauth2.HTTPClient))
}
