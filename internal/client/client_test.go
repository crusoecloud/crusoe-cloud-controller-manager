package client_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	crusoeapi "github.com/crusoecloud/client-go/swagger/v1alpha5"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testProjectID  = "project-123"
	testInstanceID = "inst-abc-123"
)

func newTestClient(serverURL string) *client.APIClientImpl {
	cfg := crusoeapi.NewConfiguration()
	cfg.BasePath = serverURL
	cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}

	return &client.APIClientImpl{
		CrusoeAPIClient: crusoeapi.NewAPIClient(cfg),
	}
}

func TestGetInstanceByID_EmptyInstanceID(t *testing.T) {
	t.Parallel()

	c := newTestClient("http://localhost:1")
	inst, resp, err := c.GetInstanceByID(context.Background(), "")
	if resp != nil {
		defer resp.Body.Close()
	}

	require.Nil(t, inst)
	require.Nil(t, resp)
	require.ErrorIs(t, err, client.ErrEmptyInstanceID)
}

func TestGetInstanceByID_MissingProjectID(t *testing.T) {
	t.Setenv(client.CrusoeProjectID, "")

	c := newTestClient("http://localhost:1")
	inst, resp, err := c.GetInstanceByID(context.Background(), testInstanceID)
	if resp != nil {
		defer resp.Body.Close()
	}

	require.Nil(t, inst)
	require.Nil(t, resp)
	require.ErrorIs(t, err, client.ErrProjectIDNotSet)
}

func TestGetInstanceByID_Success(t *testing.T) {
	t.Setenv(client.CrusoeProjectID, testProjectID)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(`{"items": [{"id": "` + testInstanceID + `", "name": "node-1"}]}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(srv.URL)
	inst, resp, err := c.GetInstanceByID(context.Background(), testInstanceID)
	if resp != nil {
		defer resp.Body.Close()
	}

	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, inst)
	assert.Equal(t, testInstanceID, inst.Id)
	assert.Equal(t, "node-1", inst.Name)
}

func TestGetInstanceByID_EmptyItemsReturnsErrInstanceNotFound(t *testing.T) {
	t.Setenv(client.CrusoeProjectID, testProjectID)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(`{"items": []}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(srv.URL)
	inst, resp, err := c.GetInstanceByID(context.Background(), testInstanceID)
	if resp != nil {
		defer resp.Body.Close()
	}

	require.Nil(t, inst)
	require.NotNil(t, resp)
	require.ErrorIs(t, err, client.ErrInstanceNotFound)
}

func TestGetInstanceByID_HTTPErrorCodes(t *testing.T) {
	t.Setenv(client.CrusoeProjectID, testProjectID)

	statusCodes := []int{
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
		http.StatusNotFound,
		http.StatusUnauthorized,
		http.StatusForbidden,
	}

	for _, code := range statusCodes {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			if _, err := w.Write([]byte(`{"message": "error"}`)); err != nil {
				t.Error(err)
			}
		}))

		c := newTestClient(srv.URL)
		inst, resp, err := c.GetInstanceByID(context.Background(), testInstanceID)
		if resp != nil {
			resp.Body.Close()
		}
		srv.Close()

		require.Nil(t, inst)
		require.NotNil(t, resp)
		require.Error(t, err)
		assert.NotErrorIs(t, err, client.ErrInstanceNotFound)
	}
}

func TestGetInstanceByID_ConnectionRefused(t *testing.T) {
	t.Setenv(client.CrusoeProjectID, testProjectID)

	// Start and immediately close a listener to get an unused port.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	srvURL := srv.URL
	srv.Close()

	c := newTestClient(srvURL)
	inst, resp, err := c.GetInstanceByID(context.Background(), testInstanceID)
	if resp != nil {
		defer resp.Body.Close()
	}

	require.Nil(t, inst)
	require.Nil(t, resp)
	require.Error(t, err)
	assert.NotErrorIs(t, err, client.ErrInstanceNotFound)
}
