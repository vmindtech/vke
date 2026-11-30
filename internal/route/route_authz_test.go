package route_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/handler"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/repository"
	repomocks "github.com/vmindtech/vke/internal/repository/mocks"
	"github.com/vmindtech/vke/internal/route"
	"github.com/vmindtech/vke/internal/service"
	servicemocks "github.com/vmindtech/vke/internal/service/mocks"
	"github.com/vmindtech/vke/internal/testutil"
)

// publicRoutes are the only routes that may answer without a token. A new route is covered by the test
// below the moment it is registered; it has to check the caller's token or be listed here on purpose.
var publicRoutes = map[string]bool{
	"/api/v1/":             true, // app name and version
	"/api/v1/cluster-info": true, // static placeholder, no cluster data
}

// nodeTokenRoutes identify the caller by something other than a Keystone token: a starting node presents the
// single-use bootstrap token VKE issued for it (X-Bootstrap-Token). A Keystone token is not a credential
// there at all, so these routes answer 401 to one whoever it belongs to.
var nodeTokenRoutes = map[string]bool{
	"/api/v1/cluster/:cluster_id/bootstrap": true,
}

// identityStub answers every token check with err and fails the test if a rejected caller gets VKE to
// create, delete or use an application credential.
type identityStub struct {
	t   *testing.T
	err error
	// clusterCredentialErr is the answer to the stricter check when err is nil: the caller is a member of
	// the project, and this says whether its token is the cluster's own credential as well.
	clusterCredentialErr error
	checks               atomic.Int32

	mu sync.Mutex
	// credentials are the application credential ids the stricter check was asked about.
	credentials []string
}

func (i *identityStub) CheckAuthToken(context.Context, string, string) error {
	i.checks.Add(1)
	return i.err
}

func (i *identityStub) CheckClusterCredentialToken(_ context.Context, _, _, applicationCredentialID string) error {
	i.checks.Add(1)
	i.mu.Lock()
	i.credentials = append(i.credentials, applicationCredentialID)
	i.mu.Unlock()
	if i.err != nil {
		return i.err
	}
	return i.clusterCredentialErr
}

func (i *identityStub) askedCredentials() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.credentials...)
}

func (i *identityStub) CreateApplicationCredential(context.Context, string, string) (resource.CreateApplicationCredentialResponse, error) {
	i.t.Error("application credential created for a rejected token")
	return resource.CreateApplicationCredentialResponse{}, i.err
}

func (i *identityStub) CreateExpiringApplicationCredential(context.Context, string, string, string, time.Time) (resource.CreateApplicationCredentialResponse, error) {
	i.t.Error("expiring application credential created for a rejected token")
	return resource.CreateApplicationCredentialResponse{}, i.err
}

func (i *identityStub) DeleteApplicationCredential(context.Context, string, string) error {
	i.t.Error("application credential deleted for a rejected token")
	return i.err
}

func (i *identityStub) AuthenticateWithApplicationCredential(context.Context, string, string) (string, error) {
	i.t.Error("cluster credential used for a rejected token")
	return "", i.err
}

// errorSink stands in for the errors table. Services write to it from a goroutine that may outlive the
// request, so it must not be a gomock (which would touch testing.T after the test returned).
type errorSink struct {
	mu   sync.Mutex
	rows []*model.Error
}

func (e *errorSink) CreateError(_ context.Context, row *model.Error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rows = append(e.rows, row)
	return nil
}

func (e *errorSink) GetErrorsByClusterUUID(context.Context, string) ([]model.Error, error) {
	return nil, fmt.Errorf("errors table read for a rejected token")
}

type repositoryStub struct {
	cluster    repository.IClusterRepository
	audit      repository.IAuditLogRepository
	kubeconfig repository.IKubeconfigRepository
	nodeGroups repository.INodeGroupsRepository
	resources  repository.IResourcesRepository
	errs       repository.IErrorRepository
	jobs       repository.IJobsRepository
	secrets    repository.ISecretsRepository
}

func (r *repositoryStub) Cluster() repository.IClusterRepository       { return r.cluster }
func (r *repositoryStub) AuditLog() repository.IAuditLogRepository     { return r.audit }
func (r *repositoryStub) Kubeconfig() repository.IKubeconfigRepository { return r.kubeconfig }
func (r *repositoryStub) NodeGroups() repository.INodeGroupsRepository { return r.nodeGroups }
func (r *repositoryStub) Resources() repository.IResourcesRepository   { return r.resources }
func (r *repositoryStub) Error() repository.IErrorRepository           { return r.errs }
func (r *repositoryStub) Jobs() repository.IJobsRepository             { return r.jobs }
func (r *repositoryStub) Secrets() repository.ISecretsRepository       { return r.secrets }
func (r *repositoryStub) StartDBTransaction(context.Context) (*gorm.DB, error) {
	return nil, fmt.Errorf("transaction started for a rejected token")
}
func (r *repositoryStub) CommitDBTransaction(*gorm.DB) error {
	return fmt.Errorf("transaction committed for a rejected token")
}

// newRejectingApp wires the real handlers and services the way di.go does. The only thing a request may do
// before its token is checked is look the cluster up; every other repository method, every OpenStack and
// Cloudflare call has no expectation, so reaching one fails the test.
func newRejectingApp(t *testing.T, identity *identityStub) (*fiber.App, *repomocks.MockISecretsRepository) {
	t.Helper()
	ctrl := gomock.NewController(t)

	openstack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("OpenStack reached for a rejected token: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(openstack.Close)
	testutil.SetConfig(t, map[string]any{
		"IDENTITY_ENDPOINT": openstack.URL, "COMPUTE_ENDPOINT": openstack.URL, "NETWORK_ENDPOINT": openstack.URL,
		"LOAD_BALANCER_ENDPOINT": openstack.URL, "BLOCK_STORAGE_ENDPOINT": openstack.URL,
		"OPENSTACK_USER_OR_MEMBER_ROLE": "member", "VKE_ENCRYPTION_KEY": "route-test-key",
	})

	clusters := repomocks.NewMockIClusterRepository(ctrl)
	clusters.EXPECT().GetClusterByUUID(gomock.Any(), gomock.Any()).Return(&model.Cluster{
		ClusterUUID: "cid-1", ClusterProjectUUID: "p1", ClusterName: "demo", ClusterStatus: service.ActiveClusterStatus,
		ClusterSubnets: datatypes.JSON(`["subnet-1"]`), ApplicationCredentialID: "ac-1",
	}, nil).AnyTimes()

	secrets := repomocks.NewMockISecretsRepository(ctrl)
	repo := &repositoryStub{
		cluster:    clusters,
		audit:      repomocks.NewMockIAuditLogRepository(ctrl),
		kubeconfig: repomocks.NewMockIKubeconfigRepository(ctrl),
		nodeGroups: repomocks.NewMockINodeGroupsRepository(ctrl),
		resources:  repomocks.NewMockIResourcesRepository(ctrl),
		errs:       &errorSink{},
		jobs:       repomocks.NewMockIJobsRepository(ctrl),
		secrets:    secrets,
	}

	logger := testutil.NopLogger()
	network := servicemocks.NewMockINetworkService(ctrl)
	compute := service.NewComputeService(logger, identity, repo)
	nodeGroups := service.NewNodeGroupsService(logger, repo, identity, compute, network)
	cluster := service.NewClusterService(logger, servicemocks.NewMockICloudflareService(ctrl),
		servicemocks.NewMockILoadbalancerService(ctrl), network, compute, nodeGroups, identity, repo)
	appService := service.NewAppService(logger, repo, cluster, compute, nodeGroups)

	app := fiber.New()
	route.NewRoute(handler.NewAppHandler(appService)).SetupRoutes(&route.AppContext{App: app})
	return app, secrets
}

// requestBody satisfies every body parser and validation that runs before a handler asks for the token.
const requestBody = `{
	"clusterName": "demo", "projectId": "p1", "kubernetesVersion": "v1.30.0", "nodeKeyPairName": "kp",
	"clusterApiAccess": "public", "subnetIds": ["subnet-1"], "workerNodeGroupMinSize": 1, "workerNodeGroupMaxSize": 2,
	"workerInstanceFlavorUUID": "flavor-w", "masterInstanceFlavorUUID": "flavor-m", "workerDiskSizeGB": 30, "allowedCIDRs": ["0.0.0.0/0"],
	"clusterId": "cid-1", "kubeconfig": "a3ViZWNvbmZpZw==",
	"cluster_name": "demo", "cluster_status": "Active", "cluster_api_access": "public",
	"nodeGroupName": "pool", "nodeFlavorUUID": "flavor-w", "nodeDiskSize": 30, "nodeGroupMinSize": 1, "nodeGroupMaxSize": 2,
	"minNodes": 1, "maxNodes": 2
}`

func requestFor(r fiber.Route, token string) *http.Request {
	path := strings.NewReplacer(
		":cluster_id", "cid-1", ":nodegroup_id", "ng-1", ":project_id", "p1", ":id", "srv-1",
	).Replace(r.Path)
	req := httptest.NewRequest(r.Method, path, strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Auth-Token", token)
	}
	return req
}

func rejected(reason error) error {
	return fmt.Errorf("%w: %w: route test", service.ErrAuthTokenRejected, reason)
}

// Every registered route, called by someone who is not a member of the cluster's project: the answer is
// 401 or 403 and nothing behind the token check is read, changed or sent to OpenStack. The routes come from
// the router itself, so an endpoint added later is held to the same rule without touching this test.
func TestRoutes_RejectedTokenIsRefusedOnEveryRoute(t *testing.T) {
	for _, tc := range []struct {
		name        string
		token       string
		identityErr error
		wantStatus  int
	}{
		{"no token", "", rejected(service.ErrAuthTokenNotAccepted), http.StatusUnauthorized},
		{"token keystone does not accept", "expired", rejected(service.ErrAuthTokenNotAccepted), http.StatusUnauthorized},
		{"token scoped to another project", "other-project", rejected(service.ErrAuthTokenProjectMismatch), http.StatusForbidden},
		{"user without the member role", "reader", rejected(service.ErrAuthTokenNotProjectMember), http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := &identityStub{t: t, err: tc.identityErr}
			app, _ := newRejectingApp(t, identity)

			protected := 0
			for _, r := range app.GetRoutes(true) {
				if publicRoutes[r.Path] {
					continue
				}
				protected++
				before := identity.checks.Load()

				resp, err := app.Test(requestFor(r, tc.token))
				require.NoError(t, err, "%s %s", r.Method, r.Path)
				_ = resp.Body.Close()

				if nodeTokenRoutes[r.Path] {
					assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s %s", r.Method, r.Path)
					assert.Equal(t, before, identity.checks.Load(), "%s %s treated a Keystone token as a credential", r.Method, r.Path)
					continue
				}
				assert.Equal(t, tc.wantStatus, resp.StatusCode, "%s %s", r.Method, r.Path)
				if tc.token != "" {
					assert.Greater(t, identity.checks.Load(), before, "%s %s answered without checking the token", r.Method, r.Path)
				}
			}
			// Guards the loop itself: a router change that hides the routes would make this test pass vacuously.
			assert.GreaterOrEqual(t, protected, 18, "expected every cluster, kubeconfig and node group route")
		})
	}
}

// A member of the project is not enough to store a cluster's kubeconfig: the file is what everyone else
// later runs kubectl with, so only the cluster's own credential may write it. The routes come from the
// router, so a kubeconfig write route added later is held to this without touching the test.
func TestRoutes_KubeconfigWritesNeedTheClustersOwnCredential(t *testing.T) {
	identity := &identityStub{t: t, clusterCredentialErr: rejected(service.ErrAuthTokenNotClusterCredential)}
	// The kubeconfigs table is a strict mock without expectations: a write fails the test.
	app, _ := newRejectingApp(t, identity)

	writes := 0
	for _, r := range app.GetRoutes(true) {
		if !strings.Contains(r.Path, "/kubeconfig") || r.Method == http.MethodGet || r.Method == http.MethodHead {
			continue
		}
		writes++
		before := len(identity.askedCredentials())

		resp, err := app.Test(requestFor(r, "member-token"))
		require.NoError(t, err, "%s %s", r.Method, r.Path)
		_ = resp.Body.Close()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s %s", r.Method, r.Path)
		asked := identity.askedCredentials()
		if assert.Greater(t, len(asked), before, "%s %s accepted a project member without asking for the cluster's credential", r.Method, r.Path) {
			assert.Equal(t, "ac-1", asked[len(asked)-1], "%s %s must ask for the credential on the cluster's own row", r.Method, r.Path)
		}
	}
	assert.GreaterOrEqual(t, writes, 2, "expected the create and the update route of the kubeconfig")
}

// The two public routes stay public, and the list above names nothing that is not registered.
func TestRoutes_PublicRoutesAnswerWithoutToken(t *testing.T) {
	testutil.SetConfig(t, map[string]any{"APP_NAME": "vke"})
	app, _ := newRejectingApp(t, &identityStub{t: t, err: rejected(service.ErrAuthTokenNotAccepted)})

	registered := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		registered[r.Path] = true
	}
	for path := range nodeTokenRoutes {
		require.True(t, registered[path], "node token route %s is not registered", path)
	}
	for path := range publicRoutes {
		require.True(t, registered[path], "public route %s is not registered", path)
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode, path)
	}
}

// The bootstrap route hands a starting node the cluster's join token (and the first master its cloud
// credential), so its single-use token is the whole gate: a token VKE did not issue is refused, nothing is
// consumed or handed out, and a Keystone token sent along with it does not help.
func TestRoutes_NodeBootstrapRefusesTokensItDidNotIssue(t *testing.T) {
	for name, bootstrapToken := range map[string]string{
		"malformed":   "not-a-bootstrap-token",
		"well-formed": strings.Repeat("ab", 32),
	} {
		t.Run(name, func(t *testing.T) {
			identity := &identityStub{t: t, err: nil} // even a Keystone token that would be accepted elsewhere
			app, secrets := newRejectingApp(t, identity)
			// The lookup is the only thing allowed to happen; ConsumeBootstrapToken has no expectation.
			secrets.EXPECT().GetBootstrapToken(gomock.Any(), "cid-1", gomock.Any()).Return(nil, gorm.ErrRecordNotFound).AnyTimes()

			req := httptest.NewRequest(http.MethodPost, "/api/v1/cluster/cid-1/bootstrap", nil)
			req.Header.Set("X-Bootstrap-Token", bootstrapToken)
			req.Header.Set("X-Auth-Token", "member-token")
			resp, err := app.Test(req)
			require.NoError(t, err)
			_ = resp.Body.Close()

			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
			assert.Zero(t, identity.checks.Load(), "a Keystone token must play no part in node bootstrap")
		})
	}
}
