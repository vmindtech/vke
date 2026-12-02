package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/datatypes"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
)

func updateRequest() request.UpdateClusterRequest {
	return request.UpdateClusterRequest{
		ClusterName:                  "renamed",
		ClusterVersion:               "v1.29.0",
		ClusterStatus:                UpdatingClusterStatus,
		ClusterAPIAccess:             "private",
		ClusterCertificateExpireDate: time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestUpdateCluster_HappyPathOverwritesFields(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	existing := readTestCluster() // ClusterAPIAccess private -> no API access transition
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(existing, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

	var persisted *model.Cluster
	m.clusters.EXPECT().UpdateCluster(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, c *model.Cluster) error {
			persisted = c
			return nil
		})

	got, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", updateRequest())
	require.NoError(t, err)
	assert.Equal(t, "cid-1", got.ClusterUUID)

	require.NotNil(t, persisted)
	assert.Equal(t, "renamed", persisted.ClusterName)
	assert.Equal(t, "v1.29.0", persisted.ClusterVersion)
	assert.Equal(t, UpdatingClusterStatus, persisted.ClusterStatus)
}

// The status column drives the create and delete flows, so a client cannot write whatever it likes
// there. The mocks are strict: with no UpdateCluster expectation, a write to the database fails the test.
func TestUpdateCluster_RejectsStatusAClientCannotSet(t *testing.T) {
	for _, status := range []string{
		"Zombie",
		DeletedClusterStatus,  // would hide a running cluster from its project
		DeletingClusterStatus, // belongs to the delete flow
		"active",              // statuses are matched exactly
		"Active ",
		"A status far longer than the ten characters the column holds",
	} {
		t.Run(status, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
			m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

			req := updateRequest()
			req.ClusterStatus = status
			req.ClusterAPIAccess = "public" // must not start a floating IP or DNS change either
			_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", req)
			require.ErrorIs(t, err, ErrClusterStatusNotAllowed)
		})
	}
}

func TestUpdateCluster_AcceptsTheStatusesAClientMaySet(t *testing.T) {
	for _, status := range []string{ActiveClusterStatus, CreatingClusterStatus, UpdatingClusterStatus, ErrorClusterStatus} {
		t.Run(status, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
			m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
			m.clusters.EXPECT().UpdateCluster(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, c *model.Cluster) error {
					assert.Equal(t, status, c.ClusterStatus)
					return nil
				})

			req := updateRequest()
			req.ClusterStatus = status
			_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", req)
			require.NoError(t, err)
		})
	}
}

// An update that names no status must not write one: the repository skips empty fields, so the status
// stays whatever the create or delete flow last set, even if that changed after the cluster was read.
func TestUpdateCluster_EmptyStatusIsNotWritten(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.clusters.EXPECT().UpdateCluster(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, c *model.Cluster) error {
			assert.Empty(t, c.ClusterStatus)
			return nil
		})

	req := updateRequest()
	req.ClusterStatus = ""
	_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", req)
	require.NoError(t, err)
}

// A cluster the delete flow owns takes no updates: not a status that would bring it back, and not an
// API access change that would allocate a floating IP after the delete flow released the old one.
func TestUpdateCluster_RejectsAClusterThatIsBeingDeleted(t *testing.T) {
	for _, current := range []string{DeletingClusterStatus, DeletedClusterStatus} {
		for _, requested := range []string{"", ActiveClusterStatus, current} {
			t.Run(current+"/"+requested, func(t *testing.T) {
				svc, m := newClusterServiceForTest(t)
				cluster := readTestCluster()
				cluster.ClusterStatus = current
				m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
				m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

				req := updateRequest()
				req.ClusterStatus = requested
				req.ClusterAPIAccess = "public"
				_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", req)
				require.ErrorIs(t, err, ErrClusterNotUpdatable)
			})
		}
	}
}

func TestCheckClientClusterStatusChange_KeepsLongClientValuesOutOfTheError(t *testing.T) {
	err := checkClientClusterStatusChange(ActiveClusterStatus, strings.Repeat("x", 5000))
	require.ErrorIs(t, err, ErrClusterStatusNotAllowed)
	assert.Less(t, len(err.Error()), 120)
}

func TestUpdateCluster_NotFound(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)

	_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", updateRequest())
	require.ErrorContains(t, err, "failed to get cluster")
}

func TestUpdateCluster_AuthFailure(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	boom := errors.New("keystone 401")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(boom)

	_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", updateRequest())
	require.ErrorIs(t, err, boom)
}

func TestGetClusterDetails_SplitsMasterAndWorkers(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	cluster := readTestCluster()
	cluster.ClusterSubnets = datatypes.JSON(`["sub-1","sub-2"]`)
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.nodeGroups.EXPECT().GetNodeGroupsByClusterUUID(gomock.Any(), "cid-1").Return([]resource.NodeGroup{
		{NodeGroupsType: NodeGroupMasterType, NodeGroupName: "demo-master"},
		{NodeGroupsType: NodeGroupWorkerType, NodeGroupName: "demo-wg-1"},
		{NodeGroupsType: NodeGroupWorkerType, NodeGroupName: "demo-wg-2"},
	}, nil)

	got, err := svc.GetClusterDetails(context.Background(), "tok", "cid-1")
	require.NoError(t, err)
	assert.Equal(t, []string{"sub-1", "sub-2"}, got.ClusterSubnets)
	assert.Equal(t, "demo-master", got.ClusterMasterServerGroup.NodeGroupName)
	require.Len(t, got.ClusterWorkerServerGroups, 2)
}

// The details tell a caller whether the cluster's kubeconfig is encrypted to a key of theirs, and to
// which one. Without a key the field is empty: that kubeconfig is readable by VKE.
func TestGetClusterDetails_ReportsTheKubeconfigPublicKey(t *testing.T) {
	const key = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
	for name, stored := range map[string]string{"with a key": key, "without a key": ""} {
		t.Run(name, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)

			cluster := readTestCluster()
			cluster.ClusterSubnets = datatypes.JSON(`["sub-1"]`)
			cluster.KubeconfigPublicKey = stored
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
			m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
			m.nodeGroups.EXPECT().GetNodeGroupsByClusterUUID(gomock.Any(), "cid-1").Return(nil, nil)

			got, err := svc.GetClusterDetails(context.Background(), "tok", "cid-1")
			require.NoError(t, err)
			assert.Equal(t, stored, got.KubeconfigPublicKey)
		})
	}
}

func TestGetClusterDetails_NotFoundIsAnError(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)

	got, err := svc.GetClusterDetails(context.Background(), "tok", "cid-1")
	require.ErrorContains(t, err, "failed to get cluster")
	assert.Equal(t, resource.GetClusterDetailsResponse{}, got)
}

func TestGetClusterDetails_BadSubnetsJSON(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	cluster := readTestCluster()
	cluster.ClusterSubnets = datatypes.JSON(`{not-an-array`)
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

	_, err := svc.GetClusterDetails(context.Background(), "tok", "cid-1")
	require.Error(t, err)
}

func TestGetClustersByProjectId_Success(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClustersByProjectId(gomock.Any(), "proj-1").
		Return([]model.Cluster{*readTestCluster()}, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

	got, err := svc.GetClustersByProjectId(context.Background(), "tok", "proj-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "cid-1", got[0].ClusterID)
	assert.Equal(t, "demo", got[0].ClusterName)
}

func TestGetClustersByProjectId_RepositoryError(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	boom := errors.New("db down")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.clusters.EXPECT().GetClustersByProjectId(gomock.Any(), "proj-1").Return(nil, boom)

	_, err := svc.GetClustersByProjectId(context.Background(), "tok", "proj-1")
	require.ErrorIs(t, err, boom)
}

func TestGetClustersByProjectId_NilResultIsEmptyForAnAuthorizedCaller(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	// Only for a member: this path used to return before the token was checked at all.
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.clusters.EXPECT().GetClustersByProjectId(gomock.Any(), "proj-1").Return(nil, nil)

	got, err := svc.GetClustersByProjectId(context.Background(), "tok", "proj-1")
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The token is checked before the project's clusters are read, on every path: a rejected caller learns
// nothing about the project, whether it has clusters, none, or does not exist.
func TestGetClustersByProjectId_AuthFailure(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	boom := errors.New("keystone 401")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(boom)
	// no GetClustersByProjectId expectation: the repository is not reached

	got, err := svc.GetClustersByProjectId(context.Background(), "tok", "proj-1")
	require.ErrorIs(t, err, boom)
	assert.Empty(t, got)
}
