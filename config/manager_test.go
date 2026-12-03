package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/language"
)

func TestConfigurationFromFile(t *testing.T) {
	old := GlobalConfig
	t.Cleanup(func() { viper.Reset(); GlobalConfig = old })
	viper.Reset()
	dir := t.TempDir()
	t.Setenv("GO_VAULT_PATH", dir+string(os.PathSeparator))
	t.Setenv("golang_env", "test")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config-test.json"), []byte(`{
	"APP_NAME":"vke","PORT":"8080","ENV":"production","VERSION":"test","VKE_API_ENDPOINT":"https://api.test",
	"MYSQL_URL":"mysql-dsn","RABBITMQ_URL":"amqp://test","RABBITMQ_QUEUE":"jobs","WORKER_CONCURRENCY":12,
	"VKE_ENCRYPTION_KEY":"test-key","CLOUDFLARE_AUTH_TOKEN":"test-token","CLOUDFLARE_ZONE_ID":"zone","CLOUDFLARE_DOMAIN":"example.test",
	"IMAGE_REF":"image","PUBLIC_NETWORK_ID":"public","LOGSTASH_HOST":"127.0.0.1","LOGSTASH_PORT":5044,
	"IDENTITY_ENDPOINT":"https://identity.test","OPENSTACK_ENDPOINT_INTERFACE":"public","OPENSTACK_REGION":"RegionOne",
	"PROVISION_CREDENTIAL_TTL_HOURS":2,"DELETE_CREDENTIAL_TTL_HOURS":8,"KUBECONFIG_REQUIRE_PUBLIC_KEY":true,"NODE_BOOTSTRAP_TOKEN_TTL_MINUTES":12,
	"NOVA_MICRO_VERSION":"2.15","LOADBALANCER_PROVIDER":"ovn","VKE_AGENT_VERSION":"agent","CLUSTER_AGENT_VERSION":"cluster-agent","CLUSTER_AUTOSCALER_VERSION":"autoscaler","CLOUD_PROVIDER_VKE_VERSION":"provider",
	"OPENSTACK_LOADBALANCER_ADMIN_ROLE":"lb-role","OPENSTACK_USER_OR_MEMBER_ROLE":"member"
	}`), 0600))
	c := NewConfigureManager()
	assert.Same(t, c, GlobalConfig)
	assert.Equal(t, WebConfig{AppName: "vke", Port: "8080", Env: "production", Version: "test", Endpoint: "https://api.test"}, c.GetWebConfig())
	assert.True(t, c.GetWebConfig().IsProductionEnv())
	assert.False(t, (WebConfig{Env: "test"}).IsProductionEnv())
	assert.Equal(t, MysqlDBConfig{URL: "mysql-dsn"}, c.GetMysqlDBConfig())
	assert.Equal(t, RabbitMQConfig{URL: "amqp://test", QueueName: "jobs", Concurrency: 12}, c.GetRabbitMQConfig())
	assert.Equal(t, EncryptionConfig{Key: "test-key"}, c.GetEncryptionConfig())
	assert.Equal(t, CloudflareConfig{CfToken: "test-token", ZoneID: "zone", Domain: "example.test"}, c.GetCloudflareConfig())
	assert.Equal(t, ImageRef{ImageRef: "image"}, c.GetImageRefConfig())
	assert.Equal(t, PublicNetworkID{PublicNetworkID: "public"}, c.GetPublicNetworkIDConfig())
	assert.Equal(t, LogstashConfig{Host: "127.0.0.1", Port: 5044}, c.GetLogstashConfig())
	assert.Equal(t, APIEndpointsConfig{IdentityEndpoint: "https://identity.test", CatalogInterface: "public", CatalogRegion: "RegionOne"}, c.GetEndpointsConfig())
	assert.Equal(t, OpenStackApiConfig{NovaMicroVersion: "2.15", LoadbalancerProvider: "ovn"}, c.GetOpenStackApiConfig())
	assert.Equal(t, VkeAgentConfig{VkeAgentVersion: "agent", ClusterAgentVersion: "cluster-agent", ClusterAutoscalerVersion: "autoscaler", CloudProviderVkeVersion: "provider"}, c.GetVkeAgentConfig())
	assert.Equal(t, OpenStackRolesConfig{OpenstackLoadbalancerRole: "lb-role", OpenstackMemberOrUserRole: "member"}, c.GetOpenstackRolesConfig())
	assert.Equal(t, CredentialConfig{ProvisionTTL: 2 * time.Hour, DeleteTTL: 8 * time.Hour, RequireKubeconfigPublicKey: true}, c.GetCredentialConfig())
	assert.Equal(t, NodeBootstrapConfig{TokenTTL: 12 * time.Minute}, c.GetNodeBootstrapConfig())
	assert.Equal(t, LanguageConfig{Default: language.English, Languages: []language.Tag{language.English}}, c.GetLanguageConfig())
}

func TestConfigurationDefaultsAndConcurrencyBounds(t *testing.T) {
	old := GlobalConfig
	t.Cleanup(func() { viper.Reset(); GlobalConfig = old })
	viper.Reset()
	t.Chdir(t.TempDir())
	t.Setenv("GO_VAULT_PATH", "")
	t.Setenv("golang_env", "missing")
	c := NewConfigureManager()
	assert.Equal(t, 8, c.GetRabbitMQConfig().Concurrency)
	assert.Empty(t, c.GetMysqlDBConfig().URL)
	assert.Equal(t, CredentialConfig{ProvisionTTL: 6 * time.Hour, DeleteTTL: 48 * time.Hour}, c.GetCredentialConfig())
	assert.Equal(t, NodeBootstrapConfig{TokenTTL: 30 * time.Minute}, c.GetNodeBootstrapConfig())
	for _, tc := range []struct{ input, want int }{{-1, 8}, {0, 8}, {1, 1}, {64, 64}, {65, 64}} {
		viper.Set("WORKER_CONCURRENCY", tc.input)
		assert.Equal(t, tc.want, loadRabbitMQConfig().Concurrency)
	}
}
