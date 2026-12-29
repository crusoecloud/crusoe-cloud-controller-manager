package auth

import (
	"context"
	"net/http"
	"sync"
	"time"
)

const (
	BreakerInitialBackoff = breakerInitialBackoff
	BreakerMaxBackoff     = breakerMaxBackoff
	TokenFetchTimeout     = tokenFetchTimeout
)

// WithTokenHTTPClientForTest exposes withTokenHTTPClient.
//
//nolint:gochecknoglobals // test-only alias
var WithTokenHTTPClientForTest = withTokenHTTPClient

// FakeRecorder counts the service account metrics for one test, instead of
// the process-wide metrics.
type FakeRecorder struct {
	mu        sync.Mutex
	successes int
	fallbacks map[string]int
	open      bool
}

func (f *FakeRecorder) success() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.successes++
}

func (f *FakeRecorder) fallback(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fallbacks == nil {
		f.fallbacks = map[string]int{}
	}
	f.fallbacks[reason]++
}

func (f *FakeRecorder) breakerOpen(open bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = open
}

// Successes returns the number of requests the API accepted with the token.
func (f *FakeRecorder) Successes() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.successes
}

// Fallbacks returns the number of fallbacks with reason.
func (f *FakeRecorder) Fallbacks(reason string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.fallbacks[reason]
}

// TotalFallbacks returns the number of fallbacks for any reason.
func (f *FakeRecorder) TotalFallbacks() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	total := 0
	for _, n := range f.fallbacks {
		total += n
	}

	return total
}

// IsBreakerOpen returns the last breaker state recorded.
func (f *FakeRecorder) IsBreakerOpen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.open
}

// NewTransportForTest is newTransport with a test clock and recorder.
func NewTransportForTest(
	ctx context.Context, creds *Credentials, now func() time.Time, rec *FakeRecorder,
) (http.RoundTripper, error) {
	return newTransport(ctx, creds, now, rec)
}
