package handler

import (
	"encoding/json"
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

	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	repomocks "github.com/vmindtech/vke/internal/repository/mocks"
	"github.com/vmindtech/vke/internal/service"
	"github.com/vmindtech/vke/internal/service/mocks"
)

func tokenError(reason error) error {
	return fmt.Errorf("%w: %w: test", service.ErrAuthTokenRejected, reason)
}

func errorCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(data, &body), string(data))
	// Keystone's reason and the token never reach the client.
	assert.NotContains(t, string(data), "test")
	return body.Error.Code
}

// A rejected token decides the status, whatever the handler answers to other failures: not 404 (clients such
// as the Terraform provider read that as "resource is gone"), not 422, and never 200.
func TestFailure_RejectedTokenDecidesStatus(t *testing.T) {
	for _, tt := range []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"token not accepted by keystone", tokenError(service.ErrAuthTokenNotAccepted), http.StatusUnauthorized, "401"},
		{"token scoped to another project", tokenError(service.ErrAuthTokenProjectMismatch), http.StatusForbidden, "403"},
		{"user is not a project member", tokenError(service.ErrAuthTokenNotProjectMember), http.StatusForbidden, "403"},
		{"member who is not the cluster's own credential", tokenError(service.ErrAuthTokenNotClusterCredential), http.StatusForbidden, "403"},
		{"wrapped by a caller", fmt.Errorf("list clusters: %w", tokenError(service.ErrAuthTokenNotProjectMember)), http.StatusForbidden, "403"},
		{"any other failure keeps the handler status", errors.New("record not found"), http.StatusNotFound, "500"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error {
				return failure(c, tt.err, fiber.StatusNotFound, "msg", "cid-1", "ng-1", "p1")
			})
			resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, tt.wantStatus, resp.StatusCode)
			assert.Equal(t, tt.wantCode, errorCode(t, resp))
		})
	}
}

// These handlers used to drop the service error and answer 200 with an empty body, so a caller whose token
// was rejected (and the autoscaler or Terraform provider acting for it) was told the change had been made.
func TestHandlers_ServiceErrorIsNotReportedAsSuccess(t *testing.T) {
	notMember := tokenError(service.ErrAuthTokenNotProjectMember)
	const nodeGroupPath = "/api/v1/cluster/cid-1/nodegroups"

	for _, tt := range []struct {
		name   string
		method string
		path   string
		route  string
		body   string
		expect func(cluster *mocks.MockIClusterService, nodeGroups *mocks.MockINodeGroupsService, err error)
		pick   func(h IAppHandler) fiber.Handler
	}{
		{
			name: "update node group", method: http.MethodPut, path: nodeGroupPath + "/ng-1", route: "/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id",
			body: `{"minNodes":1,"maxNodes":2}`,
			expect: func(_ *mocks.MockIClusterService, ng *mocks.MockINodeGroupsService, err error) {
				ng.EXPECT().UpdateNodeGroups(gomock.Any(), "tok", "cid-1", "ng-1", gomock.Any()).Return(resource.UpdateNodeGroupResponse{}, err)
			},
			pick: func(h IAppHandler) fiber.Handler { return h.UpdateNodeGroups },
		},
		{
			name: "delete node", method: http.MethodDelete, path: nodeGroupPath + "/ng-1/nodes/srv-1", route: "/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id/nodes/:id",
			expect: func(_ *mocks.MockIClusterService, ng *mocks.MockINodeGroupsService, err error) {
				ng.EXPECT().DeleteNode(gomock.Any(), "tok", "cid-1", "ng-1", "srv-1").Return(resource.DeleteNodeResponse{}, err)
			},
			pick: func(h IAppHandler) fiber.Handler { return h.DeleteNode },
		},
		{
			name: "create node group", method: http.MethodPost, path: nodeGroupPath, route: "/api/v1/cluster/:cluster_id/nodegroups",
			body: `{"nodeGroupName":"pool"}`,
			expect: func(_ *mocks.MockIClusterService, ng *mocks.MockINodeGroupsService, err error) {
				ng.EXPECT().CreateNodeGroup(gomock.Any(), "tok", "cid-1", gomock.Any()).Return(resource.CreateNodeGroupResponse{}, err)
			},
			pick: func(h IAppHandler) fiber.Handler { return h.CreateNodeGroup },
		},
		{
			name: "update kubeconfig", method: http.MethodPut, path: "/api/v1/kubeconfig/cid-1", route: "/api/v1/kubeconfig/:cluster_id",
			body: `{"kubeconfig":"a3ViZQ=="}`,
			expect: func(cluster *mocks.MockIClusterService, _ *mocks.MockINodeGroupsService, err error) {
				cluster.EXPECT().UpdateKubeConfig(gomock.Any(), "tok", "cid-1", gomock.Any()).Return(resource.UpdateKubeconfigResponse{}, err)
			},
			pick: func(h IAppHandler) fiber.Handler { return h.UpdateKubeconfig },
		},
		{
			name: "cluster errors", method: http.MethodGet, path: "/api/v1/cluster/cid-1/errors", route: "/api/v1/cluster/:cluster_id/errors",
			expect: func(cluster *mocks.MockIClusterService, _ *mocks.MockINodeGroupsService, err error) {
				cluster.EXPECT().GetClusterErrors(gomock.Any(), "tok", "cid-1").Return(nil, err)
			},
			pick: func(h IAppHandler) fiber.Handler { return h.GetClusterErrors },
		},
	} {
		for _, failureCase := range []struct {
			name       string
			err        error
			wantStatus int
		}{
			{"rejected token", notMember, http.StatusForbidden},
			{"other failure", errors.New("boom"), http.StatusUnprocessableEntity},
		} {
			t.Run(tt.name+"/"+failureCase.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				appService := mocks.NewMockIAppService(ctrl)
				clusterService := mocks.NewMockIClusterService(ctrl)
				nodeGroupsService := mocks.NewMockINodeGroupsService(ctrl)
				appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
				appService.EXPECT().NodeGroups().Return(nodeGroupsService).AnyTimes()
				tt.expect(clusterService, nodeGroupsService, failureCase.err)

				app := fiber.New()
				app.Add(tt.method, tt.route, tt.pick(NewAppHandler(appService)))
				req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Auth-Token", "tok")
				resp, err := app.Test(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				assert.Equal(t, failureCase.wantStatus, resp.StatusCode)
			})
		}
	}
}

// The node list is authorized for the cluster in the URL (it used to look only at the node group ID).
func TestGetNodes_AuthorizesClusterFromURL(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	nodeGroupsService := mocks.NewMockINodeGroupsService(ctrl)
	appService.EXPECT().NodeGroups().Return(nodeGroupsService).AnyTimes()
	// no Compute() expectation: the handler may not reach the instances any other way
	nodeGroupsService.EXPECT().GetNodes(gomock.Any(), "tok", "cid-1", "ng-1").Return(nil, service.ErrNodeGroupNotFound)

	app := fiber.New()
	app.Get("/api/v1/cluster/:cluster_id/nodegroups/:nodegroup_id/nodes", NewAppHandler(appService).GetNodes)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cluster/cid-1/nodegroups/ng-1/nodes", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
}

func newCreateClusterRequest(idempotencyKey string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster", strings.NewReader(`{"clusterName":"demo","projectId":"p1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Auth-Token", "tok")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	return req
}

// Nothing is read or written for a project the caller is not a member of: the idempotency lookup can retire
// a job's key and the name check tells whether a cluster name exists there.
func TestCreateCluster_AuthorizesProjectBeforeTouchingJobs(t *testing.T) {
	for _, tt := range []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"token not accepted", tokenError(service.ErrAuthTokenNotAccepted), http.StatusUnauthorized},
		{"not a project member", tokenError(service.ErrAuthTokenNotProjectMember), http.StatusForbidden},
		{"identity service unavailable", errors.New("503"), http.StatusUnprocessableEntity},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			appService := mocks.NewMockIAppService(ctrl)
			clusterService := mocks.NewMockIClusterService(ctrl)
			appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
			clusterService.EXPECT().AuthorizeProject(gomock.Any(), "tok", "p1").Return(tt.err)
			// no Repository() / InitCreateCluster expectation: no job or cluster row may be touched

			app := fiber.New()
			app.Post("/api/v1/cluster", NewAppHandler(appService).CreateCluster)
			resp, err := app.Test(newCreateClusterRequest("some-key"))
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, tt.wantStatus, resp.StatusCode)
		})
	}
}

// idempotency_key is unique across projects, so a key match alone proves nothing: a create must not retire
// or continue the job of a project the caller was not authorized for, even when that job looks abandoned.
func TestCreateCluster_RejectsIdempotencyKeyOfAnotherProject(t *testing.T) {
	for _, owner := range []string{"p2", ""} {
		t.Run("owner="+owner, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			appService := mocks.NewMockIAppService(ctrl)
			clusterService := mocks.NewMockIClusterService(ctrl)
			repo := repomocks.NewMockIRepository(ctrl)
			jobs := repomocks.NewMockIJobsRepository(ctrl)
			appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
			appService.EXPECT().Repository().Return(repo).AnyTimes()
			repo.EXPECT().Jobs().Return(jobs).AnyTimes()

			clusterService.EXPECT().AuthorizeProject(gomock.Any(), "tok", "p1").Return(nil)
			jobs.EXPECT().GetJobByIdempotencyKey(gomock.Any(), "shared-key").Return(&model.Job{
				JobUUID: "foreign-job", JobType: "CLUSTER_CREATE", ClusterUUID: "cid-2", ProjectUUID: owner,
			}, nil)
			// no Cluster repository, RetireIdempotencyKey, CreateJob or InitCreateCluster expectation

			app := fiber.New()
			app.Post("/api/v1/cluster", NewAppHandler(appService).CreateCluster)
			resp, err := app.Test(newCreateClusterRequest("shared-key"))
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
		})
	}
}

func TestDestroyCluster_NonMemberCreatesNoJob(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	clusterService.EXPECT().GetCluster(gomock.Any(), "tok", "cid-1").
		Return(resource.GetClusterResponse{}, tokenError(service.ErrAuthTokenNotProjectMember))
	// no Repository() expectation: no job may be created or published

	app := fiber.New()
	app.Delete("/api/v1/cluster/:cluster_id", NewAppHandler(appService).DestroyCluster)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/cluster/cid-1", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
}

// The list endpoint answers 404 to its own failures; a rejected token must not look like an empty project.
func TestGetClustersByProjectId_NonMemberIsForbiddenNotNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	clusterService.EXPECT().GetClustersByProjectId(gomock.Any(), "tok", "p1").
		Return(nil, tokenError(service.ErrAuthTokenProjectMismatch))

	app := fiber.New()
	app.Get("/api/v1/cluster/project/:project_id", NewAppHandler(appService).GetClustersByProjectId)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cluster/project/p1", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
}
