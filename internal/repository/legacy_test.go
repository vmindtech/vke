package repository

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vmindtech/vke/internal/model"
)

func TestLegacyStatements(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("an empty change writes nothing", func(t *testing.T) {
		change := LegacyClusterChange{ClusterUUID: "cid-1"}
		assert.True(t, change.IsEmpty())
		assert.Empty(t, legacyStatements(change, now))
	})

	// Every replacement names the value it read, so a row written in between is left alone.
	t.Run("replacements are guarded by the value that was read", func(t *testing.T) {
		change := LegacyClusterChange{
			ClusterUUID:         "cid-1",
			RegisterToken:       &LegacyValueChange{Old: "plain-join", New: "v2:join"},
			AgentToken:          &LegacyValueChange{Old: "plain-agent", New: "v2:agent"},
			KubeconfigPublicKey: "age1recipient",
			Kubeconfigs: []LegacyKubeconfigChange{
				{ID: 7, Old: "old-a", New: "new-a"},
				{ID: 9, Old: "old-b", New: "new-b"},
			},
			ClearCredentialSecret: true,
		}
		assert.False(t, change.IsEmpty())

		got := legacyStatements(change, now)
		require.Len(t, got, 6)
		assert.Equal(t, legacyStatement{
			sql:     "UPDATE `clusters` SET `cluster_register_token` = ? WHERE `cluster_uuid` = ? AND `cluster_register_token` = ?",
			args:    []any{"v2:join", "cid-1", "plain-join"},
			guarded: true,
		}, got[0])
		assert.Equal(t, legacyStatement{
			sql:     "UPDATE `clusters` SET `cluster_agent_token` = ? WHERE `cluster_uuid` = ? AND `cluster_agent_token` = ?",
			args:    []any{"v2:agent", "cid-1", "plain-agent"},
			guarded: true,
		}, got[1])
		// a public key is only ever added, never replaced
		assert.Equal(t, legacyStatement{
			sql:     "UPDATE `clusters` SET `kubeconfig_public_key` = ? WHERE `cluster_uuid` = ? AND (`kubeconfig_public_key` IS NULL OR `kubeconfig_public_key` = '')",
			args:    []any{"age1recipient", "cid-1"},
			guarded: true,
		}, got[2])
		assert.Equal(t, legacyStatement{
			sql:     "UPDATE `kubeconfigs` SET `kubeconfig` = ?, `update_date` = ? WHERE `id` = ? AND `cluster_uuid` = ? AND `kubeconfig` = ?",
			args:    []any{"new-a", now, 7, "cid-1", "old-a"},
			guarded: true,
		}, got[3])
		assert.Equal(t, []any{"new-b", now, 9, "cid-1", "old-b"}, got[4].args)
		assert.Equal(t, legacyStatement{
			sql:  "UPDATE `clusters` SET `application_credential_secret_enc` = NULL WHERE `cluster_uuid` = ?",
			args: []any{"cid-1"},
		}, got[5])
	})

	t.Run("each field is independent", func(t *testing.T) {
		got := legacyStatements(LegacyClusterChange{ClusterUUID: "cid-1", ClearCredentialSecret: true}, now)
		require.Len(t, got, 1)
		assert.False(t, got[0].guarded, "clearing is idempotent and needs no guard")
	})
}

func TestLegacyQueries(t *testing.T) {
	t.Run("all clusters, deleted ones included", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		var out []model.Cluster
		require.NoError(t, legacyClustersQuery(db.Database(), nil).Find(&out).Error)
		assert.Equal(t, "SELECT * FROM `clusters` ORDER BY id", rec.last)
	})

	t.Run("selected clusters", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		var out []model.Cluster
		require.NoError(t, legacyClustersQuery(db.Database(), []string{"cid-1", "cid-2"}).Find(&out).Error)
		assert.Equal(t, "SELECT * FROM `clusters` WHERE cluster_uuid IN ('cid-1','cid-2') ORDER BY id", rec.last)
	})

	// A job that can still run may write back values it read before the migration.
	t.Run("unfinished jobs are queued, running, or failed with attempts left", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		var n int64
		require.NoError(t, legacyUnfinishedJobsQuery(db.Database(), "cid-1").Count(&n).Error)
		assert.Equal(t, "SELECT count(*) FROM `jobs` WHERE cluster_uuid = 'cid-1' AND (status IN ('QUEUED','RUNNING') OR (status = 'FAILED' AND attempts < max_attempts))", rec.last)
	})

	t.Run("every kubeconfig row of the cluster", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		var out []model.Kubeconfigs
		require.NoError(t, legacyKubeconfigsQuery(db.Database(), "cid-1").Find(&out).Error)
		assert.Equal(t, "SELECT * FROM `kubeconfigs` WHERE cluster_uuid = 'cid-1' ORDER BY id", rec.last)
	})
}

// The statements this repository issues carry tokens and kubeconfigs as values. gorm's logger prints full
// statements for errors and slow queries, so the repository must run with logging off.
func TestLegacyRepository_NeverLogsStatements(t *testing.T) {
	db, rec := newDryRunDB(t)
	repo := NewLegacyRepository(db)
	ctx := context.Background()

	_, err := repo.ListClusters(ctx, []string{"cid-1"})
	require.NoError(t, err)
	_, err = repo.HasUnfinishedJob(ctx, "cid-1")
	require.NoError(t, err)
	_, err = repo.ListKubeconfigs(ctx, "cid-1")
	require.NoError(t, err)

	assert.Empty(t, rec.last, "no statement may reach the logger")
	assert.NoError(t, repo.ApplyClusterChange(ctx, LegacyClusterChange{ClusterUUID: "cid-1"}), "an empty change opens no transaction")
}
