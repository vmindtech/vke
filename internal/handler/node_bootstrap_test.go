package handler_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/handler"
	"github.com/vmindtech/vke/internal/route"
	"github.com/vmindtech/vke/internal/service"
	"github.com/vmindtech/vke/internal/service/mocks"
)

func bootstrapRequest(t *testing.T, clusterService *mocks.MockIClusterService, token string) (*http.Response, string) {
	t.Helper()
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()

	// Through the real route table: the path vke-agent calls must stay wired to this handler.
	app := fiber.New()
	route.NewRoute(handler.NewAppHandler(appService)).SetupRoutes(&route.AppContext{App: app})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster/cid-1/bootstrap", nil)
	if token != "" {
		req.Header.Set("X-Bootstrap-Token", token)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

func TestNodeBootstrap_ReturnsSecretsOnceTokenIsRedeemed(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "cid-1", "one-time").
		Return(resource.NodeBootstrapResponse{RKE2Token: "join-token", ApplicationCredentialID: "ac-1", ApplicationCredentialSecret: "app-secret"}, nil)

	resp, body := bootstrapRequest(t, clusterService, "  one-time ")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.JSONEq(t, `{"data":{"rke2Token":"join-token","applicationCredentialId":"ac-1","applicationCredentialSecret":"app-secret"}}`, body)
}

// A joining node's response has no credential fields at all.
func TestNodeBootstrap_JoiningNodeResponseHasNoCredential(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "cid-1", "one-time").
		Return(resource.NodeBootstrapResponse{RKE2Token: "join-token"}, nil)

	resp, body := bootstrapRequest(t, clusterService, "one-time")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.JSONEq(t, `{"data":{"rke2Token":"join-token"}}`, body)
}

func TestNodeBootstrap_MissingTokenIsUnauthorized(t *testing.T) {
	// no RedeemNodeBootstrapToken expectation
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))

	resp, body := bootstrapRequest(t, clusterService, "")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.NotContains(t, body, "rke2Token")
}

// A Keystone token does not open this endpoint: only the node's own single-use token does.
func TestNodeBootstrap_KeystoneTokenIsNotAccepted(t *testing.T) {
	ctrl := gomock.NewController(t)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService := mocks.NewMockIAppService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()

	app := fiber.New()
	route.NewRoute(handler.NewAppHandler(appService)).SetupRoutes(&route.AppContext{App: app})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster/cid-1/bootstrap", nil)
	req.Header.Set("X-Auth-Token", "keystone-token")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestNodeBootstrap_RejectedTokenIsUnauthorized(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "cid-1", "used").
		Return(resource.NodeBootstrapResponse{}, service.ErrNodeBootstrapRejected)

	resp, body := bootstrapRequest(t, clusterService, "used")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.NotContains(t, body, "rke2Token")
}

// 5xx tells vke-agent the token was not consumed and the request can be repeated.
func TestNodeBootstrap_InternalFailureIsRetryable(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "cid-1", "one-time").
		Return(resource.NodeBootstrapResponse{}, errors.New("database unavailable: dial tcp 10.0.0.5:3306"))

	resp, body := bootstrapRequest(t, clusterService, "one-time")
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.NotContains(t, body, "10.0.0.5", "internal error details stay out of the response")
	assert.NotContains(t, body, "rke2Token")
}
