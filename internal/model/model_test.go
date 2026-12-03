package model

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTableNames(t *testing.T) {
	for _, tc := range []struct {
		model interface{ TableName() string }
		want  string
	}{{&AuditLog{}, "audit_log"}, {Cluster{}, "clusters"}, {ClusterSecret{}, "cluster_secrets"}, {NodeBootstrapToken{}, "node_bootstrap_tokens"}, {Error{}, "errors"}, {Job{}, "jobs"}, {&Kubeconfigs{}, "kubeconfigs"}, {NodeGroups{}, "node_groups"}, {Resource{}, "resources"}} {
		assert.Equal(t, tc.want, tc.model.TableName())
	}
}

func TestClusterJSONOmitsPrivatePersistenceFields(t *testing.T) {
	data, err := json.Marshal(Cluster{ID: 123, ClusterUUID: "cid", ClusterSubdomainHash: "private-hash", CreateRequest: []byte(`{"internal":"request"}`), ApplicationCredentialSecretEnc: "encrypted-secret", KubeconfigPublicKey: "test-recipient"})
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "cid", got["cluster_uuid"])
	for _, key := range []string{"id", "cluster_subdomain_hash", "create_request", "application_credential_secret_enc", "kubeconfig_public_key"} {
		assert.NotContains(t, got, key)
	}
	assert.NotContains(t, string(data), "encrypted-secret")
}

func TestCredentialAndBootstrapRecordsOmitPersistenceFieldsFromJSON(t *testing.T) {
	for name, record := range map[string]any{
		"cluster secret":  ClusterSecret{ClusterUUID: "cid", CredentialID: "credential", SecretEnc: "sealed"},
		"bootstrap token": NodeBootstrapToken{ClusterUUID: "cid", TokenHash: "hash", Role: "worker"},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(record)
			require.NoError(t, err)
			assert.JSONEq(t, "{}", string(data))
		})
	}
}
