package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/testutil"
	"github.com/vmindtech/vke/pkg/constants"
	"github.com/vmindtech/vke/pkg/utils"
	"gorm.io/gorm"
)

func initCreateRequest() *request.CreateClusterRequest {
	return &request.CreateClusterRequest{
		ClusterName:              "demo",
		ProjectID:                "p1",
		KubernetesVersion:        "v1.28.3",
		NodeKeyPairName:          "kp",
		ClusterAPIAccess:         "PUBLIC",
		SubnetIDs:                []string{"sub-1"},
		WorkerNodeGroupMinSize:   1,
		WorkerNodeGroupMaxSize:   2,
		WorkerInstanceFlavorUUID: "flavor-w",
		MasterInstanceFlavorUUID: "flavor-m",
		WorkerDiskSizeGB:         30,
		AllowedCIDRS:             []string{"10.0.0.0/16"},
	}
}

func TestInitCreateCluster_NilRequest(t *testing.T) {
	svc, _ := newClusterServiceForTest(t)
	err := svc.InitCreateCluster(context.Background(), "tok", nil, "cid-1")
	require.ErrorContains(t, err, "nil create cluster request")
}

func TestInitCreateCluster_IdempotentWhenClusterExists(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").
		Return(&model.Cluster{ClusterUUID: "cid-1", ClusterProjectUUID: "p1"}, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)

	require.NoError(t, svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1"))
}

func TestInitCreateCluster_ExistingClusterRejectsOtherProject(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").
		Return(&model.Cluster{ClusterUUID: "cid-1", ClusterProjectUUID: "p1"}, nil)
	boom := errors.New("keystone 403")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(boom)

	err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
	require.ErrorIs(t, err, boom)
}

func TestInitCreateCluster_ExistingClusterRejectsMismatchedProject(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").
		Return(&model.Cluster{ClusterUUID: "cid-1", ClusterProjectUUID: "p1"}, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)

	req := initCreateRequest()
	req.ProjectID = "other-project"
	err := svc.InitCreateCluster(context.Background(), "tok", req, "cid-1")
	require.ErrorContains(t, err, "belongs to a different project")
}

func TestInitCreateCluster_LookupFailureDoesNotCreateCredential(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	boom := errors.New("database unavailable")
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, boom)

	// no ClusterNameExists / CreateApplicationCredential expectation: a DB failure must stop here
	err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
	require.ErrorIs(t, err, boom)
}

func TestInitCreateCluster_NotFoundProceedsToCreate(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, gorm.ErrRecordNotFound)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
	m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(true, nil)

	err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
	require.ErrorIs(t, err, ErrClusterNameAlreadyExists)
}

func TestInitCreateCluster_DuplicateName(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
	m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(true, nil)

	err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
	require.ErrorIs(t, err, ErrClusterNameAlreadyExists)
}

func TestInitCreateCluster_MissingFlavors(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
	m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil)

	req := initCreateRequest()
	req.MasterInstanceFlavorUUID = "  "
	err := svc.InitCreateCluster(context.Background(), "tok", req, "cid-1")
	require.ErrorContains(t, err, "masterInstanceFlavorUUID are required")
}

// Whether a cluster name is taken in a project is only a member's business: a rejected token gets its
// rejection, not the 409 that would confirm the name, and nothing of the project is read for it.
func TestInitCreateCluster_AuthFailure(t *testing.T) {
	svc, m := newClusterServiceForTest(t)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
	boom := errors.New("keystone 401")
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(boom)
	// no ClusterNameExists / CreateApplicationCredential expectation

	err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
	require.ErrorIs(t, err, boom)
	require.NotErrorIs(t, err, ErrClusterNameAlreadyExists)
}

func TestInitCreateCluster_MissingEncryptionKey(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{}) // rebuilt config with no VKE_ENCRYPTION_KEY

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
	m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)

	// no CreateApplicationCredential expectation: without the key nothing may be created in Keystone
	err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
	require.ErrorContains(t, err, "VKE_ENCRYPTION_KEY must be set")
}

// expectCreateCredentials registers the two Keystone credentials of a create request: the in-cluster one
// and the short-lived provision one.
func expectCreateCredentials(m *clusterServiceMocks, provisionExpiry *time.Time) {
	m.identity.EXPECT().CreateApplicationCredential(gomock.Any(), "cid-1", "tok").
		Return(resource.CreateApplicationCredentialResponse{
			Credential: resource.Credential{ID: "ac-1", Secret: "s3cret"},
		}, nil)
	m.identity.EXPECT().CreateExpiringApplicationCredential(gomock.Any(), "tok", "vke-provision-cid-1", gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _, _ string, expiresAt time.Time) (resource.CreateApplicationCredentialResponse, error) {
			if provisionExpiry != nil {
				*provisionExpiry = expiresAt
			}
			return resource.CreateApplicationCredentialResponse{
				Credential: resource.Credential{ID: "pc-1", Secret: "provision-s3cret"},
			}, nil
		})
}

func TestInitCreateCluster_HappyPath(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
	m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
	var provisionExpiry time.Time
	expectCreateCredentials(m, &provisionExpiry)

	staged := map[string]*model.ClusterSecret{}
	m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, secret *model.ClusterSecret) error {
			staged[secret.Purpose] = secret
			return nil
		}).Times(2)
	m.resources.EXPECT().CreateResource(gomock.Any(), &model.Resource{
		ClusterUUID:  "cid-1",
		ResourceType: "application_credential",
		ResourceUUID: "ac-1",
	}).Return(nil)
	m.resources.EXPECT().CreateResource(gomock.Any(), &model.Resource{
		ClusterUUID:  "cid-1",
		ResourceType: "app_credential_provision",
		ResourceUUID: "pc-1",
	}).Return(nil)
	m.audit.EXPECT().CreateAuditLog(gomock.Any(), gomock.Any()).Return(nil)

	var created *model.Cluster
	m.clusters.EXPECT().CreateCluster(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, c *model.Cluster) error {
			created = c
			return nil
		})

	req := initCreateRequest()
	require.NoError(t, svc.InitCreateCluster(context.Background(), "tok", req, "cid-1"))

	require.NotNil(t, created)
	assert.Equal(t, "cid-1", created.ClusterUUID)
	assert.Equal(t, CreatingClusterStatus, created.ClusterStatus)
	assert.Equal(t, constants.CreateStateInitial, created.CreateState)
	assert.Equal(t, "public", created.ClusterAPIAccess, "PUBLIC must be normalized")
	assert.Equal(t, "ac-1", created.ApplicationCredentialID)
	assert.JSONEq(t, `["sub-1"]`, string(created.ClusterSubnets))
	assert.Empty(t, created.ApplicationCredentialSecretEnc, "the cluster row must not carry a credential secret")

	// The provision credential expires in Keystone after the configured lifetime (6 hours by default).
	assert.WithinDuration(t, time.Now().Add(6*time.Hour), provisionExpiry, time.Minute)

	// Both secrets are staged sealed, bound to this cluster and purpose, and no longer than the provision credential lives.
	for purpose, want := range map[string]struct{ id, secret string }{
		SecretPurposeProvision: {"pc-1", "provision-s3cret"},
		SecretPurposeCluster:   {"ac-1", "s3cret"},
	} {
		row := staged[purpose]
		require.NotNil(t, row, purpose)
		assert.Equal(t, "cid-1", row.ClusterUUID)
		assert.Equal(t, want.id, row.CredentialID)
		assert.Equal(t, provisionExpiry, row.ExpiresAt)
		assert.NotContains(t, row.SecretEnc, want.secret)
		opened, err := openForCluster("cid-1", purpose, row.SecretEnc)
		require.NoError(t, err)
		assert.Equal(t, want.secret, opened)
		_, err = openForCluster("cid-2", purpose, row.SecretEnc)
		assert.Error(t, err, "a staged secret copied to another cluster must not open")
	}

	_, err := uuid.Parse(created.ClusterSubdomainHash)
	assert.NoError(t, err)
	// The join tokens are stored sealed, never as the plain UUID.
	for purpose, stored := range map[string]string{
		sealPurposeRegisterToken: created.ClusterRegisterToken,
		sealPurposeAgentToken:    created.ClusterAgentToken,
	} {
		assert.True(t, utils.IsSealed(stored), purpose)
		assert.LessOrEqual(t, len(stored), 255, "must fit the varchar(255) column")
		plain, err := openClusterToken("cid-1", purpose, stored)
		require.NoError(t, err)
		_, err = uuid.Parse(plain)
		assert.NoError(t, err)
	}
}

// Until the cluster row exists nothing references the new credentials, so a failure must remove them
// from Keystone again instead of leaving them behind.
func TestInitCreateCluster_RollsBackCredentialsOnFailure(t *testing.T) {
	for _, stage := range []string{"provision credential", "stage secret", "cluster row"} {
		t.Run(stage, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
			boom := errors.New("dependency unavailable")

			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
			m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil)
			m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)

			wantDeleted := []string{"ac-1", "pc-1"}
			switch stage {
			case "provision credential":
				m.identity.EXPECT().CreateApplicationCredential(gomock.Any(), "cid-1", "tok").
					Return(resource.CreateApplicationCredentialResponse{Credential: resource.Credential{ID: "ac-1", Secret: "s3cret"}}, nil)
				m.identity.EXPECT().CreateExpiringApplicationCredential(gomock.Any(), "tok", "vke-provision-cid-1", gomock.Any(), gomock.Any()).
					Return(resource.CreateApplicationCredentialResponse{}, boom)
				wantDeleted = []string{"ac-1"}
			case "stage secret":
				expectCreateCredentials(m, nil)
				m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).Return(boom)
			case "cluster row":
				expectCreateCredentials(m, nil)
				m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).Return(nil).Times(2)
				m.resources.EXPECT().CreateResource(gomock.Any(), gomock.Any()).Return(nil).Times(2)
				m.audit.EXPECT().CreateAuditLog(gomock.Any(), gomock.Any()).Return(nil)
				m.clusters.EXPECT().CreateCluster(gomock.Any(), gomock.Any()).Return(boom)
			}
			for _, id := range wantDeleted {
				m.identity.EXPECT().DeleteApplicationCredential(gomock.Any(), "tok", id).Return(nil)
			}
			m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1").Return(nil)

			err := svc.InitCreateCluster(context.Background(), "tok", initCreateRequest(), "cid-1")
			require.ErrorIs(t, err, boom)
		})
	}
}
