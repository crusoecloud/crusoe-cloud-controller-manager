package crusoe_test

import (
	"testing"

	clientauth "github.com/crusoecloud/client-go/auth"
	crusoe "github.com/crusoecloud/crusoe-cloud-controller-manager/internal"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/auth"
	"github.com/stretchr/testify/require"
)

func TestNewCloudCredentialSettings(t *testing.T) {
	const (
		tokenURL = "https://auth.cloud.crusoe.xyz/oauth2/token" //nolint:gosec // a URL, not a secret
		audience = "https://api.cloud.crusoe.xyz"
	)
	type env = map[string]string
	userKeys := env{crusoe.AccessKey: "access", crusoe.SecretKey: "c2VjcmV0"}
	serviceAccount := env{crusoe.ClientID: "id", crusoe.ClientSecret: "secret"}
	endpoint := env{crusoe.TokenURL: tokenURL, crusoe.Audience: audience}
	httpTokenURL := env{crusoe.TokenURL: "http://auth.cloud.crusoe.xyz/oauth2/token"}

	cases := map[string]struct {
		env     []env
		wantErr error
	}{
		"user keys only": {env: []env{userKeys}},
		"user keys and token endpoint (flag off)": {env: []env{userKeys, endpoint}},
		"service account and user keys":           {env: []env{userKeys, serviceAccount, endpoint}},
		"service account only":                    {env: []env{serviceAccount, endpoint}},
		"nothing":                                 {wantErr: auth.ErrNoCredentials},
		"token endpoint only": {
			env: []env{endpoint}, wantErr: auth.ErrNoCredentials,
		},
		"service account without token endpoint": {
			env: []env{userKeys, serviceAccount}, wantErr: auth.ErrMissingTokenEndpoint,
		},
		"client id without secret": {
			env: []env{userKeys, endpoint, {crusoe.ClientID: "id"}}, wantErr: auth.ErrIncompleteServiceAccount,
		},
		"service account with an http token url": {
			env: []env{userKeys, serviceAccount, endpoint, httpTokenURL}, wantErr: clientauth.ErrInsecureTokenURL,
		},
		"service account with token url but no audience": {
			env: []env{userKeys, serviceAccount, {crusoe.TokenURL: tokenURL}}, wantErr: auth.ErrMissingTokenEndpoint,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Start from all six unset (empty counts as unset), then apply the case.
			for _, key := range []string{
				crusoe.AccessKey, crusoe.SecretKey, crusoe.ClientID, crusoe.ClientSecret, crusoe.TokenURL, crusoe.Audience,
			} {
				t.Setenv(key, "")
			}
			t.Setenv(crusoe.APIEndpoint, "https://api.crusoecloud.test/v1alpha5")
			for _, vars := range tc.env {
				for key, value := range vars {
					t.Setenv(key, value)
				}
			}

			cloud, err := crusoe.NewCloudForTest()
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.Nil(t, cloud)

				return
			}
			require.NoError(t, err)
			require.NotNil(t, cloud)
		})
	}
}
