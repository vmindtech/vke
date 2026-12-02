package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm"

	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/pkg/utils"
)

// Purposes of the short-lived credentials staged in cluster_secrets. VKE keeps no standing credential
// for a customer project: each one is minted from the caller's token for a single operation, expires in
// Keystone on its own, and its staged copy is deleted when the operation ends.
const (
	// SecretPurposeProvision is the credential the worker builds the cluster with.
	SecretPurposeProvision = "provision_credential"
	// SecretPurposeCluster is the in-cluster credential (cloud provider, autoscaler), staged only until
	// the nodes that carry it have been created.
	SecretPurposeCluster = "cluster_credential"
	// SecretPurposeDelete is the credential the worker deletes the cluster with.
	SecretPurposeDelete = "delete_credential"
)

// Purposes that bind other sealed values to their cluster (see sealForCluster).
const (
	sealPurposeKubeconfig    = "kubeconfig"
	sealPurposeRegisterToken = "register_token"
	sealPurposeAgentToken    = "agent_token"
)

// resources.resource_type values for the Keystone application credentials created for a cluster.
const (
	resAppCredential          = "application_credential"
	resAppCredentialProvision = "app_credential_provision"
	resAppCredentialDelete    = "app_credential_delete"
)

// ErrNoStagedCredential means the operation's credential is not staged: it expired, was scrubbed, or was
// never issued. The caller has to authorize the operation again.
var ErrNoStagedCredential = errors.New("no staged credential for this operation")

// ErrKubeconfigNotStored means the cluster's row exists but holds no kubeconfig (it was removed).
var ErrKubeconfigNotStored = errors.New("no kubeconfig is stored for this cluster")

func sealingKey() ([]byte, error) {
	encKey := config.GlobalConfig.GetEncryptionConfig().Key
	if encKey == "" {
		return nil, fmt.Errorf("VKE_ENCRYPTION_KEY must be set")
	}
	return utils.DeriveKeySHA256(encKey), nil
}

// sealForCluster encrypts a value so that it only opens for the same cluster and purpose: a ciphertext
// copied onto another cluster's row, or into another column, fails authentication.
func sealForCluster(clusterUUID, purpose, plaintext string) (string, error) {
	key, err := sealingKey()
	if err != nil {
		return "", err
	}
	return utils.SealAESGCM(key, plaintext, sealAAD(clusterUUID, purpose))
}

func openForCluster(clusterUUID, purpose, sealed string) (string, error) {
	key, err := sealingKey()
	if err != nil {
		return "", err
	}
	return utils.OpenAESGCM(key, sealed, sealAAD(clusterUUID, purpose))
}

func sealAAD(clusterUUID, purpose string) string {
	return "vke|" + purpose + "|" + clusterUUID
}

// openClusterToken returns a cluster token column in plain text. Rows written before sealing existed
// hold the token as-is; those are returned unchanged.
func openClusterToken(clusterUUID, purpose, stored string) (string, error) {
	if !utils.IsSealed(stored) {
		return stored, nil
	}
	return openForCluster(clusterUUID, purpose, stored)
}

func provisionCredentialName(clusterUUID string) string {
	return fmt.Sprintf("vke-provision-%s", clusterUUID)
}

// deleteCredentialName is unique per issue: a delete can be authorized again after its credential expired,
// and Keystone rejects a second credential with the same name for the same user.
func deleteCredentialName(clusterUUID string) (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate delete credential name: %w", err)
	}
	return fmt.Sprintf("vke-delete-%s-%s", clusterUUID, hex.EncodeToString(b)), nil
}

// stageCredential seals an application credential secret and stores it until expiresAt.
func (c *clusterService) stageCredential(ctx context.Context, clusterUUID, purpose, credentialID, secret string, expiresAt time.Time) error {
	sealed, err := sealForCluster(clusterUUID, purpose, secret)
	if err != nil {
		return err
	}
	return c.repository.Secrets().PutSecret(ctx, &model.ClusterSecret{
		ClusterUUID:  clusterUUID,
		Purpose:      purpose,
		CredentialID: credentialID,
		SecretEnc:    sealed,
		ExpiresAt:    expiresAt,
		CreatedAt:    time.Now(),
	})
}

// loadStagedCredential returns the staged credential for the purpose, or ErrNoStagedCredential.
func (c *clusterService) loadStagedCredential(ctx context.Context, clusterUUID, purpose string) (credentialID, secret string, err error) {
	row, err := c.repository.Secrets().GetSecret(ctx, clusterUUID, purpose)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", fmt.Errorf("%w (%s)", ErrNoStagedCredential, purpose)
		}
		return "", "", err
	}
	if row == nil || !row.ExpiresAt.After(time.Now()) {
		return "", "", fmt.Errorf("%w (%s)", ErrNoStagedCredential, purpose)
	}
	secret, err = openForCluster(clusterUUID, purpose, row.SecretEnc)
	if err != nil {
		// Unreadable (wrong key, or a row that was not sealed for this cluster and purpose): unusable.
		return "", "", fmt.Errorf("%w (%s): %w", ErrNoStagedCredential, purpose, err)
	}
	return row.CredentialID, secret, nil
}

// legacyCredentialSecret decrypts clusters.application_credential_secret_enc, the standing copy that
// clusters created by older builds carry until their create or delete finishes.
func legacyCredentialSecret(cluster *model.Cluster) (string, error) {
	key, err := sealingKey()
	if err != nil {
		return "", err
	}
	return utils.DecryptAESGCM(key, cluster.ApplicationCredentialSecretEnc)
}

func hasLegacyCredentialSecret(cluster *model.Cluster) bool {
	return strings.TrimSpace(cluster.ApplicationCredentialSecretEnc) != ""
}

// provisionCredential returns the credential the worker creates the cluster's resources with.
func (c *clusterService) provisionCredential(ctx context.Context, cluster *model.Cluster) (credentialID, secret string, err error) {
	if hasLegacyCredentialSecret(cluster) {
		secret, err = legacyCredentialSecret(cluster)
		return cluster.ApplicationCredentialID, secret, err
	}
	return c.loadStagedCredential(ctx, cluster.ClusterUUID, SecretPurposeProvision)
}

// clusterCredentialSecret returns the in-cluster credential's secret for the first master, which receives
// it in its user data or, with bootstrap tokens, from the bootstrap endpoint. It is available only while
// the cluster is being created.
func (c *clusterService) clusterCredentialSecret(ctx context.Context, cluster *model.Cluster) (string, error) {
	if hasLegacyCredentialSecret(cluster) {
		return legacyCredentialSecret(cluster)
	}
	_, secret, err := c.loadStagedCredential(ctx, cluster.ClusterUUID, SecretPurposeCluster)
	return secret, err
}

// scrubCreateSecrets removes every copy of the create-time credentials VKE holds. After this the
// in-cluster credential lives only inside the cluster, and the provision credential expires in Keystone.
func (c *clusterService) scrubCreateSecrets(ctx context.Context, cluster *model.Cluster) {
	entry := c.logger.WithField("clusterUUID", cluster.ClusterUUID)
	if hasLegacyCredentialSecret(cluster) {
		if err := c.repository.Cluster().ClearApplicationCredentialSecret(ctx, cluster.ClusterUUID); err != nil {
			entry.WithError(err).Warn("failed to clear stored application credential secret")
		}
		return
	}
	if err := c.repository.Secrets().DeleteSecrets(ctx, cluster.ClusterUUID, SecretPurposeProvision, SecretPurposeCluster); err != nil {
		entry.WithError(err).Warn("failed to delete staged create credentials; they expire on their own")
	}
}

// revokeTrackedCredentials deletes the cluster's application credentials of the given resource types from
// Keystone with the caller's token. It is best effort: Keystone only lets the owning user delete a
// credential, so a caller who is not the owner leaves it in place (logged, not an error).
func (c *clusterService) revokeTrackedCredentials(ctx context.Context, authToken, clusterUUID string, resourceTypes ...string) {
	for _, resourceType := range resourceTypes {
		rows, err := c.repository.Resources().GetResourceByClusterUUID(ctx, clusterUUID, resourceType)
		if err != nil {
			c.logger.WithError(err).WithFields(logrus.Fields{"clusterUUID": clusterUUID, "resourceType": resourceType}).
				Warn("failed to list application credentials to revoke")
			continue
		}
		for _, row := range rows {
			entry := c.logger.WithFields(logrus.Fields{
				"clusterUUID":             clusterUUID,
				"resourceType":            resourceType,
				"applicationCredentialID": row.ResourceUUID,
			})
			err := c.identityService.DeleteApplicationCredential(ctx, strings.Clone(authToken), row.ResourceUUID)
			if err != nil && !applicationCredentialNotFoundOnKeystone(err) {
				entry.WithError(err).Warn("could not revoke application credential with the caller's token; VKE holds no copy of its secret")
				continue
			}
			if err := c.repository.Resources().DeleteResourcesByClusterTypeAndUUID(ctx, clusterUUID, resourceType, row.ResourceUUID); err != nil {
				entry.WithError(err).Warn("failed to remove revoked application credential from resources")
			}
		}
	}
}

// sealKubeconfig encrypts a pushed kubeconfig with VKE's own key, bound to its cluster. It is the
// fallback for clusters without a kubeconfig public key (see protectKubeconfig); VKE can read such a copy.
func sealKubeconfig(clusterUUID, kubeConfig string) (string, error) {
	return sealForCluster(clusterUUID, sealPurposeKubeconfig, kubeConfig)
}

// openKubeconfig returns the stored kubeconfig as the agent pushed it. Rows written before sealing
// existed hold it as-is.
func openKubeconfig(clusterUUID, stored string) (string, error) {
	if !utils.IsSealed(stored) {
		return stored, nil
	}
	return openForCluster(clusterUUID, sealPurposeKubeconfig, stored)
}
