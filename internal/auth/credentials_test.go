package auth_test

import (
	"testing"

	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/auth"
	"github.com/stretchr/testify/require"
)

//nolint:funlen // one table row per settings combination
func TestCredentialsValidateAndMode(t *testing.T) {
	t.Parallel()

	const (
		key      = "access-key"
		secret   = "secret-key"
		id       = "client-id"
		idSecret = "client-secret"
		tokenURL = "https://auth.cloud.crusoe.xyz/oauth2/token" //nolint:gosec // a URL, not a secret
		audience = "https://api.cloud.crusoe.xyz"
	)

	cases := map[string]struct {
		creds    auth.Credentials
		wantErr  error
		wantMode string
	}{
		"nothing set": {
			creds:   auth.Credentials{},
			wantErr: auth.ErrNoCredentials,
		},
		"user keys only": {
			creds:    auth.Credentials{AccessKey: key, SecretKey: secret},
			wantMode: auth.ModeUserKeysOnly,
		},
		// A cluster created with the flag off: clusterlet sends the token URL
		// and audience for every cluster, but no service account Secret exists.
		"user keys with token endpoint but no service account": {
			creds: auth.Credentials{
				AccessKey: key, SecretKey: secret, TokenURL: tokenURL, Audience: audience,
			},
			wantMode: auth.ModeUserKeysOnly,
		},
		"service account only": {
			creds: auth.Credentials{
				ClientID: id, ClientSecret: idSecret, TokenURL: tokenURL, Audience: audience,
			},
			wantMode: auth.ModeServiceAccountOnly,
		},
		"service account and user keys": {
			creds: auth.Credentials{
				AccessKey: key, SecretKey: secret,
				ClientID: id, ClientSecret: idSecret, TokenURL: tokenURL, Audience: audience,
			},
			wantMode: auth.ModeServiceAccountWithFallback,
		},
		"client id without secret": {
			creds: auth.Credentials{
				AccessKey: key, SecretKey: secret, ClientID: id, TokenURL: tokenURL, Audience: audience,
			},
			wantErr: auth.ErrIncompleteServiceAccount,
		},
		"client secret without id": {
			creds: auth.Credentials{
				AccessKey: key, SecretKey: secret, ClientSecret: idSecret, TokenURL: tokenURL, Audience: audience,
			},
			wantErr: auth.ErrIncompleteServiceAccount,
		},
		"access key without secret key": {
			creds: auth.Credentials{
				AccessKey: key, ClientID: id, ClientSecret: idSecret, TokenURL: tokenURL, Audience: audience,
			},
			wantErr: auth.ErrIncompleteUserKeys,
		},
		"secret key without access key": {
			creds:   auth.Credentials{SecretKey: secret},
			wantErr: auth.ErrIncompleteUserKeys,
		},
		"service account without token url": {
			creds: auth.Credentials{
				AccessKey: key, SecretKey: secret, ClientID: id, ClientSecret: idSecret, Audience: audience,
			},
			wantErr: auth.ErrMissingTokenEndpoint,
		},
		"service account without audience": {
			creds: auth.Credentials{
				AccessKey: key, SecretKey: secret, ClientID: id, ClientSecret: idSecret, TokenURL: tokenURL,
			},
			wantErr: auth.ErrMissingTokenEndpoint,
		},
		"service account without token url or audience": {
			creds:   auth.Credentials{ClientID: id, ClientSecret: idSecret},
			wantErr: auth.ErrMissingTokenEndpoint,
		},
		"token endpoint only": {
			creds:   auth.Credentials{TokenURL: tokenURL, Audience: audience},
			wantErr: auth.ErrNoCredentials,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tc.creds.Validate()
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)

				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantMode, tc.creds.Mode())
		})
	}
}
