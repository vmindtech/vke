package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
)

func requestCreateKubeconfig(clusterID string) request.CreateKubeconfigRequest {
	return request.CreateKubeconfigRequest{ClusterID: clusterID, KubeConfig: "a2NmZw=="}
}

func readTestCluster() *model.Cluster {
	return &model.Cluster{
		ClusterUUID:                  "cid-1",
		ClusterName:                  "demo",
		ClusterProjectUUID:           "proj-1",
		ClusterVersion:               "v1.28.3",
		ClusterAPIAccess:             "private",
		ClusterStatus:                ActiveClusterStatus,
		ClusterSharedSecurityGroup:   "sg-shared",
		ClusterCertificateExpireDate: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestGetCluster_Success(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

	got, err := svc.GetCluster(context.Background(), "tok", "cid-1")
	require.NoError(t, err)
	assert.Equal(t, resource.GetClusterResponse{
		ClusterName:                  "demo",
		ClusterID:                    "cid-1",
		ProjectID:                    "proj-1",
		KubernetesVersion:            "v1.28.3",
		ClusterAPIAccess:             "private",
		ClusterStatus:                ActiveClusterStatus,
		ClusterSharedSecurityGroup:   "sg-shared",
		ClusterCertificateExpireDate: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
	}, got)
}

func TestGetCluster_RepositoryError(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	boom := errors.New("db down")
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, boom)

	_, err := svc.GetCluster(context.Background(), "tok", "cid-1")
	require.ErrorIs(t, err, boom)
}

// A missing cluster is an error, never an empty cluster returned without authorization.
func TestGetCluster_NotFoundIsAnError(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)

	got, err := svc.GetCluster(context.Background(), "tok", "cid-1")
	require.ErrorContains(t, err, "failed to get cluster")
	assert.Equal(t, resource.GetClusterResponse{}, got)
}

func TestGetCluster_AuthFailure(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	boom := errors.New("keystone 401")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(boom)

	_, err := svc.GetCluster(context.Background(), "tok", "cid-1")
	require.ErrorIs(t, err, boom)
}

func TestGetKubeConfig_Success(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").
		Return(&model.Kubeconfigs{ClusterUUID: "cid-1", KubeConfig: "a2NmZw=="}, nil)

	got, err := svc.GetKubeConfig(context.Background(), "tok", "cid-1")
	require.NoError(t, err)
	assert.Equal(t, "cid-1", got.ClusterUUID)
	assert.Equal(t, "a2NmZw==", got.KubeConfig)
}

// The handler serves whatever a nil error comes with as a file, so a missing cluster, and a cluster
// without a project, have to be errors: both are decided before the caller is authorized.
func TestGetKubeConfig_NotFoundIsAnError(t *testing.T) {
	for _, missing := range []string{"cluster", "project"} {
		t.Run(missing, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)

			var cluster *model.Cluster
			if missing == "project" {
				cluster = readTestCluster()
				cluster.ClusterProjectUUID = ""
			}
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)

			got, err := svc.GetKubeConfig(context.Background(), "tok", "cid-1")
			require.ErrorContains(t, err, "failed to get cluster")
			assert.Equal(t, resource.GetKubeConfigResponse{}, got)
		})
	}
}

func TestGetKubeConfig_KubeconfigLookupError(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	boom := errors.New("record not found")
	m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").Return(nil, boom)

	_, err := svc.GetKubeConfig(context.Background(), "tok", "cid-1")
	require.ErrorIs(t, err, boom)
}

func TestGetClusterErrors_Success(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	created := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil).Times(2)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.errs.EXPECT().GetErrorsByClusterUUID(gomock.Any(), "cid-1").Return([]model.Error{
		{ClusterUUID: "cid-1", ErrorMessage: "floating ip 409", CreatedAt: created},
	}, nil)

	got, err := svc.GetClusterErrors(context.Background(), "tok", "cid-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "floating ip 409", got[0].ErrorMessage)
	assert.Equal(t, created, got[0].CreatedAt)
}

func TestGetClusterErrors_AuthFailure(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	boom := errors.New("keystone 401")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(boom)

	_, err := svc.GetClusterErrors(context.Background(), "tok", "cid-1")
	require.ErrorIs(t, err, boom)
}

// waitForNoClusterErrorLogged gives logClusterError, which writes from a goroutine, time to run. The
// mocks are strict: without a CreateError expectation a write to the errors table fails the test, and
// waiting makes that failure land in the test that caused it instead of after it has returned.
func waitForNoClusterErrorLogged() {
	time.Sleep(50 * time.Millisecond)
}

// A request without a cluster ID needs no token at all, so its failure is not recorded in the errors table.
func TestCreateKubeConfig_EmptyClusterIDIsNotRecorded(t *testing.T) {
	svc, _ := newClusterServiceForTest(t)

	_, err := svc.CreateKubeConfig(context.Background(), "tok", requestCreateKubeconfig(""))
	require.ErrorContains(t, err, "failed to get cluster")
	waitForNoClusterErrorLogged()
}

// A caller who is not authorized for the cluster's project cannot put an entry into its error list.
func TestCreateKubeConfig_AuthFailureIsNotRecorded(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(pushTestCluster(), nil)
	boom := errors.New("keystone 401")
	m.identity.EXPECT().CheckClusterCredentialToken(gomock.Any(), "tok", "proj-1", pushCredential).Return(boom)

	_, err := svc.CreateKubeConfig(context.Background(), "tok", requestCreateKubeconfig("cid-1"))
	require.ErrorIs(t, err, boom)
	waitForNoClusterErrorLogged()
}
