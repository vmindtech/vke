package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/repository"
	"github.com/vmindtech/vke/pkg/constants"
	"github.com/vmindtech/vke/pkg/utils"
)

// The legacy migration brings clusters created by older builds to the storage rules new clusters follow:
//
//   - RKE2 join tokens stored in plain text are sealed.
//   - A kubeconfig VKE can read is encrypted to the cluster's kubeconfig public key when the cluster has
//     one (or is given one here), and sealed with VKE's own key otherwise.
//   - The application credential secret older builds kept on the cluster row is removed once nothing
//     needs it any more.
//
// It changes only what VKE stores. What older builds wrote into the user data of existing nodes stays in
// Nova until those instances are deleted.

// LegacyStore is the database access the migration needs (repository.LegacyRepository).
type LegacyStore interface {
	ListClusters(ctx context.Context, clusterUUIDs []string) ([]model.Cluster, error)
	HasUnfinishedJob(ctx context.Context, clusterUUID string) (bool, error)
	ListKubeconfigs(ctx context.Context, clusterUUID string) ([]model.Kubeconfigs, error)
	ApplyClusterChange(ctx context.Context, change repository.LegacyClusterChange) error
}

type LegacyMigrationOptions struct {
	// Apply writes the changes. Without it the migration only reports what it would do.
	Apply bool
	// ClusterUUIDs limits the run to these clusters; empty means all.
	ClusterUUIDs []string
	// PublicKeys maps a cluster UUID to the age recipient to register as its kubeconfig public key. A
	// cluster that already has a key keeps it: a different one here is an error for that cluster.
	PublicKeys map[string]string
}

// Actions the migration reports, in the words the operator reads.
const (
	LegacyActionSealRegisterToken     = "seal RKE2 join token"
	LegacyActionSealAgentToken        = "seal RKE2 agent token"
	LegacyActionRegisterPublicKey     = "register kubeconfig public key"
	LegacyActionEncryptKubeconfig     = "encrypt kubeconfig to the cluster's public key"
	LegacyActionSealKubeconfig        = "seal kubeconfig with VKE's key"
	LegacyActionClearCredentialSecret = "remove stored application credential secret"
)

const (
	legacyNoteKubeconfigReadable = "kubeconfig stays readable by VKE: the cluster has no kubeconfig public key"
	legacyNoteSecretKept         = "stored application credential secret kept: the cluster's create has not finished and needs it to resume"
	legacyNoteKeyIgnoredDeleted  = "kubeconfig public key not registered: the cluster is deleted"
	legacySkipUnfinishedJob      = "a job of this cluster is queued, running or waiting for a retry; run the migration again when it has finished"
)

// LegacyClusterResult is what happened (with Apply) or would happen (without) for one cluster. It never
// carries a token, a kubeconfig or a credential.
type LegacyClusterResult struct {
	ClusterUUID   string
	ClusterStatus string
	Actions       []string
	Notes         []string
	// Skipped is the reason the cluster was left untouched for now.
	Skipped string
	// Err means nothing was changed for this cluster.
	Err error
}

// ErrLegacyKeyMismatch means VKE_ENCRYPTION_KEY opens none of the values already stored with it. Sealing
// with a different key than the API and the worker use would leave them unable to read what it writes.
var ErrLegacyKeyMismatch = errors.New("VKE_ENCRYPTION_KEY does not open the values already stored in this database")

// MigrateLegacyClusters runs the migration. Each cluster is all-or-nothing; one cluster's failure does not
// stop the others.
func MigrateLegacyClusters(ctx context.Context, store LegacyStore, opts LegacyMigrationOptions) ([]LegacyClusterResult, error) {
	if _, err := sealingKey(); err != nil {
		return nil, err
	}

	publicKeys := make(map[string]string, len(opts.PublicKeys))
	for clusterUUID, key := range opts.PublicKeys {
		publicKeys[strings.TrimSpace(clusterUUID)] = key
	}

	all, err := store.ListClusters(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list clusters: %w", err)
	}
	if err := verifySealingKeyAgainst(all); err != nil {
		return nil, err
	}

	clusters, err := selectLegacyClusters(all, opts.ClusterUUIDs, publicKeys)
	if err != nil {
		return nil, err
	}

	results := make([]LegacyClusterResult, 0, len(clusters))
	for i := range clusters {
		cluster := &clusters[i]
		res := LegacyClusterResult{ClusterUUID: cluster.ClusterUUID, ClusterStatus: cluster.ClusterStatus}

		change, err := planLegacyCluster(ctx, store, cluster, publicKeys[cluster.ClusterUUID], &res)
		switch {
		case err != nil:
			res.Err = err
			res.Actions = nil
		case res.Skipped != "":
			res.Actions = nil
		case opts.Apply && !change.IsEmpty():
			if err := store.ApplyClusterChange(ctx, change); err != nil {
				res.Err = fmt.Errorf("write changes: %w", err)
				res.Actions = nil
			}
		}
		results = append(results, res)
	}
	return results, nil
}

// selectLegacyClusters narrows the clusters to the requested ones and rejects UUIDs that do not exist, so
// a typo is not mistaken for "nothing to do".
func selectLegacyClusters(all []model.Cluster, clusterUUIDs []string, publicKeys map[string]string) ([]model.Cluster, error) {
	known := make(map[string]struct{}, len(all))
	for i := range all {
		known[all[i].ClusterUUID] = struct{}{}
	}
	for clusterUUID := range publicKeys {
		if _, ok := known[clusterUUID]; !ok {
			return nil, fmt.Errorf("kubeconfig public key given for unknown cluster %q", clusterUUID)
		}
	}
	if len(clusterUUIDs) == 0 {
		return all, nil
	}
	wanted := make(map[string]struct{}, len(clusterUUIDs))
	for _, clusterUUID := range clusterUUIDs {
		clusterUUID = strings.TrimSpace(clusterUUID)
		if _, ok := known[clusterUUID]; !ok {
			return nil, fmt.Errorf("unknown cluster %q", clusterUUID)
		}
		wanted[clusterUUID] = struct{}{}
	}
	for clusterUUID := range publicKeys {
		if _, ok := wanted[clusterUUID]; !ok {
			return nil, fmt.Errorf("kubeconfig public key given for cluster %q, which is not among the selected clusters", clusterUUID)
		}
	}
	selected := make([]model.Cluster, 0, len(wanted))
	for i := range all {
		if _, ok := wanted[all[i].ClusterUUID]; ok {
			selected = append(selected, all[i])
		}
	}
	return selected, nil
}

// verifySealingKeyAgainst checks the configured key against values earlier builds or the running API
// already stored with it. It fails only when there is something to check and nothing opens.
func verifySealingKeyAgainst(clusters []model.Cluster) error {
	opened, failed := 0, 0
	count := func(err error) {
		if err != nil {
			failed++
		} else {
			opened++
		}
	}
	for i := range clusters {
		c := &clusters[i]
		if utils.IsSealed(c.ClusterRegisterToken) {
			_, err := openForCluster(c.ClusterUUID, sealPurposeRegisterToken, c.ClusterRegisterToken)
			count(err)
		}
		if hasLegacyCredentialSecret(c) {
			_, err := legacyCredentialSecret(c)
			count(err)
		}
	}
	if failed > 0 && opened == 0 {
		return ErrLegacyKeyMismatch
	}
	return nil
}

func legacyCreateFinished(cluster *model.Cluster) bool {
	return cluster.CreateState == constants.CreateStateCompleted ||
		cluster.ClusterStatus == ActiveClusterStatus ||
		cluster.ClusterStatus == UpdatingClusterStatus
}

// planLegacyCluster works out one cluster's change and records it in res. It reads but never writes.
func planLegacyCluster(ctx context.Context, store LegacyStore, cluster *model.Cluster, requestedKey string, res *LegacyClusterResult) (repository.LegacyClusterChange, error) {
	change := repository.LegacyClusterChange{ClusterUUID: cluster.ClusterUUID}

	if strings.TrimSpace(requestedKey) != "" {
		normalized, err := parseRequestedKubeconfigPublicKey(requestedKey)
		if err != nil {
			return change, err
		}
		requestedKey = normalized
	} else {
		requestedKey = ""
	}

	// A deleted cluster has nothing left to protect except a credential secret an older build never removed.
	if cluster.ClusterStatus == DeletedClusterStatus {
		if requestedKey != "" {
			res.Notes = append(res.Notes, legacyNoteKeyIgnoredDeleted)
		}
		if hasLegacyCredentialSecret(cluster) {
			change.ClearCredentialSecret = true
			res.Actions = append(res.Actions, LegacyActionClearCredentialSecret)
		}
		return change, nil
	}

	unfinished, err := store.HasUnfinishedJob(ctx, cluster.ClusterUUID)
	if err != nil {
		return change, fmt.Errorf("check jobs: %w", err)
	}
	if unfinished {
		res.Skipped = legacySkipUnfinishedJob
		return change, nil
	}

	if change.RegisterToken, err = sealLegacyToken(cluster.ClusterUUID, sealPurposeRegisterToken, cluster.ClusterRegisterToken); err != nil {
		return change, fmt.Errorf("seal RKE2 join token: %w", err)
	}
	if change.RegisterToken != nil {
		res.Actions = append(res.Actions, LegacyActionSealRegisterToken)
	}
	if change.AgentToken, err = sealLegacyToken(cluster.ClusterUUID, sealPurposeAgentToken, cluster.ClusterAgentToken); err != nil {
		return change, fmt.Errorf("seal RKE2 agent token: %w", err)
	}
	if change.AgentToken != nil {
		res.Actions = append(res.Actions, LegacyActionSealAgentToken)
	}

	publicKey := strings.TrimSpace(cluster.KubeconfigPublicKey)
	switch {
	case requestedKey != "" && publicKey == "":
		change.KubeconfigPublicKey = requestedKey
		publicKey = requestedKey
		res.Actions = append(res.Actions, LegacyActionRegisterPublicKey)
	case requestedKey != "" && publicKey != requestedKey:
		return change, errors.New("the cluster already has a different kubeconfig public key; it is not replaced")
	case publicKey != "":
		if _, err := parseKubeconfigRecipient(publicKey); err != nil {
			return change, fmt.Errorf("the cluster's stored kubeconfig public key is unusable: %w", err)
		}
	}

	rows, err := store.ListKubeconfigs(ctx, cluster.ClusterUUID)
	if err != nil {
		return change, fmt.Errorf("list kubeconfigs: %w", err)
	}
	readable := false
	for _, row := range rows {
		stored := row.KubeConfig
		if strings.TrimSpace(stored) == "" || isUserEncryptedKubeconfig(stored) {
			continue
		}
		if publicKey != "" {
			kubeconfigBase64, err := openKubeconfig(cluster.ClusterUUID, stored)
			if err != nil {
				return change, fmt.Errorf("open stored kubeconfig (row %d): %w", row.ID, err)
			}
			encrypted, err := encryptKubeconfigForUser(publicKey, kubeconfigBase64)
			if err != nil {
				return change, fmt.Errorf("encrypt kubeconfig (row %d): %w", row.ID, err)
			}
			change.Kubeconfigs = append(change.Kubeconfigs, repository.LegacyKubeconfigChange{ID: row.ID, Old: stored, New: encrypted})
			res.Actions = append(res.Actions, LegacyActionEncryptKubeconfig)
			continue
		}
		readable = true
		if utils.IsSealed(stored) {
			continue
		}
		sealed, err := sealKubeconfig(cluster.ClusterUUID, stored)
		if err != nil {
			return change, fmt.Errorf("seal kubeconfig (row %d): %w", row.ID, err)
		}
		if reopened, err := openKubeconfig(cluster.ClusterUUID, sealed); err != nil || reopened != stored {
			return change, fmt.Errorf("seal kubeconfig (row %d): sealed value does not open to the original", row.ID)
		}
		change.Kubeconfigs = append(change.Kubeconfigs, repository.LegacyKubeconfigChange{ID: row.ID, Old: stored, New: sealed})
		res.Actions = append(res.Actions, LegacyActionSealKubeconfig)
	}
	if readable {
		res.Notes = append(res.Notes, legacyNoteKubeconfigReadable)
	}

	if hasLegacyCredentialSecret(cluster) {
		if legacyCreateFinished(cluster) {
			change.ClearCredentialSecret = true
			res.Actions = append(res.Actions, LegacyActionClearCredentialSecret)
		} else {
			res.Notes = append(res.Notes, legacyNoteSecretKept)
		}
	}
	return change, nil
}

// parseRequestedKubeconfigPublicKey validates a key given to the migration. Unlike a create request it is
// never optional here: an empty value is not a way to say "no key".
func parseRequestedKubeconfigPublicKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if _, err := parseKubeconfigRecipient(key); err != nil {
		return "", err
	}
	return key, nil
}

// sealLegacyToken returns the change that seals a token stored in plain text, or nil when there is nothing
// to do. The sealed value is opened again before it is accepted.
func sealLegacyToken(clusterUUID, purpose, stored string) (*repository.LegacyValueChange, error) {
	if stored == "" || utils.IsSealed(stored) {
		return nil, nil
	}
	sealed, err := sealForCluster(clusterUUID, purpose, stored)
	if err != nil {
		return nil, err
	}
	reopened, err := openForCluster(clusterUUID, purpose, sealed)
	if err != nil || reopened != stored {
		return nil, errors.New("sealed value does not open to the original")
	}
	return &repository.LegacyValueChange{Old: stored, New: sealed}, nil
}
