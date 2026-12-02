package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/repository"
	"github.com/vmindtech/vke/internal/testutil"
	"github.com/vmindtech/vke/pkg/constants"
	"github.com/vmindtech/vke/pkg/utils"
)

// fakeLegacyStore is an in-memory database with the same guard rules as repository.LegacyRepository:
// a guarded write only lands if the row still holds the value that was read.
type fakeLegacyStore struct {
	clusters    []model.Cluster
	kubeconfigs map[string][]model.Kubeconfigs
	unfinished  map[string]bool
	applyErr    map[string]error
	applied     []repository.LegacyClusterChange
}

func (f *fakeLegacyStore) ListClusters(_ context.Context, clusterUUIDs []string) ([]model.Cluster, error) {
	var out []model.Cluster
	for _, c := range f.clusters {
		if len(clusterUUIDs) == 0 {
			out = append(out, c)
			continue
		}
		for _, id := range clusterUUIDs {
			if id == c.ClusterUUID {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func (f *fakeLegacyStore) HasUnfinishedJob(_ context.Context, clusterUUID string) (bool, error) {
	return f.unfinished[clusterUUID], nil
}

func (f *fakeLegacyStore) ListKubeconfigs(_ context.Context, clusterUUID string) ([]model.Kubeconfigs, error) {
	return append([]model.Kubeconfigs(nil), f.kubeconfigs[clusterUUID]...), nil
}

func (f *fakeLegacyStore) ApplyClusterChange(_ context.Context, change repository.LegacyClusterChange) error {
	if err := f.applyErr[change.ClusterUUID]; err != nil {
		return err
	}
	f.applied = append(f.applied, change)

	var cluster *model.Cluster
	for i := range f.clusters {
		if f.clusters[i].ClusterUUID == change.ClusterUUID {
			cluster = &f.clusters[i]
		}
	}
	if cluster == nil {
		return repository.ErrLegacyRowChanged
	}
	// check every guard before writing anything: the real store does this in one transaction
	if c := change.RegisterToken; c != nil && cluster.ClusterRegisterToken != c.Old {
		return repository.ErrLegacyRowChanged
	}
	if c := change.AgentToken; c != nil && cluster.ClusterAgentToken != c.Old {
		return repository.ErrLegacyRowChanged
	}
	if change.KubeconfigPublicKey != "" && cluster.KubeconfigPublicKey != "" {
		return repository.ErrLegacyRowChanged
	}
	rows := f.kubeconfigs[change.ClusterUUID]
	for _, k := range change.Kubeconfigs {
		found := false
		for _, row := range rows {
			if row.ID == k.ID && row.KubeConfig == k.Old {
				found = true
			}
		}
		if !found {
			return repository.ErrLegacyRowChanged
		}
	}

	if c := change.RegisterToken; c != nil {
		cluster.ClusterRegisterToken = c.New
	}
	if c := change.AgentToken; c != nil {
		cluster.ClusterAgentToken = c.New
	}
	if change.KubeconfigPublicKey != "" {
		cluster.KubeconfigPublicKey = change.KubeconfigPublicKey
	}
	for _, k := range change.Kubeconfigs {
		for i := range rows {
			if rows[i].ID == k.ID {
				rows[i].KubeConfig = k.New
			}
		}
	}
	if change.ClearCredentialSecret {
		cluster.ApplicationCredentialSecretEnc = ""
	}
	return nil
}

func (f *fakeLegacyStore) cluster(clusterUUID string) model.Cluster {
	for _, c := range f.clusters {
		if c.ClusterUUID == clusterUUID {
			return c
		}
	}
	return model.Cluster{}
}

// legacyClusterRow is a running cluster as the last build before sealing left it: join tokens in plain
// text and the application credential secret on the row.
func legacyClusterRow(t *testing.T, clusterUUID string) model.Cluster {
	t.Helper()
	secretEnc, err := utils.EncryptAESGCM(utils.DeriveKeySHA256(flowEncKey), "app-secret-"+clusterUUID)
	require.NoError(t, err)
	return model.Cluster{
		ClusterUUID: clusterUUID, ClusterStatus: ActiveClusterStatus, CreateState: constants.CreateStateCompleted,
		ClusterRegisterToken: "plain-join-" + clusterUUID, ClusterAgentToken: "plain-agent-" + clusterUUID,
		ApplicationCredentialID: "ac-" + clusterUUID, ApplicationCredentialSecretEnc: secretEnc,
	}
}

var legacyKubeconfigBase64 = base64.StdEncoding.EncodeToString([]byte(testKubeconfigYAML))

func newLegacyStore(t *testing.T, clusterUUIDs ...string) *fakeLegacyStore {
	t.Helper()
	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
	store := &fakeLegacyStore{kubeconfigs: map[string][]model.Kubeconfigs{}, unfinished: map[string]bool{}, applyErr: map[string]error{}}
	for i, id := range clusterUUIDs {
		store.clusters = append(store.clusters, legacyClusterRow(t, id))
		store.kubeconfigs[id] = []model.Kubeconfigs{{ID: 100 + i, ClusterUUID: id, KubeConfig: legacyKubeconfigBase64}}
	}
	return store
}

func resultFor(t *testing.T, results []LegacyClusterResult, clusterUUID string) LegacyClusterResult {
	t.Helper()
	for _, r := range results {
		if r.ClusterUUID == clusterUUID {
			return r
		}
	}
	t.Fatalf("no result for cluster %s", clusterUUID)
	return LegacyClusterResult{}
}

func TestMigrateLegacyClusters_DryRunWritesNothing(t *testing.T) {
	store := newLegacyStore(t, "cid-1")
	before := store.cluster("cid-1")

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{})
	require.NoError(t, err)

	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Equal(t, []string{LegacyActionSealRegisterToken, LegacyActionSealAgentToken, LegacyActionSealKubeconfig, LegacyActionClearCredentialSecret}, r.Actions)
	assert.Equal(t, []string{legacyNoteKubeconfigReadable}, r.Notes)

	assert.Empty(t, store.applied)
	assert.Equal(t, before, store.cluster("cid-1"))
	assert.Equal(t, legacyKubeconfigBase64, store.kubeconfigs["cid-1"][0].KubeConfig)
}

func TestMigrateLegacyClusters_SealsWhatVKEKeepsReading(t *testing.T) {
	store := newLegacyStore(t, "cid-1")

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)
	require.NoError(t, resultFor(t, results, "cid-1").Err)

	got := store.cluster("cid-1")
	// the API reads the tokens back with the helper every node-creating path uses
	require.True(t, utils.IsSealed(got.ClusterRegisterToken))
	join, err := openClusterToken("cid-1", sealPurposeRegisterToken, got.ClusterRegisterToken)
	require.NoError(t, err)
	assert.Equal(t, "plain-join-cid-1", join)
	agent, err := openClusterToken("cid-1", sealPurposeAgentToken, got.ClusterAgentToken)
	require.NoError(t, err)
	assert.Equal(t, "plain-agent-cid-1", agent)

	// bound to its cluster and column: the same ciphertext does not open anywhere else
	_, err = openForCluster("cid-2", sealPurposeRegisterToken, got.ClusterRegisterToken)
	require.Error(t, err)
	_, err = openForCluster("cid-1", sealPurposeAgentToken, got.ClusterRegisterToken)
	require.Error(t, err)

	stored := store.kubeconfigs["cid-1"][0].KubeConfig
	require.True(t, utils.IsSealed(stored))
	opened, err := openKubeconfig("cid-1", stored)
	require.NoError(t, err)
	assert.Equal(t, legacyKubeconfigBase64, opened, "GET /kubeconfig keeps serving the same kubeconfig")

	assert.Empty(t, got.ApplicationCredentialSecretEnc)
	assert.Equal(t, "ac-cid-1", got.ApplicationCredentialID, "the credential itself stays: the cluster uses it")
	assert.Empty(t, got.KubeconfigPublicKey)
}

func TestMigrateLegacyClusters_IsIdempotent(t *testing.T) {
	store := newLegacyStore(t, "cid-1")
	_, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)
	after := store.cluster("cid-1")
	writes := len(store.applied)

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)
	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Empty(t, r.Actions)
	assert.Equal(t, []string{legacyNoteKubeconfigReadable}, r.Notes, "still reported: sealing does not make it unreadable to VKE")
	assert.Len(t, store.applied, writes, "a second run writes nothing")
	assert.Equal(t, after, store.cluster("cid-1"))
}

func TestMigrateLegacyClusters_EncryptsKubeconfigToRegisteredPublicKey(t *testing.T) {
	store := newLegacyStore(t, "cid-1", "cid-2")
	identity := newKubeconfigIdentity(t)
	recipient := identity.Recipient().String()

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{
		Apply:      true,
		PublicKeys: map[string]string{" cid-1 ": "  " + recipient + "\n"},
	})
	require.NoError(t, err)

	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Contains(t, r.Actions, LegacyActionRegisterPublicKey)
	assert.Contains(t, r.Actions, LegacyActionEncryptKubeconfig)
	assert.NotContains(t, r.Actions, LegacyActionSealKubeconfig)
	assert.Empty(t, r.Notes, "VKE can no longer read this cluster's kubeconfig")

	assert.Equal(t, recipient, store.cluster("cid-1").KubeconfigPublicKey)
	stored := store.kubeconfigs["cid-1"][0].KubeConfig
	require.True(t, isUserEncryptedKubeconfig(stored))
	assert.False(t, utils.IsSealed(stored))
	plain, err := decryptStoredKubeconfig(t, stored, identity)
	require.NoError(t, err)
	assert.Equal(t, testKubeconfigYAML, plain, "the owner gets the kubeconfig itself")
	_, err = decryptStoredKubeconfig(t, stored, newKubeconfigIdentity(t))
	require.Error(t, err)

	// the other cluster got no key and is only sealed
	assert.Empty(t, store.cluster("cid-2").KubeconfigPublicKey)
	assert.True(t, utils.IsSealed(store.kubeconfigs["cid-2"][0].KubeConfig))

	// later runs leave an age file alone, with or without the key on the command line
	writes := len(store.applied)
	results, err = MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true, PublicKeys: map[string]string{"cid-1": recipient}})
	require.NoError(t, err)
	assert.Empty(t, resultFor(t, results, "cid-1").Actions)
	assert.Len(t, store.applied, writes)
	assert.Equal(t, stored, store.kubeconfigs["cid-1"][0].KubeConfig)
}

// A key registered after an earlier run: the kubeconfig that run sealed with VKE's key is re-encrypted.
func TestMigrateLegacyClusters_ReencryptsSealedKubeconfigOnceAKeyExists(t *testing.T) {
	store := newLegacyStore(t, "cid-1")
	_, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)
	require.True(t, utils.IsSealed(store.kubeconfigs["cid-1"][0].KubeConfig))

	identity := newKubeconfigIdentity(t)
	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{
		Apply: true, PublicKeys: map[string]string{"cid-1": identity.Recipient().String()},
	})
	require.NoError(t, err)
	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Equal(t, []string{LegacyActionRegisterPublicKey, LegacyActionEncryptKubeconfig}, r.Actions)

	plain, err := decryptStoredKubeconfig(t, store.kubeconfigs["cid-1"][0].KubeConfig, identity)
	require.NoError(t, err)
	assert.Equal(t, testKubeconfigYAML, plain)
}

func TestMigrateLegacyClusters_EveryKubeconfigRowIsCovered(t *testing.T) {
	store := newLegacyStore(t, "cid-1")
	other := base64.StdEncoding.EncodeToString([]byte("apiVersion: v1\nkind: Config\n# an older copy\n"))
	store.kubeconfigs["cid-1"] = append(store.kubeconfigs["cid-1"],
		model.Kubeconfigs{ID: 201, ClusterUUID: "cid-1", KubeConfig: other},
		model.Kubeconfigs{ID: 202, ClusterUUID: "cid-1", KubeConfig: "  "})

	_, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)

	rows := store.kubeconfigs["cid-1"]
	assert.True(t, utils.IsSealed(rows[0].KubeConfig))
	assert.True(t, utils.IsSealed(rows[1].KubeConfig))
	assert.Equal(t, "  ", rows[2].KubeConfig, "an emptied row is left as it is")
}

func TestMigrateLegacyClusters_PublicKeyProblemsChangeNothingForThatCluster(t *testing.T) {
	identity := newKubeconfigIdentity(t)

	t.Run("not an age recipient", func(t *testing.T) {
		store := newLegacyStore(t, "cid-1", "cid-2")
		before := store.cluster("cid-1")
		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true, PublicKeys: map[string]string{"cid-1": "age1nope"}})
		require.NoError(t, err)
		require.ErrorIs(t, resultFor(t, results, "cid-1").Err, ErrInvalidKubeconfigPublicKey)
		assert.Empty(t, resultFor(t, results, "cid-1").Actions)
		assert.Equal(t, before, store.cluster("cid-1"), "not even the tokens are sealed: a cluster is all or nothing")
		// one cluster's problem does not stop the others
		require.NoError(t, resultFor(t, results, "cid-2").Err)
		assert.True(t, utils.IsSealed(store.cluster("cid-2").ClusterRegisterToken))
	})

	t.Run("the secret half is refused and not echoed", func(t *testing.T) {
		store := newLegacyStore(t, "cid-1")
		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true, PublicKeys: map[string]string{"cid-1": identity.String()}})
		require.NoError(t, err)
		r := resultFor(t, results, "cid-1")
		require.ErrorIs(t, r.Err, ErrInvalidKubeconfigPublicKey)
		assert.NotContains(t, r.Err.Error(), "AGE-SECRET")
		assert.Empty(t, store.cluster("cid-1").KubeconfigPublicKey)
	})

	t.Run("an existing key is never replaced", func(t *testing.T) {
		store := newLegacyStore(t, "cid-1")
		owner := newKubeconfigIdentity(t).Recipient().String()
		store.clusters[0].KubeconfigPublicKey = owner
		before := store.cluster("cid-1")

		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true, PublicKeys: map[string]string{"cid-1": identity.Recipient().String()}})
		require.NoError(t, err)
		require.ErrorContains(t, resultFor(t, results, "cid-1").Err, "different kubeconfig public key")
		assert.Equal(t, before, store.cluster("cid-1"))
		assert.Equal(t, legacyKubeconfigBase64, store.kubeconfigs["cid-1"][0].KubeConfig)
	})

	t.Run("a stored key that cannot be used does not fall back to VKE's key", func(t *testing.T) {
		store := newLegacyStore(t, "cid-1")
		store.clusters[0].KubeconfigPublicKey = "age1corrupted"
		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
		require.NoError(t, err)
		require.ErrorIs(t, resultFor(t, results, "cid-1").Err, ErrInvalidKubeconfigPublicKey)
		assert.Equal(t, legacyKubeconfigBase64, store.kubeconfigs["cid-1"][0].KubeConfig)
	})

	t.Run("kubeconfig that is not what an agent pushes", func(t *testing.T) {
		store := newLegacyStore(t, "cid-1")
		store.kubeconfigs["cid-1"][0].KubeConfig = "not base64!"
		before := store.cluster("cid-1")
		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true, PublicKeys: map[string]string{"cid-1": identity.Recipient().String()}})
		require.NoError(t, err)
		require.ErrorContains(t, resultFor(t, results, "cid-1").Err, "encrypt kubeconfig (row 100)")
		assert.Equal(t, before, store.cluster("cid-1"))
	})
}

func TestMigrateLegacyClusters_UnfinishedJobSkipsTheCluster(t *testing.T) {
	store := newLegacyStore(t, "cid-1", "cid-2")
	store.unfinished["cid-1"] = true
	before := store.cluster("cid-1")

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)

	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Equal(t, legacySkipUnfinishedJob, r.Skipped)
	assert.Empty(t, r.Actions)
	assert.Equal(t, before, store.cluster("cid-1"), "a running job may write back the values it read")
	assert.True(t, utils.IsSealed(store.cluster("cid-2").ClusterRegisterToken))
}

// A create that stopped half-way can still be resumed, and resuming needs the stored secret.
func TestMigrateLegacyClusters_KeepsCredentialSecretOfUnfinishedCreate(t *testing.T) {
	for _, status := range []string{CreatingClusterStatus, ErrorClusterStatus} {
		t.Run(status, func(t *testing.T) {
			store := newLegacyStore(t, "cid-1")
			store.clusters[0].ClusterStatus = status
			store.clusters[0].CreateState = constants.CreateStateComputes
			secret := store.clusters[0].ApplicationCredentialSecretEnc

			results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
			require.NoError(t, err)
			r := resultFor(t, results, "cid-1")
			require.NoError(t, r.Err)
			assert.NotContains(t, r.Actions, LegacyActionClearCredentialSecret)
			assert.Contains(t, r.Notes, legacyNoteSecretKept)
			assert.Equal(t, secret, store.cluster("cid-1").ApplicationCredentialSecretEnc)
			assert.True(t, utils.IsSealed(store.cluster("cid-1").ClusterRegisterToken), "sealing does not get in the way of a resume")
		})
	}
}

func TestMigrateLegacyClusters_DeletedClusterOnlyLosesItsCredentialSecret(t *testing.T) {
	store := newLegacyStore(t, "cid-1")
	store.clusters[0].ClusterStatus = DeletedClusterStatus
	store.unfinished["cid-1"] = true // irrelevant for a deleted cluster

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{
		Apply: true, PublicKeys: map[string]string{"cid-1": newKubeconfigIdentity(t).Recipient().String()},
	})
	require.NoError(t, err)
	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Equal(t, []string{LegacyActionClearCredentialSecret}, r.Actions)
	assert.Equal(t, []string{legacyNoteKeyIgnoredDeleted}, r.Notes)

	got := store.cluster("cid-1")
	assert.Empty(t, got.ApplicationCredentialSecretEnc)
	assert.Empty(t, got.KubeconfigPublicKey)
	assert.Equal(t, "plain-join-cid-1", got.ClusterRegisterToken)
	assert.Equal(t, legacyKubeconfigBase64, store.kubeconfigs["cid-1"][0].KubeConfig)
}

func TestMigrateLegacyClusters_Selection(t *testing.T) {
	t.Run("only the named clusters", func(t *testing.T) {
		store := newLegacyStore(t, "cid-1", "cid-2")
		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true, ClusterUUIDs: []string{" cid-2 "}})
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "cid-2", results[0].ClusterUUID)
		assert.False(t, utils.IsSealed(store.cluster("cid-1").ClusterRegisterToken))
		assert.True(t, utils.IsSealed(store.cluster("cid-2").ClusterRegisterToken))
	})

	// A mistyped UUID must not read as "nothing to do".
	for name, opts := range map[string]LegacyMigrationOptions{
		"unknown cluster":                  {Apply: true, ClusterUUIDs: []string{"cid-9"}},
		"public key for unknown cluster":   {Apply: true, PublicKeys: map[string]string{"cid-9": "age1whatever"}},
		"public key outside the selection": {Apply: true, ClusterUUIDs: []string{"cid-1"}, PublicKeys: map[string]string{"cid-2": "age1whatever"}},
	} {
		t.Run(name, func(t *testing.T) {
			store := newLegacyStore(t, "cid-1", "cid-2")
			_, err := MigrateLegacyClusters(context.Background(), store, opts)
			require.Error(t, err)
			assert.Empty(t, store.applied)
		})
	}
}

// Sealing with a key the API and the worker do not use would leave them unable to read the join tokens.
func TestMigrateLegacyClusters_RefusesAKeyThatOpensNothingStored(t *testing.T) {
	store := newLegacyStore(t, "cid-1", "cid-2")
	// cid-2 was created by a current build with the real key
	sealed, err := sealForCluster("cid-2", sealPurposeRegisterToken, "join-2")
	require.NoError(t, err)
	store.clusters[1].ClusterRegisterToken = sealed

	testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": "a-different-key"})
	_, err = MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.ErrorIs(t, err, ErrLegacyKeyMismatch)
	assert.Empty(t, store.applied)
	assert.Equal(t, "plain-join-cid-1", store.cluster("cid-1").ClusterRegisterToken)

	t.Run("no key at all", func(t *testing.T) {
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": ""})
		_, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
		require.ErrorContains(t, err, "VKE_ENCRYPTION_KEY")
		assert.Empty(t, store.applied)
	})
}

func TestMigrateLegacyClusters_WriteFailureIsReportedPerCluster(t *testing.T) {
	store := newLegacyStore(t, "cid-1", "cid-2")
	store.applyErr["cid-1"] = repository.ErrLegacyRowChanged

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)
	r := resultFor(t, results, "cid-1")
	require.ErrorIs(t, r.Err, repository.ErrLegacyRowChanged)
	assert.Empty(t, r.Actions, "nothing is reported as done for a cluster whose write failed")
	require.NoError(t, resultFor(t, results, "cid-2").Err)
	assert.True(t, utils.IsSealed(store.cluster("cid-2").ClusterRegisterToken))
}

// A cluster created by a current build needs nothing.
func TestMigrateLegacyClusters_CurrentClusterIsLeftAlone(t *testing.T) {
	store := newLegacyStore(t)
	identity := newKubeconfigIdentity(t)
	join, err := sealForCluster("cid-1", sealPurposeRegisterToken, "join")
	require.NoError(t, err)
	agent, err := sealForCluster("cid-1", sealPurposeAgentToken, "agent")
	require.NoError(t, err)
	ageFile, err := encryptKubeconfigForUser(identity.Recipient().String(), legacyKubeconfigBase64)
	require.NoError(t, err)
	store.clusters = []model.Cluster{{
		ClusterUUID: "cid-1", ClusterStatus: ActiveClusterStatus, ClusterRegisterToken: join, ClusterAgentToken: agent,
		KubeconfigPublicKey: identity.Recipient().String(),
	}}
	store.kubeconfigs["cid-1"] = []model.Kubeconfigs{{ID: 1, ClusterUUID: "cid-1", KubeConfig: ageFile}}

	results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{Apply: true})
	require.NoError(t, err)
	r := resultFor(t, results, "cid-1")
	require.NoError(t, r.Err)
	assert.Empty(t, r.Actions)
	assert.Empty(t, r.Notes)
	assert.Empty(t, store.applied)
}

// The report is printed to a terminal and ends up in shell history and tickets.
func TestMigrateLegacyClusters_ResultsCarryNoSecrets(t *testing.T) {
	store := newLegacyStore(t, "cid-1", "cid-2")
	store.kubeconfigs["cid-2"][0].KubeConfig = "not base64!"
	identity := newKubeconfigIdentity(t)

	for _, apply := range []bool{false, true} {
		results, err := MigrateLegacyClusters(context.Background(), store, LegacyMigrationOptions{
			Apply: apply, PublicKeys: map[string]string{"cid-2": identity.Recipient().String()},
		})
		require.NoError(t, err)
		rendered := fmt.Sprintf("%+v", results)
		for _, secret := range []string{"plain-join-cid-1", "plain-agent-cid-1", "plain-join-cid-2", "app-secret", legacyKubeconfigBase64, "not base64!", "client-certificate-data"} {
			assert.NotContains(t, rendered, secret)
		}
		for _, r := range results {
			if r.Err != nil {
				assert.False(t, errors.Is(r.Err, ErrLegacyKeyMismatch))
			}
		}
	}
}
