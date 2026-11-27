package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
//
// Inline (default): user data carries the RKE2 join token; the first master's also carries the in-cluster
// application credential and a Keystone token for its kubeconfig push.
//
// Bootstrap token (NODE_BOOTSTRAP_TOKEN_ENABLED): user data carries only a single-use token that expires
// in minutes. vke-agent trades it for those values over the VKE API before anything else runs on the
// node; afterwards the user data is worthless. VKE stores only the token's SHA-256.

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

// nodeUserDataSecrets are the sensitive values a node's user data can carry.
type nodeUserDataSecrets struct {
	RKE2Token                   string
	AuthToken                   string
	ApplicationCredentialID     string
	ApplicationCredentialSecret string
	// BootstrapToken replaces all of the above when bootstrap tokens are enabled.
	BootstrapToken string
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

// nodeUserDataSecretsFor returns what the user data of one new node carries. Call it once per node: a
// bootstrap token is single-use.
func nodeUserDataSecretsFor(ctx context.Context, repo repository.IRepository, clusterUUID, role string, inline nodeUserDataSecrets) (nodeUserDataSecrets, error) {
	cfg := config.GlobalConfig.GetNodeBootstrapConfig()
	if !cfg.TokenEnabled {
		if role != nodeBootstrapRoleInit {
			// Only the first master pushes the kubeconfig and installs the in-cluster components;
			// vke-agent ignores these values on every other node.
			return nodeUserDataSecrets{RKE2Token: inline.RKE2Token}, nil
		}
		return inline, nil
	}

	token, err := newNodeBootstrapToken()
	if err != nil {
		return nodeUserDataSecrets{}, err
	}
	now := time.Now()
	err = repo.Secrets().PutBootstrapToken(ctx, &model.NodeBootstrapToken{
		ClusterUUID: clusterUUID,
		TokenHash:   nodeBootstrapTokenHash(token),
		Role:        role,
		ExpiresAt:   now.Add(cfg.TokenTTL),
		CreatedAt:   now,
	})
	if err != nil {
		return nodeUserDataSecrets{}, fmt.Errorf("store node bootstrap token: %w", err)
	}
	return nodeUserDataSecrets{BootstrapToken: token}, nil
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
