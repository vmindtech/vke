package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/testutil"
	"github.com/vmindtech/vke/pkg/constants"
)

// A cluster created by this build: no credential secret on the row, everything staged in cluster_secrets.
func stagedFlowCluster(createState string) *model.Cluster {
	return &model.Cluster{
		ClusterUUID:             "cid-1",
		ClusterProjectUUID:      "p1",
		ClusterStatus:           CreatingClusterStatus,
		CreateState:             createState,
		CreateRequest:           flowCreateRequestJSON,
		ApplicationCredentialID: "ac-1",
	}
}

func stagedDestroyCluster(deleteState string) *model.Cluster {
	return &model.Cluster{
		ClusterUUID:             "cid-1",
		ClusterName:             "demo",
		ClusterProjectUUID:      "p1",
		ClusterStatus:           DeletingClusterStatus,
		DeleteState:             deleteState,
		ApplicationCredentialID: "ac-1",
	}
}

func TestRunCreateCluster_AuthenticatesWithStagedProvisionCredential(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(stagedFlowCluster(constants.CreateStateInitial), nil).Times(2)
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").
		Return(&model.Cluster{ClusterUUID: "cid-1", ClusterStatus: DeletingClusterStatus}, nil)
	m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeProvision).
		Return(stagedSecretRow(t, SecretPurposeProvision, "pc-1", "provision-secret", time.Hour), nil)
	// the provision credential, not the in-cluster one, does VKE's work
	m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "pc-1", "provision-secret").Return("tok", nil)
	// and its token is checked against the cluster's project before anything is built with it
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
	m.nodeGroupsRepo.EXPECT().GetNodeGroupsByClusterUUID(gomock.Any(), "cid-1", "", "").Return(nil, nil).AnyTimes()
	m.clusters.EXPECT().UpdateCluster(gomock.Any(), &model.Cluster{
		ClusterUUID: "cid-1",
		CreateState: constants.CreateStateLoadBalancer,
	}).Return(nil)

	require.NoError(t, svc.RunCreateCluster(context.Background(), "cid-1"))
}

// Without a usable provision credential no retry can succeed: the job must fail for good, not loop.
func TestRunCreateCluster_ProvisionCredentialUnavailableIsPermanent(t *testing.T) {
	for _, scenario := range []string{"not staged", "expired row", "sealed for another cluster", "rejected by keystone"} {
		t.Run(scenario, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(stagedFlowCluster(constants.CreateStateInitial), nil)
			switch scenario {
			case "not staged":
				expectNoStagedCredential(m, SecretPurposeProvision)
			case "expired row":
				m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeProvision).
					Return(stagedSecretRow(t, SecretPurposeProvision, "pc-1", "provision-secret", -time.Minute), nil)
			case "sealed for another cluster":
				foreign, err := sealForCluster("cid-other", SecretPurposeProvision, "other-secret")
				require.NoError(t, err)
				m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeProvision).
					Return(&model.ClusterSecret{ClusterUUID: "cid-1", Purpose: SecretPurposeProvision, CredentialID: "pc-other", SecretEnc: foreign, ExpiresAt: time.Now().Add(time.Hour)}, nil)
			case "rejected by keystone":
				m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeProvision).
					Return(stagedSecretRow(t, SecretPurposeProvision, "pc-1", "provision-secret", time.Hour), nil)
				m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "pc-1", "provision-secret").
					Return("", fmt.Errorf("%w: status code: 401", ErrApplicationCredentialRejected))
			}
			m.clusters.EXPECT().UpdateCluster(gomock.Any(), &model.Cluster{ClusterUUID: "cid-1", ClusterStatus: ErrorClusterStatus}).Return(nil)
			logged := expectClusterErrorLogged(m)

			err := svc.RunCreateCluster(context.Background(), "cid-1")
			require.ErrorIs(t, err, ErrProvisionCredentialUnavailable)
			waitClusterErrorLogged(t, logged)
		})
	}
}

func TestScrubCreateSecrets(t *testing.T) {
	t.Run("staged secrets are deleted", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", SecretPurposeProvision, SecretPurposeCluster).Return(nil)
		svc.scrubCreateSecrets(context.Background(), stagedFlowCluster(constants.CreateStateKubeconfig))
	})
	t.Run("a failed delete is not fatal", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", SecretPurposeProvision, SecretPurposeCluster).Return(errors.New("database unavailable"))
		svc.scrubCreateSecrets(context.Background(), stagedFlowCluster(constants.CreateStateKubeconfig))
	})
	t.Run("older-build cluster clears the stored secret", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().ClearApplicationCredentialSecret(gomock.Any(), "cid-1").Return(nil)
		svc.scrubCreateSecrets(context.Background(), flowCluster(t, constants.CreateStateKubeconfig))
	})
}

func TestClusterCredentialSecret_ComesFromStagingOnlyWhileCreating(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

	m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeCluster).
		Return(stagedSecretRow(t, SecretPurposeCluster, "ac-1", "cluster-secret", time.Hour), nil)
	got, err := svc.clusterCredentialSecret(context.Background(), stagedFlowCluster(constants.CreateStateComputes))
	require.NoError(t, err)
	assert.Equal(t, "cluster-secret", got)

	expectNoStagedCredential(m, SecretPurposeCluster)
	_, err = svc.clusterCredentialSecret(context.Background(), stagedFlowCluster(constants.CreateStateComputes))
	require.ErrorIs(t, err, ErrNoStagedCredential)
}

func TestOpenClusterToken(t *testing.T) {
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

	// rows written before sealing existed hold the token as-is
	plain, err := openClusterToken("cid-1", sealPurposeRegisterToken, "legacy-plain-token")
	require.NoError(t, err)
	assert.Equal(t, "legacy-plain-token", plain)

	sealed, err := sealForCluster("cid-1", sealPurposeRegisterToken, "join-token")
	require.NoError(t, err)
	plain, err = openClusterToken("cid-1", sealPurposeRegisterToken, sealed)
	require.NoError(t, err)
	assert.Equal(t, "join-token", plain)

	_, err = openClusterToken("cid-2", sealPurposeRegisterToken, sealed)
	require.Error(t, err, "another cluster's token must not open")
	_, err = openClusterToken("cid-1", sealPurposeAgentToken, sealed)
	require.Error(t, err, "a token moved to another column must not open")
}

// The full delete_state machine driven by the staged delete credential: no caller token anywhere.
func TestRunDestroyCluster_UsesStagedDeleteCredential(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
	fastClusterDeletion(t)

	states := []string{
		constants.DeleteStateInitial,
		constants.DeleteStateLoadBalancer,
		constants.DeleteStateDNS,
		constants.DeleteStateFloatingIP,
		constants.DeleteStateNodes,
		constants.DeleteStateSecurityGroups,
		constants.DeleteStateCredentials,
	}
	call := 0
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").DoAndReturn(
		func(context.Context, string) (*model.Cluster, error) {
			c := stagedDestroyCluster(states[call])
			call++
			return c, nil
		}).Times(len(states))

	// Every step that talks to OpenStack re-authenticates with the staged credential and re-checks that the
	// token belongs to the cluster's project; the final database-only step needs neither.
	withToken := len(states) - 1
	m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeDelete).DoAndReturn(
		func(context.Context, string, string) (*model.ClusterSecret, error) {
			return stagedSecretRow(t, SecretPurposeDelete, "dc-1", "delete-secret", time.Hour), nil
		}).Times(withToken)
	m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "dc-1", "delete-secret").Return("del-tok", nil).Times(withToken)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "del-tok", "p1").Return(nil).Times(withToken)

	for _, typ := range []string{"floating_ip", "server_group", "security_group", "load_balancer"} {
		m.resources.EXPECT().GetResourceByClusterUUID(gomock.Any(), "cid-1", typ).Return(nil, nil).AnyTimes()
	}
	// The in-cluster credential could not be revoked at request time (caller was not its owner). The delete
	// credential is restricted, so the worker only reports it: no DeleteApplicationCredential expectation.
	expectResourceRows(m, "application_credential", "ac-1")
	expectResourceRows(m, "app_credential_provision")
	m.nodeGroupsRepo.EXPECT().GetNodeGroupsByClusterUUID(gomock.Any(), "cid-1", "", constants.ActiveNodeGroupStatus).Return(nil, nil).AnyTimes()
	m.lb.EXPECT().ListLoadBalancerIDsByName(gomock.Any(), "del-tok", gomock.Any()).Return(nil, nil).AnyTimes()
	m.lb.EXPECT().FindLoadBalancerIDByName(gomock.Any(), "del-tok", gomock.Any()).Return("", nil).AnyTimes()

	var advancedTo []string
	m.clusters.EXPECT().DeleteUpdateCluster(gomock.Any(), gomock.Any(), "cid-1").DoAndReturn(
		func(_ context.Context, c *model.Cluster, _ string) error {
			advancedTo = append(advancedTo, c.DeleteState)
			return nil
		}).Times(len(states))
	m.audit.EXPECT().CreateAuditLog(gomock.Any(), gomock.Any()).Return(nil)
	expectDestroyScrub(m, false)

	require.NoError(t, svc.RunDestroyCluster(context.Background(), "", "cid-1"))
	assert.Equal(t, constants.DeleteStateCompleted, advancedTo[len(advancedTo)-1])
}

func TestRunDestroyCluster_StagedCredentialFailures(t *testing.T) {
	boom := errors.New("dependency unavailable")
	for _, tc := range []struct {
		name      string
		permanent bool
	}{
		{"lookup error", false},
		{"expired or revoked in keystone", true},
		{"keystone unavailable", false},
		{"token is for another project", true},
		{"project check unavailable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(stagedDestroyCluster(constants.DeleteStateLoadBalancer), nil)
			if tc.name == "lookup error" {
				m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeDelete).Return(nil, boom)
			} else {
				m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeDelete).
					Return(stagedSecretRow(t, SecretPurposeDelete, "dc-1", "delete-secret", time.Hour), nil)
			}
			switch tc.name {
			case "expired or revoked in keystone":
				m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "dc-1", "delete-secret").
					Return("", fmt.Errorf("%w: status code: 401", ErrApplicationCredentialRejected))
				// a dead credential is dropped so the next delete request issues a new one
				m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", SecretPurposeDelete).Return(nil)
			case "keystone unavailable":
				m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "dc-1", "delete-secret").Return("", boom)
			case "token is for another project":
				m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "dc-1", "delete-secret").Return("del-tok", nil)
				m.identity.EXPECT().CheckAuthToken(gomock.Any(), "del-tok", "p1").Return(fmt.Errorf("%w: project id mismatch", ErrAuthTokenRejected))
			case "project check unavailable":
				m.identity.EXPECT().AuthenticateWithApplicationCredential(gomock.Any(), "dc-1", "delete-secret").Return("del-tok", nil)
				m.identity.EXPECT().CheckAuthToken(gomock.Any(), "del-tok", "p1").Return(boom)
			}

			// no OpenStack / DeleteUpdateCluster expectation: nothing may run without a verified token
			err := svc.RunDestroyCluster(context.Background(), "", "cid-1")
			require.Error(t, err)
			if tc.permanent {
				assert.ErrorIs(t, err, ErrDestroyClusterPermanent)
			} else {
				assert.ErrorIs(t, err, boom)
				assert.NotErrorIs(t, err, ErrDestroyClusterPermanent)
			}
		})
	}
}

func expectIssueLookup(m *clusterServiceMocks) {
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(stagedDestroyCluster(constants.DeleteStateInitial), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
}

func TestIssueDeleteCredential_MintsStagesAndTracks(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

	expectIssueLookup(m)
	expectNoStagedCredential(m, SecretPurposeDelete)
	expectResourceRows(m, "app_credential_delete")
	var expiry time.Time
	m.identity.EXPECT().CreateExpiringApplicationCredential(gomock.Any(), "tok", gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, name, _ string, expiresAt time.Time) (resource.CreateApplicationCredentialResponse, error) {
			assert.Regexp(t, `^vke-delete-cid-1-[0-9a-f]{8}$`, name)
			expiry = expiresAt
			return resource.CreateApplicationCredentialResponse{Credential: resource.Credential{ID: "dc-1", Secret: "delete-secret"}}, nil
		})
	m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, row *model.ClusterSecret) error {
		assert.Equal(t, "cid-1", row.ClusterUUID)
		assert.Equal(t, SecretPurposeDelete, row.Purpose)
		assert.Equal(t, "dc-1", row.CredentialID)
		assert.Equal(t, expiry, row.ExpiresAt)
		opened, err := openForCluster("cid-1", SecretPurposeDelete, row.SecretEnc)
		require.NoError(t, err)
		assert.Equal(t, "delete-secret", opened)
		return nil
	})
	m.resources.EXPECT().CreateResource(gomock.Any(), &model.Resource{ClusterUUID: "cid-1", ResourceType: "app_credential_delete", ResourceUUID: "dc-1"}).Return(nil)

	require.NoError(t, svc.IssueDeleteCredential(context.Background(), "tok", "cid-1"))
	// 48 hours by default: the window in which the worker may retry the delete
	assert.WithinDuration(t, time.Now().Add(48*time.Hour), expiry, time.Minute)
}

func TestIssueDeleteCredential_ReusesFreshCredentialAndReplacesOldOne(t *testing.T) {
	t.Run("fresh credential is reused", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		expectIssueLookup(m)
		m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeDelete).
			Return(stagedSecretRow(t, SecretPurposeDelete, "dc-1", "delete-secret", 40*time.Hour), nil)
		// no Keystone call: repeated delete requests must not mint a credential each time
		require.NoError(t, svc.IssueDeleteCredential(context.Background(), "tok", "cid-1"))
	})

	t.Run("credential near expiry is replaced", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		expectIssueLookup(m)
		m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeDelete).
			Return(stagedSecretRow(t, SecretPurposeDelete, "dc-old", "old-secret", 2*time.Hour), nil)
		expectResourceRows(m, "app_credential_delete", "dc-old")
		gomock.InOrder(
			m.identity.EXPECT().DeleteApplicationCredential(gomock.Any(), "tok", "dc-old").Return(nil),
			m.resources.EXPECT().DeleteResourcesByClusterTypeAndUUID(gomock.Any(), "cid-1", "app_credential_delete", "dc-old").Return(nil),
			m.identity.EXPECT().CreateExpiringApplicationCredential(gomock.Any(), "tok", gomock.Any(), gomock.Any(), gomock.Any()).
				Return(resource.CreateApplicationCredentialResponse{Credential: resource.Credential{ID: "dc-new", Secret: "new-secret"}}, nil),
			m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).Return(nil),
			m.resources.EXPECT().CreateResource(gomock.Any(), gomock.Any()).Return(nil),
		)
		require.NoError(t, svc.IssueDeleteCredential(context.Background(), "tok", "cid-1"))
	})
}

func TestIssueDeleteCredential_Failures(t *testing.T) {
	boom := errors.New("dependency unavailable")
	for _, stage := range []string{"cluster lookup", "missing project", "caller not in project", "missing key", "staged lookup", "keystone create", "stage"} {
		t.Run(stage, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})

			cluster := stagedDestroyCluster(constants.DeleteStateInitial)
			switch stage {
			case "cluster lookup":
				m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, boom)
			case "missing project":
				cluster.ClusterProjectUUID = ""
				m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
			case "caller not in project":
				m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
				m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(boom)
			default:
				expectIssueLookup(m)
			}
			switch stage {
			case "missing key":
				testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": ""})
			case "staged lookup":
				m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeDelete).Return(nil, boom)
			case "keystone create":
				expectNoStagedCredential(m, SecretPurposeDelete)
				expectResourceRows(m, "app_credential_delete")
				m.identity.EXPECT().CreateExpiringApplicationCredential(gomock.Any(), "tok", gomock.Any(), gomock.Any(), gomock.Any()).
					Return(resource.CreateApplicationCredentialResponse{}, boom)
			case "stage":
				expectNoStagedCredential(m, SecretPurposeDelete)
				expectResourceRows(m, "app_credential_delete")
				m.identity.EXPECT().CreateExpiringApplicationCredential(gomock.Any(), "tok", gomock.Any(), gomock.Any(), gomock.Any()).
					Return(resource.CreateApplicationCredentialResponse{Credential: resource.Credential{ID: "dc-1", Secret: "delete-secret"}}, nil)
				m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).Return(boom)
				// a credential that could not be staged is useless: it is removed from Keystone again
				m.identity.EXPECT().DeleteApplicationCredential(gomock.Any(), "tok", "dc-1").Return(nil)
			}

			err := svc.IssueDeleteCredential(context.Background(), "tok", "cid-1")
			require.Error(t, err)
			switch stage {
			case "missing project", "missing key":
			default:
				assert.ErrorIs(t, err, boom)
			}
		})
	}
}

func TestRevokeClusterCredentials(t *testing.T) {
	t.Run("revokes create-time credentials and drops staged copies", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		expectIssueLookup(m)
		expectResourceRows(m, "application_credential", "ac-1")
		expectResourceRows(m, "app_credential_provision", "pc-1")
		for kind, id := range map[string]string{"application_credential": "ac-1", "app_credential_provision": "pc-1"} {
			m.identity.EXPECT().DeleteApplicationCredential(gomock.Any(), "tok", id).Return(nil)
			m.resources.EXPECT().DeleteResourcesByClusterTypeAndUUID(gomock.Any(), "cid-1", kind, id).Return(nil)
		}
		m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", SecretPurposeProvision, SecretPurposeCluster).Return(nil)

		require.NoError(t, svc.RevokeClusterCredentials(context.Background(), "tok", "cid-1"))
	})

	// Keystone only lets the owning user delete a credential. A project member who did not create the
	// cluster cannot revoke it; the row stays so the worker can report it, and nothing fails.
	t.Run("caller who is not the owner", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		expectIssueLookup(m)
		expectResourceRows(m, "application_credential", "ac-1")
		expectResourceRows(m, "app_credential_provision", "pc-1")
		m.identity.EXPECT().DeleteApplicationCredential(gomock.Any(), "tok", "ac-1").Return(errors.New("status code: 403"))
		// already expired and purged from Keystone: treated as revoked
		m.identity.EXPECT().DeleteApplicationCredential(gomock.Any(), "tok", "pc-1").Return(errors.New("status code: 404"))
		m.resources.EXPECT().DeleteResourcesByClusterTypeAndUUID(gomock.Any(), "cid-1", "app_credential_provision", "pc-1").Return(nil)
		m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", SecretPurposeProvision, SecretPurposeCluster).Return(nil)

		require.NoError(t, svc.RevokeClusterCredentials(context.Background(), "tok", "cid-1"))
	})

	t.Run("older-build cluster also loses its stored secret", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(destroyCluster(t, constants.DeleteStateInitial), nil)
		m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
		expectResourceRows(m, "application_credential")
		expectResourceRows(m, "app_credential_provision")
		m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", SecretPurposeProvision, SecretPurposeCluster).Return(nil)
		m.clusters.EXPECT().ClearApplicationCredentialSecret(gomock.Any(), "cid-1").Return(nil)

		require.NoError(t, svc.RevokeClusterCredentials(context.Background(), "tok", "cid-1"))
	})

	t.Run("caller outside the project revokes nothing", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(stagedDestroyCluster(constants.DeleteStateInitial), nil)
		denied := fmt.Errorf("%w: keystone 403", ErrAuthTokenRejected)
		m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(denied)

		require.ErrorIs(t, svc.RevokeClusterCredentials(context.Background(), "tok", "cid-1"), ErrAuthTokenRejected)
	})
}

func TestGetKubeConfig_StoredForms(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stored  func(t *testing.T) string
		wantErr error
	}{
		{"sealed with VKE's own secret", func(t *testing.T) string {
			sealed, err := sealForCluster("cid-1", sealPurposeKubeconfig, "a2NmZw==")
			require.NoError(t, err)
			return sealed
		}, nil},
		{"plain text written by an older build", func(*testing.T) string { return "a2NmZw==" }, nil},
		// the row was emptied by hand: say so instead of serving an empty file
		{"emptied row", func(*testing.T) string { return "" }, ErrKubeconfigNotStored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
			m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
			m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").
				Return(&model.Kubeconfigs{ClusterUUID: "cid-1", KubeConfig: tc.stored(t)}, nil)

			got, err := svc.GetKubeConfig(context.Background(), "tok", "cid-1")
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, got.KubeConfig)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "a2NmZw==", got.KubeConfig)
			assert.Empty(t, got.Encryption)
		})
	}
}

// A kubeconfig sealed for one cluster must not be served for another, even if the row is copied over.
func TestGetKubeConfig_RejectsKubeconfigSealedForAnotherCluster(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
	foreign, err := sealForCluster("cid-victim", sealPurposeKubeconfig, "dmljdGlt")
	require.NoError(t, err)

	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(readTestCluster(), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").
		Return(&model.Kubeconfigs{ClusterUUID: "cid-1", KubeConfig: foreign}, nil)

	got, err := svc.GetKubeConfig(context.Background(), "tok", "cid-1")
	require.Error(t, err)
	assert.Empty(t, got.KubeConfig)
}
