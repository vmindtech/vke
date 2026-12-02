package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm"

	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/repository"
)

// How a new node gets what it needs to join its cluster.
//
// Nova keeps a server's user data for the life of the instance and serves it from the metadata service
// to anything on the node that asks, so whatever is written there has to be assumed readable later.
// User data therefore says as little as it can: where VKE is, which vke-agent release to run, and a
// single-use token that expires in minutes. It names neither the cluster nor the node's part in it, and
// no secret is ever written there: not the RKE2 join token, not the in-cluster application credential,
// not a Keystone token. There is no setting that brings any of them back.
//
// vke-agent trades the token for everything else over the VKE API, over HTTPS, before anything else runs
// on the node; afterwards the user data is worthless. VKE stores only the token's SHA-256, next to what
// the node is to be told about itself.

// Roles of a node bootstrap token: what the node redeeming it receives.
const (
	// nodeBootstrapRoleInit is the first master: the join token, the in-cluster application credential
	// and what it needs to register the cluster with VKE and install the cloud provider, autoscaler and
	// cluster agent.
	nodeBootstrapRoleInit = "init"
	// nodeBootstrapRoleJoin is every other node: the join token and how to join, nothing about the
	// cluster beyond the address it registers with.
	nodeBootstrapRoleJoin = "join"
)

// nodeBootstrapTokenBytes of randomness per token; it travels hex-encoded.
const nodeBootstrapTokenBytes = 32

// ErrNodeBootstrapRejected means the bootstrap token is unknown, expired, already used, or belongs to a
// cluster that is being deleted. The reasons are deliberately not told apart to the caller.
var ErrNodeBootstrapRejected = errors.New("node bootstrap token rejected")

// ErrNodeEndpointNotHTTPS means a URL that new nodes send secrets to is not an https URL. No node is
// created in that case: vke-agent refuses such a URL, and the node would never join.
var ErrNodeEndpointNotHTTPS = errors.New("node endpoint is not an https URL")

// ErrInvalidNodeBootstrapSpec means VKE was about to start a node without saying what it is.
var ErrInvalidNodeBootstrapSpec = errors.New("node bootstrap needs the node's RKE2 role and the cluster API address")

// nodeBootstrapSpec is what a node is told about itself when it redeems its token. It is decided when
// the node's server is requested and kept with the token: the request that comes back carries the token
// and nothing else, so nothing but the token ties it to the node group the server was created for.
type nodeBootstrapSpec struct {
	// AgentType is the RKE2 role the node starts as: MasterServerType or WorkerServerType.
	AgentType string
	// KubeVersion is the RKE2 version the node installs.
	KubeVersion string
	// ServerAddress is the cluster API address the node registers with.
	ServerAddress string
	// Labels and Taints are comma-separated, the way RKE2 takes them.
	Labels string
	Taints string
}

// check refuses a node its agent could not set up as meant. The values are written into the node's RKE2
// configuration and handed to the RKE2 installer; see node_values.go.
func (n nodeBootstrapSpec) check() error {
	if n.AgentType != MasterServerType && n.AgentType != WorkerServerType {
		return ErrInvalidNodeBootstrapSpec
	}
	if strings.TrimSpace(n.ServerAddress) == "" {
		return ErrInvalidNodeBootstrapSpec
	}
	if !safeKubernetesVersion(n.KubeVersion) {
		return ErrInvalidKubernetesVersion
	}
	if !safeNodeValues(n.ServerAddress, n.Labels, n.Taints) {
		return ErrInvalidNodeValue
	}
	return nil
}

func nodeBootstrapTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newNodeBootstrapToken() (string, error) {
	b := make([]byte, nodeBootstrapTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate node bootstrap token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func isHTTPSURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// checkNodeEndpoints verifies the URLs a node of this role sends secrets to. Every node redeems its
// bootstrap token at VKE_API_ENDPOINT. The first master also authenticates the in-cluster application
// credential against Keystone, at IDENTITY_ENDPOINT: the address VKE itself uses.
func checkNodeEndpoints(role string) error {
	if !isHTTPSURL(config.GlobalConfig.GetWebConfig().Endpoint) {
		return fmt.Errorf("%w: VKE_API_ENDPOINT, where nodes redeem their bootstrap token", ErrNodeEndpointNotHTTPS)
	}
	if role == nodeBootstrapRoleInit && !isHTTPSURL(config.GlobalConfig.GetEndpointsConfig().IdentityEndpoint) {
		return fmt.Errorf("%w: IDENTITY_ENDPOINT, where the first master authenticates the in-cluster credential", ErrNodeEndpointNotHTTPS)
	}
	return nil
}

// nodeCloudAuthURL is the Keystone address the first master is told: the identity API root with its
// version, the form vke-agent and the components it installs take. It is IDENTITY_ENDPOINT, so that
// address has to be reachable from the nodes of a cluster as well as from VKE.
func nodeCloudAuthURL() string {
	return strings.TrimRight(strings.TrimSpace(config.GlobalConfig.GetEndpointsConfig().IdentityEndpoint), "/") + "/v3/"
}

// issueNodeBootstrapToken mints the token that goes into the user data of one new node and stores its
// hash together with what the node is. Call it once per node: a token is single-use.
func issueNodeBootstrapToken(ctx context.Context, repo repository.IRepository, clusterUUID, role string, node nodeBootstrapSpec) (string, error) {
	if err := checkNodeEndpoints(role); err != nil {
		return "", err
	}
	// Before the server exists: a node is never started with a value its agent could misread.
	if err := node.check(); err != nil {
		return "", err
	}
	token, err := newNodeBootstrapToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	err = repo.Secrets().PutBootstrapToken(ctx, &model.NodeBootstrapToken{
		ClusterUUID:   clusterUUID,
		TokenHash:     nodeBootstrapTokenHash(token),
		Role:          role,
		AgentType:     node.AgentType,
		KubeVersion:   node.KubeVersion,
		ServerAddress: node.ServerAddress,
		NodeLabels:    node.Labels,
		NodeTaints:    node.Taints,
		ExpiresAt:     now.Add(config.GlobalConfig.GetNodeBootstrapConfig().TokenTTL),
		CreatedAt:     now,
	})
	if err != nil {
		return "", fmt.Errorf("store node bootstrap token: %w", err)
	}
	return token, nil
}

// RedeemNodeBootstrapToken hands a new node what it needs to join its cluster in exchange for the
// single-use token from its user data. The token is all the node presents: its hash finds the row, and
// the row says which cluster the node belongs to and what it is. The token is consumed last, so a
// failure before that point leaves the node free to retry.
func (c *clusterService) RedeemNodeBootstrapToken(ctx context.Context, token string) (resource.NodeBootstrapResponse, error) {
	entry := logrus.NewEntry(c.logger)
	reject := func(reason string) (resource.NodeBootstrapResponse, error) {
		entry.WithField("reason", reason).Warn("node bootstrap token rejected")
		return resource.NodeBootstrapResponse{}, ErrNodeBootstrapRejected
	}

	token = strings.TrimSpace(token)
	if len(token) != nodeBootstrapTokenBytes*2 {
		return reject("malformed")
	}

	row, err := c.repository.Secrets().GetBootstrapTokenByHash(ctx, nodeBootstrapTokenHash(token))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return reject("unknown, expired or already used")
		}
		entry.WithError(err).Error("node bootstrap: failed to look up token")
		return resource.NodeBootstrapResponse{}, err
	}
	if row == nil || !row.ExpiresAt.After(time.Now()) {
		return reject("unknown, expired or already used")
	}
	entry = entry.WithField("clusterUUID", row.ClusterUUID)
	if row.Role != nodeBootstrapRoleInit && row.Role != nodeBootstrapRoleJoin {
		return reject("unknown role")
	}

	node := nodeBootstrapSpec{
		AgentType:     row.AgentType,
		KubeVersion:   row.KubeVersion,
		ServerAddress: row.ServerAddress,
		Labels:        row.NodeLabels,
		Taints:        row.NodeTaints,
	}
	if err := node.check(); err != nil {
		// The last point before the values leave VKE. A row that does not pass was written by a build
		// that did not describe the node, or was changed since; no retry can make it usable.
		entry.WithError(err).Error("node bootstrap: the token's node description is not usable")
		return resource.NodeBootstrapResponse{}, ErrNodeBootstrapRejected
	}

	cluster, err := c.repository.Cluster().GetClusterByUUID(ctx, row.ClusterUUID)
	if err != nil {
		entry.WithError(err).Error("node bootstrap: failed to get cluster")
		return resource.NodeBootstrapResponse{}, err
	}
	if cluster == nil || cluster.ClusterStatus == DeletingClusterStatus || cluster.ClusterStatus == DeletedClusterStatus {
		return reject("cluster is gone or being deleted")
	}

	out := resource.NodeBootstrapResponse{
		Initialize:    row.Role == nodeBootstrapRoleInit,
		RKE2AgentType: node.AgentType,
		ServerAddress: node.ServerAddress,
		KubeVersion:   node.KubeVersion,
		NodeLabels:    node.Labels,
		NodeTaints:    node.Taints,
	}
	out.RKE2Token, err = openClusterToken(cluster.ClusterUUID, sealPurposeRegisterToken, cluster.ClusterRegisterToken)
	if err != nil {
		entry.WithError(err).Error("node bootstrap: failed to open cluster register token")
		return resource.NodeBootstrapResponse{}, fmt.Errorf("open cluster register token: %w", err)
	}
	if out.RKE2Token == "" {
		entry.Error("node bootstrap: cluster has no register token")
		return resource.NodeBootstrapResponse{}, fmt.Errorf("cluster has no register token")
	}

	if row.Role == nodeBootstrapRoleInit {
		secret, err := c.clusterCredentialSecret(ctx, cluster)
		if err != nil {
			if errors.Is(err, ErrNoStagedCredential) {
				// The in-cluster credential is only held while the cluster is being created.
				return reject("in-cluster credential is no longer staged")
			}
			entry.WithError(err).Error("node bootstrap: failed to load in-cluster credential")
			return resource.NodeBootstrapResponse{}, err
		}
		out.ApplicationCredentialID = cluster.ApplicationCredentialID
		out.ApplicationCredentialSecret = secret

		// Only the first master registers the cluster with VKE and installs its components, so it is the
		// only node told which cluster this is and what to install.
		agent := config.GlobalConfig.GetVkeAgentConfig()
		out.ClusterName = cluster.ClusterName
		out.ClusterUUID = cluster.ClusterUUID
		out.ProjectUUID = cluster.ClusterProjectUUID
		out.CloudAuthURL = nodeCloudAuthURL()
		out.ClusterAutoscalerVersion = agent.ClusterAutoscalerVersion
		out.CloudProviderVkeVersion = agent.CloudProviderVkeVersion
		out.ClusterAgentVersion = agent.ClusterAgentVersion
		out.LoadBalancerFloatingNetworkID = config.GlobalConfig.GetPublicNetworkIDConfig().PublicNetworkID
	}

	consumed, err := c.repository.Secrets().ConsumeBootstrapToken(ctx, row.ID)
	if err != nil {
		entry.WithError(err).Error("node bootstrap: failed to consume token")
		return resource.NodeBootstrapResponse{}, err
	}
	if !consumed {
		// Two requests raced for the same token; only the one that deleted the row is served.
		return reject("already used")
	}

	entry.WithFields(logrus.Fields{"role": row.Role}).Info("node bootstrap token redeemed")
	return out, nil
}
