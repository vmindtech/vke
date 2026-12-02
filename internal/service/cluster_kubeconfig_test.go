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
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/testutil"
)

func TestKubeconfigWrites_ValidationAndPersistence(t *testing.T) {
	pki := newTestPKI(t)
	execPush := pushedDocument(pki)
	documentEntry(execPush, "users", "user")["exec"] = map[string]any{"command": "sh"}

	for _, operation := range []string{"create", "update"} {
		for _, scenario := range []string{
			"success", "lookup error", "missing cluster", "missing project", "auth error", "not the cluster's credential",
			"invalid base64", "not a kubeconfig", "exec plugin", "no endpoint on record", "write error",
		} {
			t.Run(operation+"/"+scenario, func(t *testing.T) {
				svc, m := newClusterServiceForTest(t)
				testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
				boom := errors.New("dependency unavailable")
				cluster := pushTestCluster()
				var lookupErr error
				if scenario == "lookup error" {
					lookupErr = boom
				}
				if scenario == "missing cluster" {
					cluster = nil
				}
				if scenario == "missing project" {
					cluster.ClusterProjectUUID = ""
				}
				if scenario == "no endpoint on record" {
					cluster.ClusterEndpoint = ""
				}
				m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(cluster, lookupErr)
				if scenario != "lookup error" && scenario != "missing cluster" && scenario != "missing project" {
					var authErr error
					if scenario == "auth error" {
						authErr = boom
					}
					if scenario == "not the cluster's credential" {
						authErr = rejectToken(ErrAuthTokenNotClusterCredential, "test")
					}
					// Membership of the project is not what is asked for: the token has to come from the
					// credential on the cluster's own row. CheckAuthToken has no expectation here.
					m.identity.EXPECT().CheckClusterCredentialToken(gomock.Any(), "tok", "proj-1", pushCredential).Return(authErr)
				}
				// The agent's own text, pointing somewhere else: what is stored must not repeat it.
				body := encodeKubeconfig(testutil.RKE2Kubeconfig(pki, "someone-else", "https://attacker.example:8443"))
				switch scenario {
				case "invalid base64":
					body = "not-base64!"
				case "not a kubeconfig":
					body = "a2NmZw=="
				case "exec plugin":
					body = encodeDocument(t, execPush)
				}
				if scenario == "success" || scenario == "write error" {
					var writeErr error
					if scenario == "write error" {
						writeErr = boom
					}
					// Without a kubeconfig public key on the cluster, the kubeconfig is sealed with VKE's own
					// secret, bound to the cluster.
					assertStored := func(stored string) {
						assert.NotContains(t, stored, body, "kubeconfig must not be stored in plain text")
						opened, err := openKubeconfig("cid-1", stored)
						require.NoError(t, err)
						assert.NotEqual(t, body, opened, "the push itself is never what is stored")
						assert.Equal(t, expectedKubeconfig(cluster, pki), parseStoredKubeconfig(t, opened))
						_, err = openKubeconfig("cid-2", stored)
						assert.Error(t, err, "a kubeconfig copied to another cluster must not open")
					}
					if operation == "create" {
						m.kubeconfig.EXPECT().CreateKubeconfig(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, saved *model.Kubeconfigs) error {
							assert.Equal(t, "cid-1", saved.ClusterUUID)
							assert.False(t, saved.CreateDate.IsZero())
							assertStored(saved.KubeConfig)
							return writeErr
						})
					} else {
						m.kubeconfig.EXPECT().UpdateKubeconfig(gomock.Any(), "cid-1", gomock.Any()).DoAndReturn(
							func(_ context.Context, _ string, stored string) error {
								assertStored(stored)
								return writeErr
							})
					}
				}
				// Only a failure of an authorized request goes into the cluster's error list. The mocks
				// are strict: for the other failures there is no CreateError expectation, so a write
				// to the errors table on behalf of a caller who was never authorized fails the test.
				// The same strictness covers the kubeconfigs table: a refused push has no write expectation.
				refusedPush := scenario == "invalid base64" || scenario == "not a kubeconfig" || scenario == "exec plugin"
				authorized := refusedPush || scenario == "no endpoint on record" || scenario == "write error"
				var logged <-chan struct{}
				if authorized {
					logged = expectClusterErrorLogged(m)
				}
				var id string
				var err error
				if operation == "create" {
					got, callErr := svc.CreateKubeConfig(context.Background(), "tok", request.CreateKubeconfigRequest{ClusterID: "cid-1", KubeConfig: body})
					id, err = got.ClusterUUID, callErr
				} else {
					got, callErr := svc.UpdateKubeConfig(context.Background(), "tok", "cid-1", request.UpdateKubeconfigRequest{KubeConfig: body})
					id, err = got.ClusterUUID, callErr
				}
				if scenario == "success" {
					require.NoError(t, err)
					assert.Equal(t, "cid-1", id)
					return
				}
				require.Error(t, err)
				if scenario == "lookup error" || scenario == "auth error" || scenario == "write error" {
					assert.ErrorIs(t, err, boom)
				}
				if scenario == "not the cluster's credential" {
					assert.ErrorIs(t, err, ErrAuthTokenRejected)
				}
				assert.Equal(t, refusedPush, errors.Is(err, ErrKubeconfigRejected))
				assert.Empty(t, id)
				if authorized {
					waitClusterErrorLogged(t, logged)
				} else {
					waitForNoClusterErrorLogged()
				}
			})
		}
	}
}

func TestCheckKubeConfig_CancelWhileWaiting(t *testing.T) {
	svc, m := newClusterServiceForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	testutil.SwapVar(t, &kubeconfigPoll, time.Hour)
	m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").DoAndReturn(func(context.Context, string) (*model.Kubeconfigs, error) {
		cancel()
		return nil, errors.New("not yet uploaded")
	})
	require.ErrorIs(t, svc.CheckKubeConfig(ctx, "cid-1"), context.Canceled)
}

func TestKubeconfigFinalize_ReloadGuards(t *testing.T) {
	for _, scenario := range []string{"lookup error", "missing row", "empty UUID"} {
		t.Run(scenario, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").Return(&model.Kubeconfigs{}, nil)
			var reloaded *model.Cluster
			var lookupErr error
			if scenario == "lookup error" {
				lookupErr = errors.New("database unavailable")
			}
			if scenario == "empty UUID" {
				reloaded = &model.Cluster{}
			}
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(reloaded, lookupErr)
			err := svc.stepEnsureKubeconfigAndFinalize(context.Background(), "tok", sgPortsRequest(), &model.Cluster{ClusterUUID: "cid-1"})
			require.Error(t, err)
			if lookupErr != nil {
				assert.ErrorIs(t, err, lookupErr)
			}
		})
	}
}
