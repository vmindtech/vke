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

// identityStub answers every token check with err and fails the test if a rejected caller gets VKE to
// create, delete or use an application credential.
type identityStub struct {
	t      *testing.T
	err    error
	checks atomic.Int32
}

func (i *identityStub) CheckAuthToken(context.Context, string, string) error {
	i.checks.Add(1)
	return i.err
}

func (i *identityStub) CreateApplicationCredential(context.Context, string, string) (resource.CreateApplicationCredentialResponse, error) {
	i.t.Error("application credential created for a rejected token")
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
}

func (r *repositoryStub) Cluster() repository.IClusterRepository       { return r.cluster }
func (r *repositoryStub) AuditLog() repository.IAuditLogRepository     { return r.audit }
func (r *repositoryStub) Kubeconfig() repository.IKubeconfigRepository { return r.kubeconfig }
func (r *repositoryStub) NodeGroups() repository.INodeGroupsRepository { return r.nodeGroups }
func (r *repositoryStub) Resources() repository.IResourcesRepository   { return r.resources }
func (r *repositoryStub) Error() repository.IErrorRepository           { return r.errs }
func (r *repositoryStub) Jobs() repository.IJobsRepository             { return r.jobs }
func (r *repositoryStub) StartDBTransaction(context.Context) (*gorm.DB, error) {
	return nil, fmt.Errorf("transaction started for a rejected token")
}
func (r *repositoryStub) CommitDBTransaction(*gorm.DB) error {
	return fmt.Errorf("transaction committed for a rejected token")
}

// newRejectingApp wires the real handlers and services the way di.go does. The only thing a request may do
// before its token is checked is look the cluster up; every other repository method, every OpenStack and
// Cloudflare call has no expectation, so reaching one fails the test.
func newRejectingApp(t *testing.T, identity *identityStub) *fiber.App {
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

	repo := &repositoryStub{
		cluster:    clusters,
		audit:      repomocks.NewMockIAuditLogRepository(ctrl),
		kubeconfig: repomocks.NewMockIKubeconfigRepository(ctrl),
		nodeGroups: repomocks.NewMockINodeGroupsRepository(ctrl),
		resources:  repomocks.NewMockIResourcesRepository(ctrl),
		errs:       &errorSink{},
		jobs:       repomocks.NewMockIJobsRepository(ctrl),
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
	return app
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
			app := newRejectingApp(t, identity)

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

// The two public routes stay public, and the list above names nothing that is not registered.
func TestRoutes_PublicRoutesAnswerWithoutToken(t *testing.T) {
	testutil.SetConfig(t, map[string]any{"APP_NAME": "vke"})
	app := newRejectingApp(t, &identityStub{t: t, err: rejected(service.ErrAuthTokenNotAccepted)})

	registered := map[string]bool{}
	for _, r := range app.GetRoutes(true) {
		registered[r.Path] = true
	}
	for path := range publicRoutes {
		require.True(t, registered[path], "public route %s is not registered", path)
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode, path)
	}
}
