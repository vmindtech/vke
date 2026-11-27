package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/gorm"

	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	repomocks "github.com/vmindtech/vke/internal/repository/mocks"
	"github.com/vmindtech/vke/internal/testutil"
)

var bootstrapTokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// expectBootstrapTokensIssued records the rows stored for the next n nodes. Nodes are only created when
// the URLs they send secrets to are https, so those are set here unless the test already set them.
func expectBootstrapTokensIssued(t *testing.T, secrets *repomocks.MockISecretsRepository, role string, n int) *[]*model.NodeBootstrapToken {
	t.Helper()
	cfg := map[string]any{"NODE_BOOTSTRAP_TOKEN_TTL_MINUTES": 20}
	for key, value := range map[string]string{"ENDPOINT": "https://vke.example.com", "ENVOY_ENDPOINT": "https://envoy.example.com"} {
		if viper.GetString(key) == "" {
			cfg[key] = value
		}
	}
	testutil.SetConfig(t, cfg)
	var rows []*model.NodeBootstrapToken
	secrets.EXPECT().PutBootstrapToken(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, row *model.NodeBootstrapToken) error {
			assert.Equal(t, "cid-1", row.ClusterUUID)
			assert.Equal(t, role, row.Role)
			assert.Regexp(t, bootstrapTokenPattern, row.TokenHash)
			assert.WithinDuration(t, time.Now().Add(20*time.Minute), row.ExpiresAt, time.Minute)
			rows = append(rows, row)
			return nil
		}).Times(n)
	return &rows
}

// assertOnlyBootstrapTokenInUserData checks that the single-use token is the only sensitive value in a
// node's user data, and that what VKE stored for it is its hash, not the token.
func assertOnlyBootstrapTokenInUserData(t *testing.T, script string, stored *model.NodeBootstrapToken, forbidden ...string) {
	t.Helper()
	args := strings.Fields(script)
	var token string
	for _, arg := range args {
		if v, ok := strings.CutPrefix(arg, "--bootstrapToken="); ok {
			token = v
		}
	}
	require.Regexp(t, bootstrapTokenPattern, token, "user data must carry a bootstrap token")
	assert.Equal(t, nodeBootstrapTokenHash(token), stored.TokenHash)
	assert.NotEqual(t, token, stored.TokenHash, "only the hash may be stored")

	// The join token, a Keystone token and the application credential have no flag at all.
	for _, gone := range []string{"--rke2Token", "--rke2AgentVKEAPIAuthToken", "--applicationCredentialID", "--applicationCredentialKey"} {
		assert.NotContains(t, script, gone)
	}
	for _, value := range forbidden {
		assert.NotContains(t, script, value)
	}
}

func bootstrapRepo(t *testing.T) (*repomocks.MockIRepository, *repomocks.MockISecretsRepository) {
	t.Helper()
	ctrl := gomock.NewController(t)
	repo := repomocks.NewMockIRepository(ctrl)
	secrets := repomocks.NewMockISecretsRepository(ctrl)
	repo.EXPECT().Secrets().Return(secrets).AnyTimes()
	return repo, secrets
}

func TestIssueNodeBootstrapToken(t *testing.T) {
	for _, role := range []string{nodeBootstrapRoleInit, nodeBootstrapRoleJoin} {
		t.Run(role, func(t *testing.T) {
			repo, secrets := bootstrapRepo(t)
			stored := expectBootstrapTokensIssued(t, secrets, role, 2)

			a, err := issueNodeBootstrapToken(context.Background(), repo, "cid-1", role)
			require.NoError(t, err)
			b, err := issueNodeBootstrapToken(context.Background(), repo, "cid-1", role)
			require.NoError(t, err)

			for i, token := range []string{a, b} {
				assert.Regexp(t, bootstrapTokenPattern, token)
				assert.Equal(t, nodeBootstrapTokenHash(token), (*stored)[i].TokenHash)
			}
			assert.NotEqual(t, a, b, "a token is single-use: every node gets its own")
		})
	}
}

// A server is not requested with a token VKE could not record: the node could never redeem it.
func TestIssueNodeBootstrapToken_StoreFailure(t *testing.T) {
	repo, secrets := bootstrapRepo(t)
	testutil.SetConfig(t, map[string]any{"ENDPOINT": "https://vke.example.com"})
	boom := errors.New("database unavailable")
	secrets.EXPECT().PutBootstrapToken(gomock.Any(), gomock.Any()).Return(boom)

	token, err := issueNodeBootstrapToken(context.Background(), repo, "cid-1", nodeBootstrapRoleJoin)
	require.ErrorIs(t, err, boom)
	assert.Empty(t, token)
}

// A node sends its bootstrap token to ENDPOINT, and the first master sends the in-cluster credential to
// ENVOY_ENDPOINT. Neither may be plain http, in any environment: no token is issued and no server is
// created.
func TestIssueNodeBootstrapToken_RefusesPlainHTTPEndpoints(t *testing.T) {
	for name, tc := range map[string]struct {
		endpoint, envoy string
		role            string
	}{
		"VKE endpoint is http":                    {"http://vke.example.com/api/v1", "https://envoy.example.com", nodeBootstrapRoleJoin},
		"VKE endpoint is http, first master":      {"http://vke.example.com/api/v1", "https://envoy.example.com", nodeBootstrapRoleInit},
		"VKE endpoint is not set":                 {"", "https://envoy.example.com", nodeBootstrapRoleJoin},
		"VKE endpoint has no scheme":              {"vke.example.com/api/v1", "https://envoy.example.com", nodeBootstrapRoleJoin},
		"identity endpoint is http, first master": {"https://vke.example.com/api/v1", "http://envoy.example.com", nodeBootstrapRoleInit},
		"identity endpoint not set, first master": {"https://vke.example.com/api/v1", "", nodeBootstrapRoleInit},
	} {
		t.Run(name, func(t *testing.T) {
			repo, _ := bootstrapRepo(t) // no PutBootstrapToken expectation: nothing is stored
			testutil.SetConfig(t, map[string]any{"ENDPOINT": tc.endpoint, "ENVOY_ENDPOINT": tc.envoy})

			token, err := issueNodeBootstrapToken(context.Background(), repo, "cid-1", tc.role)
			require.ErrorIs(t, err, ErrNodeEndpointNotHTTPS)
			assert.Empty(t, token)
		})
	}

	// Only the first master talks to the identity endpoint.
	t.Run("identity endpoint is http, joining node", func(t *testing.T) {
		repo, secrets := bootstrapRepo(t)
		testutil.SetConfig(t, map[string]any{"ENDPOINT": "https://vke.example.com/api/v1", "ENVOY_ENDPOINT": "http://envoy.example.com"})
		secrets.EXPECT().PutBootstrapToken(gomock.Any(), gomock.Any()).Return(nil)

		token, err := issueNodeBootstrapToken(context.Background(), repo, "cid-1", nodeBootstrapRoleJoin)
		require.NoError(t, err)
		assert.Regexp(t, bootstrapTokenPattern, token)
	})
}

const redeemToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func bootstrapRow(role string) *model.NodeBootstrapToken {
	return &model.NodeBootstrapToken{
		ID: 7, ClusterUUID: "cid-1", TokenHash: nodeBootstrapTokenHash(redeemToken), Role: role,
		ExpiresAt: time.Now().Add(10 * time.Minute),
	}
}

// bootstrapCluster is a cluster that is being created by a current build: sealed join token, in-cluster
// credential staged in cluster_secrets.
func bootstrapCluster(t *testing.T) *model.Cluster {
	t.Helper()
	sealed, err := sealForCluster("cid-1", sealPurposeRegisterToken, "join-token")
	require.NoError(t, err)
	return &model.Cluster{
		ClusterUUID: "cid-1", ClusterProjectUUID: "proj-1", ClusterStatus: CreatingClusterStatus,
		ClusterRegisterToken: sealed, ApplicationCredentialID: "ac-1",
	}
}

func TestRedeemNodeBootstrapToken(t *testing.T) {
	t.Run("joining node gets the join token only", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		gomock.InOrder(
			m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", nodeBootstrapTokenHash(redeemToken)).Return(bootstrapRow(nodeBootstrapRoleJoin), nil),
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(bootstrapCluster(t), nil),
			m.secrets.EXPECT().ConsumeBootstrapToken(gomock.Any(), int64(7)).Return(true, nil),
		)
		// no GetSecret expectation: the in-cluster credential is not opened for a joining node

		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", " "+redeemToken+"\n")
		require.NoError(t, err)
		assert.Equal(t, resource.NodeBootstrapResponse{RKE2Token: "join-token"}, got)
	})

	t.Run("first master also gets the in-cluster credential", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		gomock.InOrder(
			m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", nodeBootstrapTokenHash(redeemToken)).Return(bootstrapRow(nodeBootstrapRoleInit), nil),
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(bootstrapCluster(t), nil),
			m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeCluster).
				Return(stagedSecretRow(t, SecretPurposeCluster, "ac-1", "app-secret", time.Hour), nil),
			// consumed last, once everything the node needs is in hand
			m.secrets.EXPECT().ConsumeBootstrapToken(gomock.Any(), int64(7)).Return(true, nil),
		)

		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.NoError(t, err)
		assert.Equal(t, resource.NodeBootstrapResponse{
			RKE2Token: "join-token", ApplicationCredentialID: "ac-1", ApplicationCredentialSecret: "app-secret",
		}, got)
	})

	t.Run("join token stored by an older build is returned as is", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		cluster := bootstrapClusterPlain()
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleJoin), nil)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
		m.secrets.EXPECT().ConsumeBootstrapToken(gomock.Any(), int64(7)).Return(true, nil)

		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.NoError(t, err)
		assert.Equal(t, "plain-join-token", got.RKE2Token)
	})
}

func bootstrapClusterPlain() *model.Cluster {
	return &model.Cluster{ClusterUUID: "cid-1", ClusterStatus: ActiveClusterStatus, ClusterRegisterToken: "plain-join-token"}
}

func TestRedeemNodeBootstrapToken_Rejected(t *testing.T) {
	t.Run("malformed token never reaches the database", func(t *testing.T) {
		for _, token := range []string{"", "short", redeemToken + "00", strings.Repeat("x", 4096)} {
			svc, _ := newClusterServiceForTest(t)
			got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", token)
			require.ErrorIs(t, err, ErrNodeBootstrapRejected)
			assert.Equal(t, resource.NodeBootstrapResponse{}, got)
		}
		svc, _ := newClusterServiceForTest(t)
		_, err := svc.RedeemNodeBootstrapToken(context.Background(), "", redeemToken)
		require.ErrorIs(t, err, ErrNodeBootstrapRejected)
	})

	t.Run("unknown, expired or already used", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", nodeBootstrapTokenHash(redeemToken)).Return(nil, gorm.ErrRecordNotFound)
		// no cluster lookup, nothing consumed
		_, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, ErrNodeBootstrapRejected)
	})

	t.Run("expired row is not honoured even if the lookup returns it", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		row := bootstrapRow(nodeBootstrapRoleJoin)
		row.ExpiresAt = time.Now().Add(-time.Second)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(row, nil)
		_, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, ErrNodeBootstrapRejected)
	})

	t.Run("role VKE does not know", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow("admin"), nil)
		_, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, ErrNodeBootstrapRejected)
	})

	for _, status := range []string{DeletingClusterStatus, DeletedClusterStatus, "missing"} {
		t.Run("cluster "+status, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleJoin), nil)
			var cluster *model.Cluster
			if status != "missing" {
				cluster = bootstrapClusterPlain()
				cluster.ClusterStatus = status
			}
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
			// nothing consumed, nothing returned
			got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
			require.ErrorIs(t, err, ErrNodeBootstrapRejected)
			assert.Equal(t, resource.NodeBootstrapResponse{}, got)
		})
	}

	// Two requests with the same token: the one that loses the delete gets nothing.
	t.Run("lost the race for the token", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleJoin), nil)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(bootstrapClusterPlain(), nil)
		m.secrets.EXPECT().ConsumeBootstrapToken(gomock.Any(), int64(7)).Return(false, nil)

		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, ErrNodeBootstrapRejected)
		assert.Equal(t, resource.NodeBootstrapResponse{}, got, "the join token must not leak to the loser")
	})

	// The in-cluster credential is scrubbed when the create finishes; an init token redeemed after
	// that can never succeed, so the node is told to stop instead of retrying.
	t.Run("in-cluster credential no longer staged", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleInit), nil)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(bootstrapCluster(t), nil)
		m.secrets.EXPECT().GetSecret(gomock.Any(), "cid-1", SecretPurposeCluster).Return(nil, gorm.ErrRecordNotFound)

		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, ErrNodeBootstrapRejected)
		assert.Equal(t, resource.NodeBootstrapResponse{}, got)
	})
}

// A failure that is VKE's own leaves the token in place: the node retries and still joins.
func TestRedeemNodeBootstrapToken_TransientFailureKeepsToken(t *testing.T) {
	boom := errors.New("database unavailable")

	t.Run("token lookup", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(nil, boom)
		_, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, boom)
		require.NotErrorIs(t, err, ErrNodeBootstrapRejected)
	})

	t.Run("cluster lookup", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleJoin), nil)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, boom)
		_, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, boom)
		require.NotErrorIs(t, err, ErrNodeBootstrapRejected)
	})

	t.Run("join token cannot be opened", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		cluster := bootstrapCluster(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": "another-key"})
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleJoin), nil)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, nil)
		// no ConsumeBootstrapToken expectation
		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorContains(t, err, "open cluster register token")
		require.NotErrorIs(t, err, ErrNodeBootstrapRejected)
		assert.Equal(t, resource.NodeBootstrapResponse{}, got)
	})

	t.Run("consume", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(bootstrapRow(nodeBootstrapRoleJoin), nil)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(bootstrapClusterPlain(), nil)
		m.secrets.EXPECT().ConsumeBootstrapToken(gomock.Any(), int64(7)).Return(false, boom)
		got, err := svc.RedeemNodeBootstrapToken(context.Background(), "cid-1", redeemToken)
		require.ErrorIs(t, err, boom)
		assert.Equal(t, resource.NodeBootstrapResponse{}, got, "secrets are only returned once the token is gone")
	})
}
