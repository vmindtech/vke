package repository

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSecretsRepository_Statements(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("GetSecret only returns unexpired rows of the cluster and purpose", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		_, _ = NewSecretsRepository(db).GetSecret(ctx, "cid-1", "delete_credential")
		assert.Contains(t, rec.last, "FROM `cluster_secrets`")
		assert.Contains(t, rec.last, "cluster_uuid = 'cid-1' AND purpose = 'delete_credential' AND expires_at > ")
	})

	t.Run("DeleteSecrets is a hard delete scoped to the cluster", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		require.NoError(t, NewSecretsRepository(db).DeleteSecrets(ctx, "cid-1"))
		assert.Equal(t, "DELETE FROM `cluster_secrets` WHERE cluster_uuid = 'cid-1'", rec.last)

		require.NoError(t, NewSecretsRepository(db).DeleteSecrets(ctx, "cid-1", "provision_credential", "cluster_credential"))
		assert.Equal(t, "DELETE FROM `cluster_secrets` WHERE cluster_uuid = 'cid-1' AND purpose IN ('provision_credential','cluster_credential')", rec.last)
	})

	t.Run("DeleteExpiredSecrets removes everything at or past its expiry", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		_, err := NewSecretsRepository(db).DeleteExpiredSecrets(ctx, now)
		require.NoError(t, err)
		assert.Equal(t, "DELETE FROM `cluster_secrets` WHERE expires_at <= '2026-01-02 03:04:05'", rec.last)
	})
}

func TestSecretsRepository_BootstrapTokenStatements(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// The hash is the whole question: a node does not know its cluster, the row does.
	t.Run("lookup is by the hash and the expiry", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		_, _ = NewSecretsRepository(db).GetBootstrapTokenByHash(ctx, "abc123")
		assert.Contains(t, rec.last, "FROM `node_bootstrap_tokens`")
		assert.Contains(t, rec.last, "WHERE token_hash = 'abc123' AND expires_at > ")
		assert.NotContains(t, rec.last, "cluster_uuid")
	})

	t.Run("consume is a hard delete of exactly that row", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		_, err := NewSecretsRepository(db).ConsumeBootstrapToken(ctx, 42)
		require.NoError(t, err)
		assert.Equal(t, "DELETE FROM `node_bootstrap_tokens` WHERE id = 42", rec.last)
	})

	t.Run("expired tokens are swept", func(t *testing.T) {
		db, rec := newDryRunDB(t)
		_, err := NewSecretsRepository(db).DeleteExpiredBootstrapTokens(ctx, now)
		require.NoError(t, err)
		assert.Equal(t, "DELETE FROM `node_bootstrap_tokens` WHERE expires_at <= '2026-01-02 03:04:05'", rec.last)
	})
}

func TestClusterRepository_ClearApplicationCredentialSecret(t *testing.T) {
	db, rec := newDryRunDB(t)
	require.NoError(t, NewClusterRepository(db).ClearApplicationCredentialSecret(context.Background(), "cid-1"))
	assert.Equal(t, "UPDATE `clusters` SET `application_credential_secret_enc`=NULL WHERE cluster_uuid = 'cid-1'", rec.last)
}
