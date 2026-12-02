package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/testutil"
)

// What a caller could put in the version to run a command on a node: vke-agent releases up to 1.4.1
// build the RKE2 installer's command line from it.
var hostileVersions = []string{
	"v1.37.1+rke2r1;id",
	"v1.37.1+rke2r1 INSTALL_RKE2_CHANNEL=x",
	"v1.37.1+rke2r1|sh",
	"v1.37.1+rke2r1&&id",
	"$(id)",
	"`id`",
	"v1.37.1\nid",
	"v1.37.1\tid",
	"v1.37.1'",
	"v1.37.1\"",
	"v1.37.1>/tmp/x",
	"v1.37.1\\",
	"-v1.37.1",
	"+v1",
	"v1.37.1/..",
	"v1.37.1=x",
	"v1.37.1 id",
	"vé1",
	strings.Repeat("1", maxKubernetesVersionLen+1),
}

func TestSafeKubernetesVersion(t *testing.T) {
	for _, v := range []string{
		"", // the installer picks its default
		"v1.37.1+rke2r1",
		"v1.29.2+rke2r1",
		"v1.30.0-rc1+rke2r1",
		"v1.28.3",
		"1.28.3",
		"v1.31.4+rke2r2_build1",
		strings.Repeat("1", maxKubernetesVersionLen),
	} {
		assert.Truef(t, safeKubernetesVersion(v), "%q should be accepted", v)
	}
	for _, v := range hostileVersions {
		assert.Falsef(t, safeKubernetesVersion(v), "%q should be refused", v)
	}
}

func TestSafeNodeValues(t *testing.T) {
	assert.True(t, safeNodeValues())
	assert.True(t, safeNodeValues("", "nodegroup-name=workers", "example.com/role=gpu", "dedicated=gpu:NoSchedule", "üñí=ok"))
	for _, v := range []string{
		"a=b\nserver: https://other.example:9345",
		"a=b\rtoken: x",
		"a=b\ttab",
		"a=b\x00",
		"a=b\u0085next",
		"a=b next",
		"a=b next",
		"a=b\x7f",
	} {
		assert.Falsef(t, safeNodeValues("fine=1", v), "%q should be refused", v)
	}
}

// A node's values are checked before its server exists, so they are refused even if they got into the
// database some other way (an older build, a direct write): no token is stored and no node is started.
// The same check runs again when the node asks for them; see TestRedeemNodeBootstrapToken_Rejected.
func TestIssueNodeBootstrapToken_RefusesValuesTheAgentCouldMisread(t *testing.T) {
	issue := func(version, labels, taints string) (string, error) {
		repo, _ := bootstrapRepo(t) // no PutBootstrapToken expectation: nothing is stored
		testutil.SetConfig(t, map[string]any{"VKE_API_ENDPOINT": "https://vke.example.com"})
		return issueNodeBootstrapToken(context.Background(), repo, "cid-1", nodeBootstrapRoleJoin, nodeBootstrapSpec{
			AgentType: WorkerServerType, KubeVersion: version, ServerAddress: "hash.vke.example.com", Labels: labels, Taints: taints,
		})
	}

	for _, version := range hostileVersions {
		got, err := issue(version, "nodegroup-name=workers", "")
		require.ErrorIsf(t, err, ErrInvalidKubernetesVersion, "version %q", version)
		assert.Empty(t, got)
	}

	got, err := issue("v1.37.1+rke2r1", "a=b\nserver: https://other.example:9345", "")
	require.ErrorIs(t, err, ErrInvalidNodeValue)
	assert.Empty(t, got)

	got, err = issue("v1.37.1+rke2r1", "a=b", "k=v:NoSchedule\ntoken: x")
	require.ErrorIs(t, err, ErrInvalidNodeValue)
	assert.Empty(t, got)
}

// Refused before the first Keystone credential is created for the cluster: the mocks are strict, so a
// credential, a staged secret or a cluster row would fail the test.
func TestInitCreateCluster_RefusesAVersionThatIsNotAVersion(t *testing.T) {
	for _, version := range hostileVersions {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
		m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
		m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil)

		req := initCreateRequest()
		req.KubernetesVersion = version
		err := svc.InitCreateCluster(context.Background(), "tok", req, "cid-1")
		require.ErrorIsf(t, err, ErrInvalidKubernetesVersion, "version %q", version)
	}
}

// The stored version goes to every node added later, also by the autoscaler, so an update cannot plant
// one. Nothing is written and no floating IP or DNS change is started.
func TestUpdateCluster_RefusesAVersionThatIsNotAVersion(t *testing.T) {
	for _, version := range hostileVersions {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
		m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)

		req := updateRequest()
		req.ClusterVersion = version
		req.ClusterAPIAccess = "public"
		_, err := svc.UpdateCluster(context.Background(), "tok", "cid-1", req)
		require.ErrorIsf(t, err, ErrInvalidKubernetesVersion, "version %q", version)
	}
}

// Refused before a server group, a security group or a server is created for the node group.
func TestCreateNodeGroup_RefusesLabelsAndTaintsWithLineBreaks(t *testing.T) {
	for name, req := range map[string]request.CreateNodeGroupRequest{
		"label": {NodeGroupName: "workers", NodeGroupLabels: []string{"a=b\nserver: https://other.example:9345"}},
		"taint": {NodeGroupName: "workers", NodeGroupTaints: []string{"k=v:NoSchedule\ntoken: x"}},
	} {
		t.Run(name, func(t *testing.T) {
			svc, m := newNodeGroupsServiceForTest(t)
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nodeGroupsTestCluster(), nil)
			m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)

			_, err := svc.CreateNodeGroup(context.Background(), "tok", "cid-1", req)
			require.ErrorIs(t, err, ErrInvalidNodeValue)
		})
	}
}
