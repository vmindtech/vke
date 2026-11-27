package handler

import (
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
	"github.com/vmindtech/vke/internal/testutil"
)

// A create request must not be able to retire (or republish) a delete job through a client-supplied key.
func TestCreateCluster_RejectsIdempotencyKeyHeldByAnotherJobType(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	repo := repomocks.NewMockIRepository(ctrl)
	jobs := repomocks.NewMockIJobsRepository(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	appService.EXPECT().Repository().Return(repo).AnyTimes()
	repo.EXPECT().Jobs().Return(jobs).AnyTimes()

	clusterService.EXPECT().AuthorizeProject(gomock.Any(), "tok", "p1").Return(nil)
	jobs.EXPECT().GetJobByIdempotencyKey(gomock.Any(), "delete_cluster:cid-1").Return(&model.Job{
		JobUUID: "delete-job", JobType: "CLUSTER_DELETE", ClusterUUID: "cid-1", ProjectUUID: "p1",
	}, nil)
	// no RetireIdempotencyKey / CreateJob / InitCreateCluster expectation: nothing may be touched

	app := fiber.New()
	app.Post("/api/v1/cluster", NewAppHandler(appService).CreateCluster)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster", strings.NewReader(`{"cluster_name":"demo","project_id":"p1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Auth-Token", "tok")
	req.Header.Set("Idempotency-Key", "delete_cluster:cid-1")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
}

// The delete job must be keyed on the cluster ID stored in the DB, not on the (possibly differently cased) URL value.
func TestDestroyCluster_UsesStoredClusterIDAndProject(t *testing.T) {
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": "handler-test-key"})
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	repo := repomocks.NewMockIRepository(ctrl)
	jobs := repomocks.NewMockIJobsRepository(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	appService.EXPECT().Repository().Return(repo).AnyTimes()
	repo.EXPECT().Jobs().Return(jobs).AnyTimes()

	clusterService.EXPECT().GetCluster(gomock.Any(), "tok", "CID-1").
		Return(resource.GetClusterResponse{ClusterID: "cid-1", ProjectID: "p1"}, nil)
	// the worker's credential is minted from this request, for the stored cluster ID
	clusterService.EXPECT().IssueDeleteCredential(gomock.Any(), "tok", "cid-1").Return(nil)
	jobs.EXPECT().CreateJob(gomock.Any(), gomock.Any()).DoAndReturn(func(_ any, job *model.Job) error {
		assert.Equal(t, "cid-1", job.ClusterUUID)
		assert.Equal(t, "delete_cluster:cid-1:client-key", job.IdempotencyKey)
		assert.Equal(t, "p1", job.ProjectUUID)
		assert.JSONEq(t, `{"cluster_id":"cid-1"}`, string(job.Payload), "the job must not carry the caller's token in any form")
		return nil
	})
	// no RevokeClusterCredentials expectation: the cluster keeps its credentials until the delete is queued

	app := fiber.New()
	app.Delete("/api/v1/cluster/:cluster_id", NewAppHandler(appService).DestroyCluster)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/cluster/CID-1", nil)
	req.Header.Set("X-Auth-Token", "tok")
	req.Header.Set("Idempotency-Key", "client-key")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	// RabbitMQ is not configured in this test, so publishing is where the handler stops.
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
}

func TestDestroyCluster_UnauthorizedCallerCreatesNoJob(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	clusterService.EXPECT().GetCluster(gomock.Any(), "other-tok", "cid-1").
		Return(resource.GetClusterResponse{}, assert.AnError)
	// no Repository() expectation: no job may be created or published

	app := fiber.New()
	app.Delete("/api/v1/cluster/:cluster_id", NewAppHandler(appService).DestroyCluster)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/cluster/cid-1", nil)
	req.Header.Set("X-Auth-Token", "other-tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// Without a delete credential the worker could never act, so no job may be created.
func TestDestroyCluster_CredentialIssueFailureCreatesNoJob(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	clusterService.EXPECT().GetCluster(gomock.Any(), "tok", "cid-1").
		Return(resource.GetClusterResponse{ClusterID: "cid-1", ProjectID: "p1"}, nil)
	clusterService.EXPECT().IssueDeleteCredential(gomock.Any(), "tok", "cid-1").Return(assert.AnError)
	// no Repository() / RevokeClusterCredentials expectation: nothing may be queued or revoked

	app := fiber.New()
	app.Delete("/api/v1/cluster/:cluster_id", NewAppHandler(appService).DestroyCluster)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/cluster/cid-1", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
}

func TestGetKubeConfig_ServesFileWithNoStore(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	clusterService.EXPECT().GetKubeConfig(gomock.Any(), "tok", "cid-1").
		Return(resource.GetKubeConfigResponse{ClusterUUID: "cid-1", KubeConfig: "a2NmZw=="}, nil)

	app := fiber.New()
	app.Get("/api/v1/kubeconfig/:cluster_id", NewAppHandler(appService).GetKubeConfig)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/kubeconfig/cid-1", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Empty(t, resp.Header.Get("X-Kubeconfig-Encryption"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "kcfg", string(body))
}

// A kubeconfig encrypted to the cluster's public value is passed through untouched as an .age file.
func TestGetKubeConfig_ServesUserEncryptedFile(t *testing.T) {
	ctrl := gomock.NewController(t)
	appService := mocks.NewMockIAppService(ctrl)
	clusterService := mocks.NewMockIClusterService(ctrl)
	appService.EXPECT().Cluster().Return(clusterService).AnyTimes()
	armored := "-----BEGIN AGE ENCRYPTED FILE-----\nYWdlLWVuY3J5cHRpb24=\n-----END AGE ENCRYPTED FILE-----\n"
	clusterService.EXPECT().GetKubeConfig(gomock.Any(), "tok", "cid-1").
		Return(resource.GetKubeConfigResponse{ClusterUUID: "cid-1", KubeConfig: armored, Encryption: service.KubeconfigEncryptionAge}, nil)

	app := fiber.New()
	app.Get("/api/v1/kubeconfig/:cluster_id", NewAppHandler(appService).GetKubeConfig)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/kubeconfig/cid-1", nil)
	req.Header.Set("X-Auth-Token", "tok")
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "age", resp.Header.Get("X-Kubeconfig-Encryption"))
	assert.Equal(t, "attachment; filename=cid-1.age", resp.Header.Get("Content-Disposition"))
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, armored, string(body), "the handler must not try to decode or alter the encrypted file")
}
