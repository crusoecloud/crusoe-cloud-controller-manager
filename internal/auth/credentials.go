package auth

import "errors"

// Authentication modes, as logged at startup.
const (
	ModeServiceAccountWithFallback = "service account with fallback"
	ModeServiceAccountOnly         = "service account only"
	ModeUserKeysOnly               = "user keys only"
)

var (
	// ErrIncompleteServiceAccount means only one of the client ID and the
	// client secret is set.
	ErrIncompleteServiceAccount = errors.New(
		"incomplete service account: set both the client ID and the client secret, or neither")
	// ErrIncompleteUserKeys means only one of the access key and the secret
	// key is set.
	ErrIncompleteUserKeys = errors.New(
		"incomplete user API keys: set both the access key and the secret key, or neither")
	// ErrMissingTokenEndpoint means a service account is set without its token
	// URL or audience.
	ErrMissingTokenEndpoint = errors.New(
		"service account needs both a token URL and an audience")
	// ErrNoCredentials means neither a service account nor user API keys are set.
	ErrNoCredentials = errors.New(
		"no Crusoe API credentials: set a service account (client ID and secret) or user API keys")
)

// Credentials holds the credentials the CCM may be given for the Crusoe API.
// While clusters move to per-cluster IAM service accounts, a cluster can carry
// the service account, the cluster creator's user API keys, or both. An empty
// field counts as unset: an optional secretKeyRef to a missing Secret renders
// as an empty string.
type Credentials struct {
	// AccessKey and SecretKey are the cluster creator's user API key pair.
	AccessKey string
	SecretKey string
	// ClientID and ClientSecret identify the cluster's IAM service account.
	ClientID     string
	ClientSecret string
	// TokenURL is the OAuth2 token endpoint, and Audience the audience the
	// token is requested for. Both are required with a service account:
	// neither can be derived from the API endpoint, and client-go would
	// otherwise default them to production. Without a service account they
	// are ignored.
	TokenURL string
	Audience string
}

// HasServiceAccount reports whether both service account values are set.
func (c *Credentials) HasServiceAccount() bool {
	return c.ClientID != "" && c.ClientSecret != ""
}

// HasUserKeys reports whether both user API keys are set.
func (c *Credentials) HasUserKeys() bool {
	return c.AccessKey != "" && c.SecretKey != ""
}

// Validate rejects credentials the CCM cannot start with. It does not
// contact the token endpoint: a rejected service account is handled per
// request, by falling back to the user API keys.
func (c *Credentials) Validate() error {
	if (c.ClientID == "") != (c.ClientSecret == "") {
		return ErrIncompleteServiceAccount
	}
	if (c.AccessKey == "") != (c.SecretKey == "") {
		return ErrIncompleteUserKeys
	}
	if c.HasServiceAccount() && (c.TokenURL == "" || c.Audience == "") {
		return ErrMissingTokenEndpoint
	}
	if !c.HasServiceAccount() && !c.HasUserKeys() {
		return ErrNoCredentials
	}

	return nil
}

// Mode names how requests are authenticated. Call it on credentials that
// passed Validate.
func (c *Credentials) Mode() string {
	switch {
	case c.HasServiceAccount() && c.HasUserKeys():
		return ModeServiceAccountWithFallback
	case c.HasServiceAccount():
		return ModeServiceAccountOnly
	default:
		return ModeUserKeysOnly
	}
}
