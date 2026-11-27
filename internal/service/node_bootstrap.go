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
// No secret is ever written there: not the RKE2 join token, not the in-cluster application credential,
// not a Keystone token. There is no setting that brings any of them back.
//
// User data carries one sensitive value, a single-use token that expires in minutes. vke-agent trades it
// for the join secrets over the VKE API, over HTTPS, before anything else runs on the node; afterwards
// the user data is worthless. VKE stores only the token's SHA-256.

// Roles of a node bootstrap token: what the node redeeming it receives.
const (
	// nodeBootstrapRoleInit is the first master: the join token and the in-cluster application
	// credential it installs the cloud provider, autoscaler and cluster agent with.
	nodeBootstrapRoleInit = "init"
	// nodeBootstrapRoleJoin is every other node: the join token only.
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
// bootstrap token at ENDPOINT. The first master also authenticates the in-cluster application
// credential against ENVOY_ENDPOINT.
func checkNodeEndpoints(role string) error {
	if !isHTTPSURL(config.GlobalConfig.GetWebConfig().Endpoint) {
		return fmt.Errorf("%w: ENDPOINT, where nodes redeem their bootstrap token", ErrNodeEndpointNotHTTPS)
	}
	if role == nodeBootstrapRoleInit && !isHTTPSURL(config.GlobalConfig.GetEndpointsConfig().EnvoyEndpoint) {
		return fmt.Errorf("%w: ENVOY_ENDPOINT, where the first master authenticates the in-cluster credential", ErrNodeEndpointNotHTTPS)
	}
	return nil
}

// issueNodeBootstrapToken mints the token that goes into the user data of one new node and stores its
// hash. Call it once per node: a token is single-use.
func issueNodeBootstrapToken(ctx context.Context, repo repository.IRepository, clusterUUID, role string) (string, error) {
	if err := checkNodeEndpoints(role); err != nil {
		return "", err
	}
	token, err := newNodeBootstrapToken()
	if err != nil {
		return "", err
	}
	now := time.Now()
	err = repo.Secrets().PutBootstrapToken(ctx, &model.NodeBootstrapToken{
		ClusterUUID: clusterUUID,
		TokenHash:   nodeBootstrapTokenHash(token),
		Role:        role,
		ExpiresAt:   now.Add(config.GlobalConfig.GetNodeBootstrapConfig().TokenTTL),
		CreatedAt:   now,
	})
	if err != nil {
		return "", fmt.Errorf("store node bootstrap token: %w", err)
	}
	return token, nil
}

// RedeemNodeBootstrapToken hands a new node its join secrets in exchange for the single-use token from
// its user data. The token is consumed last, so a failure before that point leaves the node free to retry.
func (c *clusterService) RedeemNodeBootstrapToken(ctx context.Context, clusterID, token string) (resource.NodeBootstrapResponse, error) {
	entry := c.logger.WithField("clusterUUID", clusterID)
	reject := func(reason string) (resource.NodeBootstrapResponse, error) {
		entry.WithField("reason", reason).Warn("node bootstrap token rejected")
		return resource.NodeBootstrapResponse{}, ErrNodeBootstrapRejected
	}

	token = strings.TrimSpace(token)
	if clusterID == "" || len(token) != nodeBootstrapTokenBytes*2 {
		return reject("malformed")
	}

	row, err := c.repository.Secrets().GetBootstrapToken(ctx, clusterID, nodeBootstrapTokenHash(token))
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
	if row.Role != nodeBootstrapRoleInit && row.Role != nodeBootstrapRoleJoin {
		return reject("unknown role")
	}

	cluster, err := c.repository.Cluster().GetClusterByUUID(ctx, clusterID)
	if err != nil {
		entry.WithError(err).Error("node bootstrap: failed to get cluster")
		return resource.NodeBootstrapResponse{}, err
	}
	if cluster == nil || cluster.ClusterStatus == DeletingClusterStatus || cluster.ClusterStatus == DeletedClusterStatus {
		return reject("cluster is gone or being deleted")
	}

	var out resource.NodeBootstrapResponse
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
