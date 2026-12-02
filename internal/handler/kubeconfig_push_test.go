package handler

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/service"
	"github.com/vmindtech/vke/internal/service/mocks"
	"github.com/vmindtech/vke/pkg/utils"
)

// putKubeconfig sends what vke-cluster-agent sends after a certificate renewal.
func putKubeconfig(t *testing.T, clusterService *mocks.MockIClusterService, token string) (*http.Response, string) {
	t.Helper()
	appService := mocks.NewMockIAppService(gomock.NewController(t))
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()

	app := fiber.New()
	app.Put("/api/v1/kubeconfig/:cluster_id", NewAppHandler(appService).UpdateKubeconfig)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/kubeconfig/cid-1", strings.NewReader(`{"kubeconfig":"a2NmZw=="}`))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Auth-Token", token)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

func TestUpdateKubeconfig_Stored(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().UpdateKubeConfig(gomock.Any(), "tok", "cid-1", request.UpdateKubeconfigRequest{KubeConfig: "a2NmZw=="}).
		Return(resource.UpdateKubeconfigResponse{ClusterUUID: "cid-1"}, nil)

	resp, body := putKubeconfig(t, clusterService, "tok")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.JSONEq(t, `{"data":{"cluster_uuid":"cid-1"}}`, body)
}

// A push that stored nothing must not look like one that did: the pusher would move on and the cluster
// would be left without a downloadable kubeconfig.
func TestUpdateKubeconfig_FailureIsNotReportedAsSuccess(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		wantStatus int
	}{
		"stored public key is unusable":      {service.ErrInvalidKubeconfigPublicKey, http.StatusUnprocessableEntity},
		"kubeconfig VKE does not store":      {fmt.Errorf("%w: not a kubeconfig, or it holds fields VKE does not store", service.ErrKubeconfigRejected), http.StatusUnprocessableEntity},
		"database write failed":              {errors.New("Error 1040: too many connections to 10.0.0.5:3306"), http.StatusUnprocessableEntity},
		"token keystone does not accept":     {fmt.Errorf("%w: %w: status code: 401", service.ErrAuthTokenRejected, service.ErrAuthTokenNotAccepted), http.StatusUnauthorized},
		"token scoped to another project":    {fmt.Errorf("%w: %w: token scope does not match the project", service.ErrAuthTokenRejected, service.ErrAuthTokenProjectMismatch), http.StatusForbidden},
		"credential without the member role": {fmt.Errorf("%w: %w: token scope does not match the project", service.ErrAuthTokenRejected, service.ErrAuthTokenNotProjectMember), http.StatusForbidden},
		"member who is not the cluster":      {fmt.Errorf("%w: %w: not issued from the cluster's application credential", service.ErrAuthTokenRejected, service.ErrAuthTokenNotClusterCredential), http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
			clusterService.EXPECT().UpdateKubeConfig(gomock.Any(), "tok", "cid-1", gomock.Any()).
				Return(resource.UpdateKubeconfigResponse{}, tc.err)

			resp, body := putKubeconfig(t, clusterService, "tok")
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			assert.Contains(t, body, `"error"`)
			assert.NotContains(t, body, `"data"`)
			assert.Contains(t, body, `"cluster_uuid":"cid-1"`)
			assert.NotContains(t, body, "10.0.0.5", "internal error details stay out of the response")
			assert.NotContains(t, body, "token scope does not match")
			assert.NotContains(t, body, "fields VKE does not store", "the reason is in the cluster's error list, not in the answer")
		})
	}
}

// A project member is told what is wrong with the request, not that the token is bad: it is a good token,
// and only the cluster's own credential may store the cluster's kubeconfig.
func TestUpdateKubeconfig_MemberTokenIsToldItIsNotTheClusters(t *testing.T) {
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	clusterService.EXPECT().UpdateKubeConfig(gomock.Any(), "tok", "cid-1", gomock.Any()).Return(resource.UpdateKubeconfigResponse{},
		fmt.Errorf("%w: %w: token was not issued from the cluster's application credential", service.ErrAuthTokenRejected, service.ErrAuthTokenNotClusterCredential))

	resp, body := putKubeconfig(t, clusterService, "tok")
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Contains(t, body, `"code":"403"`)
	assert.Contains(t, body, utils.ClusterCredentialRequiredMsg)
	assert.NotContains(t, body, utils.ForbiddenMsg)
	assert.NotContains(t, body, "application credential", "which credential it would take is not spelled out to the caller")
}

func TestUpdateKubeconfig_MissingTokenIsUnauthorized(t *testing.T) {
	// no UpdateKubeConfig expectation
	clusterService := mocks.NewMockIClusterService(gomock.NewController(t))
	resp, _ := putKubeconfig(t, clusterService, "")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}
