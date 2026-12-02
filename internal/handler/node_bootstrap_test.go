package handler_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// The path vke-agent calls. It names no cluster: the token is all a node has.
const bootstrapPath = "/api/v1/node/bootstrap"

func bootstrapApp(t *testing.T, clusterService *mocks.MockIClusterService) *fiber.App {
	t.Helper()
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()

	// Through the real route table: the path vke-agent calls must stay wired to this handler.
	app := fiber.New()
	route.NewRoute(handler.NewAppHandler(appService)).SetupRoutes(&route.AppContext{App: app})
	return app
}

func bootstrapRequest(t *testing.T, clusterService *mocks.MockIClusterService, token string) (*http.Response, string) {
	t.Helper()
	// As vke-agent sends it: an empty JSON object for a body, which the handler does not read.
	req := httptest.NewRequest(http.MethodPost, bootstrapPath, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Bootstrap-Token", token)
	}
	resp, err := bootstrapApp(t, clusterService).Test(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

func TestNodeBootstrap_FirstMasterIsToldEverythingOnceItsTokenIsRedeemed(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "one-time").
		Return(resource.NodeBootstrapResponse{
			RKE2Token: "join-token", ApplicationCredentialID: "ac-1", ApplicationCredentialSecret: "app-secret",
			Initialize: true, RKE2AgentType: "server", ServerAddress: "hash.vke.example.com", KubeVersion: "v1.30.4+rke2r1",
			ClusterName: "demo", ClusterUUID: "cid-1", ProjectUUID: "proj-1", CloudAuthURL: "https://identity.example.com/v3/",
			ClusterAutoscalerVersion: "3.0.0", CloudProviderVkeVersion: "1.36.0", ClusterAgentVersion: "0.9.0",
			LoadBalancerFloatingNetworkID: "pubnet-1",
		}, nil)

	resp, body := bootstrapRequest(t, clusterService, "  one-time ")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.JSONEq(t, `{"data":{
		"rke2Token":"join-token","applicationCredentialId":"ac-1","applicationCredentialSecret":"app-secret",
		"initialize":true,"rke2AgentType":"server","serverAddress":"hash.vke.example.com","kubeVersion":"v1.30.4+rke2r1",
		"clusterName":"demo","clusterUuid":"cid-1","projectUuid":"proj-1","cloudAuthUrl":"https://identity.example.com/v3/",
		"clusterAutoscalerVersion":"3.0.0","cloudProviderVkeVersion":"1.36.0","clusterAgentVersion":"0.9.0",
		"loadBalancerFloatingNetworkId":"pubnet-1"}}`, body)
}

// A joining node's response has no credential fields and nothing that says which cluster it is in.
func TestNodeBootstrap_JoiningNodeIsToldHowToJoinAndNothingElse(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "one-time").
		Return(resource.NodeBootstrapResponse{
			RKE2Token: "join-token", RKE2AgentType: "agent", ServerAddress: "hash.vke.example.com", KubeVersion: "v1.30.4+rke2r1",
			NodeLabels: "nodegroup-name=workers", NodeTaints: "dedicated=gpu:NoSchedule",
		}, nil)

	resp, body := bootstrapRequest(t, clusterService, "one-time")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.JSONEq(t, `{"data":{
		"rke2Token":"join-token","initialize":false,"rke2AgentType":"agent","serverAddress":"hash.vke.example.com",
		"kubeVersion":"v1.30.4+rke2r1","nodeLabels":"nodegroup-name=workers","nodeTaints":"dedicated=gpu:NoSchedule"}}`, body)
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
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))

	req := httptest.NewRequest(http.MethodPost, bootstrapPath, nil)
	req.Header.Set("X-Auth-Token", "keystone-token")
	resp, err := bootstrapApp(t, clusterService).Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// The route that named the cluster in its path is gone with the cluster UUID in user data: a token sent
// there reaches nothing that could redeem it.
func TestNodeBootstrap_ThePathThatNamedTheClusterIsGone(t *testing.T) {
	// no RedeemNodeBootstrapToken expectation
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster/cid-1/bootstrap", nil)
	req.Header.Set("X-Bootstrap-Token", "one-time")
	resp, err := bootstrapApp(t, clusterService).Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.NotEqual(t, http.StatusOK, resp.StatusCode)
	assert.NotContains(t, string(body), "rke2Token")
}

// A rejected token is told nothing: not why, and not which cluster it was sent for.
func TestNodeBootstrap_RejectedTokenIsUnauthorized(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "used").
		Return(resource.NodeBootstrapResponse{}, service.ErrNodeBootstrapRejected)

	resp, body := bootstrapRequest(t, clusterService, "used")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.NotContains(t, body, "rke2Token")
	assert.NotContains(t, body, "serverAddress")
}

// 5xx tells vke-agent the token was not consumed and the request can be repeated.
func TestNodeBootstrap_InternalFailureIsRetryable(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().RedeemNodeBootstrapToken(gomock.Any(), "one-time").
		Return(resource.NodeBootstrapResponse{}, errors.New("database unavailable: dial tcp 10.0.0.5:3306"))

	resp, body := bootstrapRequest(t, clusterService, "one-time")
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.NotContains(t, body, "10.0.0.5", "internal error details stay out of the response")
	assert.NotContains(t, body, "rke2Token")
}
