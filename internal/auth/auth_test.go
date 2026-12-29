package auth_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fastTestRetryConfig() auth.RetryConfig {
	return auth.RetryConfig{
		MaxAttempts:    3,
		InitialBackoff: 2 * time.Millisecond,
		MaxBackoff:     4 * time.Millisecond,
		AttemptTimeout: 50 * time.Millisecond,
	}
}

//nolint:paralleltest // reads and restores the process-wide http.DefaultClient
func TestNewCrusoeClientLeavesDefaultClientUnsigned(t *testing.T) {
	original := http.DefaultClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport = original })

	headers := make(chan http.Header, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	secret := base64.RawURLEncoding.EncodeToString([]byte("test-secret"))
	client, err := auth.NewCrusoeClient(context.Background(), srv.URL,
		&auth.Credentials{AccessKey: "test-key", SecretKey: secret}, "test-agent")
	require.NoError(t, err)

	assert.Equal(t, original, http.DefaultClient.Transport, "http.DefaultClient.Transport was replaced")

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	unsigned := <-headers
	assert.Empty(t, unsigned.Get("Authorization"), "http.DefaultClient request carried Crusoe credentials")
	assert.Empty(t, unsigned.Get("X-Crusoe-Timestamp"))

	_, resp, err = client.ProjectsApi.GetProject(context.Background(), "p")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	signed := <-headers
	require.True(t, strings.HasPrefix(signed.Get("Authorization"), "Bearer 1.0:test-key:"),
		"Crusoe client request was not signed")
	require.NotEmpty(t, signed.Get("X-Crusoe-Timestamp"))
}

func TestRetryTransport_RetriesOnServerErrorAndSucceeds(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count := attempts.Add(1)
		if count == 1 {
			w.WriteHeader(http.StatusInternalServerError)

			return
		}
		if count == 2 {
			w.WriteHeader(http.StatusBadGateway)

			return
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("ok")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	transport := auth.NewRetryTransport(nil, fastTestRetryConfig())
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "ok", string(body))
	assert.Equal(t, int32(3), attempts.Load())
}

func TestRetryTransport_RetriesOn429(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count := attempts.Add(1)
		if count == 1 {
			w.WriteHeader(http.StatusTooManyRequests)

			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	transport := auth.NewRetryTransport(nil, fastTestRetryConfig())
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), attempts.Load())
}

func TestRetryTransport_PerAttemptTimeout(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := attempts.Add(1)
		if count == 1 {
			// Sleep longer than AttemptTimeout (30ms vs 100ms)
			select {
			case <-time.After(100 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}

			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	cfg := fastTestRetryConfig()
	cfg.AttemptTimeout = 30 * time.Millisecond
	transport := auth.NewRetryTransport(nil, cfg)
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), attempts.Load())
}

func TestRetryTransport_ExhaustsMaxAttempts(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	transport := auth.NewRetryTransport(nil, fastTestRetryConfig())
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, int32(3), attempts.Load())
}

func TestRetryTransport_NonRetryableStatus(t *testing.T) {
	t.Parallel()

	statusCodes := []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
	}

	for _, code := range statusCodes {
		t.Run(http.StatusText(code), func(t *testing.T) {
			t.Parallel()

			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(code)
			}))
			t.Cleanup(srv.Close)

			transport := auth.NewRetryTransport(nil, fastTestRetryConfig())
			client := &http.Client{Transport: transport}

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, code, resp.StatusCode)
			assert.Equal(t, int32(1), attempts.Load())
		})
	}
}

func TestRetryTransport_NonIdempotentMethodsNotRetried(t *testing.T) {
	t.Parallel()

	methods := []string{http.MethodPost, http.MethodDelete, http.MethodPatch}
	for _, method := range methods {
		t.Run(method, func(t *testing.T) {
			t.Parallel()

			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)

			transport := auth.NewRetryTransport(nil, fastTestRetryConfig())
			client := &http.Client{Transport: transport}

			req, err := http.NewRequestWithContext(context.Background(), method, srv.URL, http.NoBody)
			require.NoError(t, err)

			resp, err := client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			assert.Equal(t, int32(1), attempts.Load())
		})
	}
}

func TestRetryTransport_ResponseBodyReadableAfterReturn(t *testing.T) {
	t.Parallel()

	expectedPayload := strings.Repeat("hello-world-payload-data-", 500)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(expectedPayload)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := fastTestRetryConfig()
	cfg.AttemptTimeout = 50 * time.Millisecond
	transport := auth.NewRetryTransport(nil, cfg)
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)

	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, expectedPayload, string(data))
}

func TestRetryTransport_ParentContextCancellation(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel before request

	cfg := fastTestRetryConfig()
	transport := auth.NewRetryTransport(nil, cfg)
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "canceled"))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestRetryTransport_RetriesOnTransportErrorAndSucceeds(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		if attempts.Add(1) < 3 {
			return nil, errors.New("dial tcp: lookup api.crusoecloud.com: i/o timeout")
		}

		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("recovered")),
		}, nil
	})

	transport := auth.NewRetryTransport(base, fastTestRetryConfig())
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(
		context.Background(), http.MethodGet, "https://api.crusoecloud.com/v1alpha5/vms", http.NoBody,
	)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "recovered", string(body))
	assert.Equal(t, int32(3), attempts.Load())
}

func TestRetryTransport_ReSignsPerAttempt(t *testing.T) {
	t.Parallel()

	var timestamps []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts := r.Header.Get("X-Crusoe-Timestamp")
		timestamps = append(timestamps, ts)
		if len(timestamps) < 2 {
			// Sleep a bit so RFC3339 timestamp advances between attempts
			time.Sleep(1100 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)

			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(`{}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	secret := base64.RawURLEncoding.EncodeToString([]byte("test-secret"))
	client, err := auth.NewCrusoeClient(context.Background(), srv.URL,
		&auth.Credentials{AccessKey: "test-key", SecretKey: secret}, "test-agent")
	require.NoError(t, err)

	_, resp, err := client.ProjectsApi.GetProject(context.Background(), "p")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Len(t, timestamps, 2)
	assert.NotEmpty(t, timestamps[0])
	assert.NotEmpty(t, timestamps[1])
	assert.NotEqual(t, timestamps[0], timestamps[1], "each retry attempt must receive fresh signing timestamp")
}
