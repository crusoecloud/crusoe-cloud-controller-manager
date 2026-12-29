package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	clientauth "github.com/crusoecloud/client-go/auth"
	crusoeapi "github.com/crusoecloud/client-go/swagger/v1alpha5"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/metrics"
	"golang.org/x/oauth2"
)

const (
	timestampHeader = "X-Crusoe-Timestamp"
	authHeader      = "Authorization"
	authVersion     = "1.0"
)

var errSemicolonSeparator = errors.New("invalid semicolon separator in query")

// AuthenticatingTransport is a struct implementing http.Roundtripper
// that authenticates a request to Crusoe Cloud before sending it out.
type AuthenticatingTransport struct {
	http.RoundTripper
	keyID     string
	secretKey string
}

func NewAuthenticatingTransport(r http.RoundTripper, keyID, secretKey string) AuthenticatingTransport {
	if r == nil {
		r = http.DefaultTransport
	}

	return AuthenticatingTransport{
		RoundTripper: r,
		keyID:        keyID,
		secretKey:    secretKey,
	}
}

func (t AuthenticatingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := addSignature(r, t.keyID, t.secretKey); err != nil {
		return nil, err
	}

	//nolint:wrapcheck // error should be forwarded here.
	return t.RoundTripper.RoundTrip(r)
}

// Verifies if the token signature is valid for a given request.
func addSignature(req *http.Request, encodedKeyID, encodedKey string) error {
	req.Header.Set(timestampHeader, time.Now().UTC().Format(time.RFC3339))

	message, err := generateMessageV1_0(req)
	if err != nil {
		return err
	}
	signature, err := signMessageV1_0(message, encodedKey)
	if err != nil {
		return err
	}

	req.Header.Set(authHeader,
		"Bearer "+fmt.Sprintf("%s:%s:%s", authVersion, encodedKeyID, base64.RawURLEncoding.EncodeToString(signature)))

	return nil
}

// Generates a sha256/hmac checksum of a given message.
func signMessageV1_0(message []byte, encodedKey string) ([]byte, error) {
	// Key is b64 encoded.
	expectedKey, err := base64.RawURLEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, fmt.Errorf("failed to decode key: %w", err)
	}

	mac := hmac.New(sha256.New, expectedKey)
	mac.Write(message)

	return mac.Sum(nil), nil
}

// Per RFC, the message consists of:
// --start--
// http_path\n
// canonicalized_request_params\n
// http_verb\n
// timestamp_header_value\n
// --end--.
func generateMessageV1_0(req *http.Request) ([]byte, error) {
	messageString := strings.Builder{}

	// http_path\n
	messageString.WriteString(req.URL.Path + "\n")
	// canonicalized_request_params\n
	canonicalQuery, err := canonicalizeQuery(req.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	messageString.WriteString(canonicalQuery + "\n")
	// http_verb\n
	messageString.WriteString(req.Method + "\n")
	// timestamp_header_value\n
	messageString.WriteString(req.Header.Get(timestampHeader) + "\n")

	return []byte(messageString.String()), nil
}

// Canonicalizes the query into a deterministic string.
// see https://cs.opensource.google/go/go/+/refs/tags/go1.18.8:src/net/url/url.go;l=921
func canonicalizeQuery(query string) (canonicalQuery string, err error) {
	values := make(map[string][]string)
	for query != "" {
		key := query
		if i := strings.IndexAny(key, "&"); i >= 0 {
			key, query = key[:i], key[i+1:]
		} else {
			query = ""
		}
		if strings.Contains(key, ";") {
			err = errSemicolonSeparator

			continue
		}
		if key == "" {
			continue
		}

		key, value, _ := strings.Cut(key, "=")
		key, err1 := url.QueryUnescape(key)
		if err1 != nil {
			if err == nil {
				err = err1
			}

			continue
		}
		value, err1 = url.QueryUnescape(value)
		if err1 != nil {
			if err == nil {
				err = err1
			}

			continue
		}
		values[key] = append(values[key], value)
	}

	return encodeQuery(values), err
}

// encodeQuery encodes a key-value map representing the query into a deterministic string.
// see https://cs.opensource.google/go/go/+/refs/tags/go1.17.6:src/net/url/url.go;l=974
func encodeQuery(values map[string][]string) string {
	if values == nil {
		return ""
	}
	var buf strings.Builder
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vs := values[k]
		keyEscaped := url.QueryEscape(k)
		for _, v := range vs {
			if buf.Len() > 0 {
				buf.WriteByte('&')
			}
			buf.WriteString(keyEscaped)
			buf.WriteByte('=')
			buf.WriteString(url.QueryEscape(v))
		}
	}

	return buf.String()
}

// NewCrusoeClient builds the Crusoe API client for creds, after checking them
// with Validate:
//
//   - user API keys only: every request is signed by AuthenticatingTransport,
//     as before service accounts existed;
//   - service account only: every request carries the service account's
//     bearer token;
//   - both: the token first, and the signature when the service account is
//     rejected (see serviceAccountTransport).
//
// The retry transport is outermost, so each attempt chooses its credential and
// signs afresh. The metrics transport records every attempt once, however it
// was authenticated, so signing and token failures are counted too (as code
// "<error>").
//
// The token source keeps ctx for every token refresh, so pass a context that
// lives as long as the process. Tokens are fetched on the first request, not
// here, so a rejected service account does not fail startup.
func NewCrusoeClient(
	ctx context.Context, host string, creds *Credentials, userAgent string,
) (*crusoeapi.APIClient, error) {
	transport, err := newTransport(
		withTokenHTTPClient(ctx, http.DefaultTransport, userAgent), creds, time.Now, metricsRecorder{})
	if err != nil {
		return nil, err
	}

	cfg := crusoeapi.NewConfiguration()
	cfg.UserAgent = userAgent
	cfg.BasePath = host
	// A client of its own: signing through http.DefaultClient would sign every
	// request made through it, whatever the host.
	cfg.HTTPClient = &http.Client{
		Transport: NewRetryTransport(metrics.NewTransport(transport), DefaultRetryConfig()),
	}

	return crusoeapi.NewAPIClient(cfg), nil
}

// tokenFetchTimeout bounds one token request: the bound client-go applies when
// the context carries no HTTP client of its own.
const tokenFetchTimeout = 30 * time.Second

// withTokenHTTPClient gives the token source an HTTP client that sends
// userAgent. Without it, token requests carry Go's default user agent, and the
// token endpoint's logs cannot tell the CCM's requests from those of the other
// add-ons that use the same service account. A client already in ctx is kept.
//
// oauth2 also uses this client's transport as the base for the API requests it
// authenticates. Those already carry the CCM's user agent, so the transport
// only fills the header in when it is missing.
func withTokenHTTPClient(ctx context.Context, base http.RoundTripper, userAgent string) context.Context {
	if userAgent == "" || ctx.Value(oauth2.HTTPClient) != nil {
		return ctx
	}

	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{
		Timeout:   tokenFetchTimeout,
		Transport: userAgentTransport{next: base, userAgent: userAgent},
	})
}

// userAgentTransport sets the User-Agent header on requests that have none.
type userAgentTransport struct {
	next      http.RoundTripper
	userAgent string
}

// RoundTrip implements http.RoundTripper.
func (t userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("User-Agent") == "" {
		// A RoundTripper must not modify the caller's request.
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", t.userAgent)
	}

	//nolint:wrapcheck // transport errors are forwarded unchanged, like every RoundTripper
	return t.next.RoundTrip(req)
}

// newTransport returns the authenticating transport for creds, without the
// metrics layer.
func newTransport(
	ctx context.Context, creds *Credentials, now func() time.Time, rec recorder,
) (http.RoundTripper, error) {
	if err := creds.Validate(); err != nil {
		return nil, err
	}

	var userKeys http.RoundTripper
	if creds.HasUserKeys() {
		userKeys = NewAuthenticatingTransport(http.DefaultTransport, creds.AccessKey, creds.SecretKey)
	}
	if !creds.HasServiceAccount() {
		return userKeys, nil
	}

	// client-go rejects a token URL that is not https, and bounds each token
	// fetch at 30 seconds unless ctx carries its own oauth2.HTTPClient.
	saCfg, err := clientauth.NewClientSecretConfig(
		ctx, creds.ClientID, creds.ClientSecret, creds.TokenURL, creds.Audience)
	if err != nil {
		return nil, fmt.Errorf("building the service account token source: %w", err)
	}

	return newServiceAccountTransport(saCfg.HTTPClient.Transport, userKeys, now, rec), nil
}
