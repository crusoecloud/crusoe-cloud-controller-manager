package auth

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	defaultMaxAttempts    = 3
	defaultInitialBackoff = 500 * time.Millisecond
	defaultMaxBackoff     = 4 * time.Second
	defaultAttemptTimeout = 15 * time.Second
	maxDrainBytes         = 4096
)

var errRetryAttemptsExhausted = errors.New("retry attempts exhausted")

type RetryConfig struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	AttemptTimeout time.Duration
}

func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxAttempts:    defaultMaxAttempts,
		InitialBackoff: defaultInitialBackoff,
		MaxBackoff:     defaultMaxBackoff,
		AttemptTimeout: defaultAttemptTimeout,
	}
}

type RetryTransport struct {
	next http.RoundTripper
	cfg  RetryConfig
}

func NewRetryTransport(next http.RoundTripper, cfg RetryConfig) *RetryTransport {
	if next == nil {
		next = http.DefaultTransport
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = defaultMaxAttempts
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultInitialBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	if cfg.AttemptTimeout == 0 {
		cfg.AttemptTimeout = defaultAttemptTimeout
	}

	return &RetryTransport{
		next: next,
		cfg:  cfg,
	}
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelOnCloseReadCloser) Close() error {
	defer c.once.Do(c.cancel)
	if c.ReadCloser != nil {
		if err := c.ReadCloser.Close(); err != nil {
			return fmt.Errorf("failed to close response body: %w", err)
		}
	}

	return nil
}

func isIdempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isRetryableStatus(code int) bool {
	return (code >= http.StatusInternalServerError && code <= 599) || code == http.StatusTooManyRequests
}

func (t *RetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	maxAttempts := t.cfg.MaxAttempts
	if !isIdempotentMethod(req.Method) {
		maxAttempts = 1
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		resp, retry, err := t.executeAttempt(req, attempt, maxAttempts)
		if !retry {
			return resp, err
		}

		if sleepErr := t.sleepBackoff(req.Context(), attempt); sleepErr != nil {
			return nil, sleepErr
		}
	}

	return nil, errRetryAttemptsExhausted
}

func (t *RetryTransport) executeAttempt(
	req *http.Request, attempt, maxAttempts int,
) (*http.Response, bool, error) {
	var (
		attemptCtx context.Context
		cancel     context.CancelFunc
	)
	if t.cfg.AttemptTimeout > 0 {
		attemptCtx, cancel = context.WithTimeout(req.Context(), t.cfg.AttemptTimeout)
	} else {
		attemptCtx, cancel = context.WithCancel(req.Context())
	}

	attemptReq := req.Clone(attemptCtx)
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			cancel()

			return nil, false, fmt.Errorf("failed to get request body: %w", err)
		}
		attemptReq.Body = body
	}

	resp, err := t.next.RoundTrip(attemptReq)
	if err != nil {
		if req.Context().Err() != nil {
			cancel()

			return nil, false, fmt.Errorf("request cancelled: %w", req.Context().Err())
		}
		if attempt == maxAttempts {
			cancel()

			//nolint:wrapcheck // pass-through RoundTrip transport error
			return nil, false, err
		}
		cancel()

		return nil, true, nil
	}

	if isRetryableStatus(resp.StatusCode) {
		if attempt == maxAttempts {
			resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}

			return resp, false, nil
		}
		if resp.Body != nil {
			//nolint:errcheck // best-effort drain before closing connection
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
			_ = resp.Body.Close()
		}
		cancel()

		return nil, true, nil
	}

	resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}

	return resp, false, nil
}

func (t *RetryTransport) sleepBackoff(ctx context.Context, attempt int) error {
	backoff := computeBackoff(attempt, t.cfg.InitialBackoff, t.cfg.MaxBackoff)
	timer := time.NewTimer(backoff)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("context cancelled during retry backoff: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

func computeBackoff(attempt int, initial, maxDuration time.Duration) time.Duration {
	if attempt <= 1 {
		return jitter(initial)
	}
	shift := attempt - 1
	if shift > 30 {
		return jitter(maxDuration)
	}
	backoff := initial * (1 << shift)
	if backoff > maxDuration || backoff <= 0 {
		backoff = maxDuration
	}

	return jitter(backoff)
}

func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return d
	}
	r := float64(binary.LittleEndian.Uint64(b[:])%1000) / 1000.0
	factor := 0.8 + 0.4*r

	return time.Duration(float64(d) * factor)
}
