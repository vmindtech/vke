package config

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/viper"
	"golang.org/x/text/language"
)

const (
	EnvironmentTypeLocal = "local"
)

var GlobalConfig IConfigureManager

type IConfigureManager interface {
	GetWebConfig() WebConfig
	GetMysqlDBConfig() MysqlDBConfig
	GetRabbitMQConfig() RabbitMQConfig
	GetEncryptionConfig() EncryptionConfig
	GetCloudflareConfig() CloudflareConfig
	GetImageRefConfig() ImageRef
	GetPublicNetworkIDConfig() PublicNetworkID
	GetLanguageConfig() LanguageConfig
	GetEndpointsConfig() APIEndpointsConfig
	GetOpenStackApiConfig() OpenStackApiConfig
	GetVkeAgentConfig() VkeAgentConfig
	GetOpenstackRolesConfig() OpenStackRolesConfig
	GetLogstashConfig() LogstashConfig
	GetCredentialConfig() CredentialConfig
	GetNodeBootstrapConfig() NodeBootstrapConfig
}

type configureManager struct {
	Web                  WebConfig
	Mysql                MysqlDBConfig
	RabbitMQ             RabbitMQConfig
	Encryption           EncryptionConfig
	APIEndpoints         APIEndpointsConfig
	ImageRef             ImageRef
	PublicNetworkID      PublicNetworkID
	Cloudflare           CloudflareConfig
	Language             LanguageConfig
	OpenStackApiConfig   OpenStackApiConfig
	VkeAgentConfig       VkeAgentConfig
	OpenStackRolesConfig OpenStackRolesConfig
	LogstashConfig       LogstashConfig
}

func NewConfigureManager() IConfigureManager {
	configPath := "./"

	if os.Getenv("GO_VAULT_PATH") != "" {
		configPath = os.Getenv("GO_VAULT_PATH")
	}

	configFile := fmt.Sprintf("%sconfig-%s.json", configPath, os.Getenv("golang_env"))
	viper.SetConfigFile(configFile)
	viper.SetConfigType("json")

	_ = viper.ReadInConfig()

	GlobalConfig = &configureManager{
		Web:                  loadWebConfig(),
		Language:             loadLanguageConfig(),
		Mysql:                loadMysqlDBConfig(),
		RabbitMQ:             loadRabbitMQConfig(),
		Encryption:           loadEncryptionConfig(),
		Cloudflare:           loadCloudflareConfig(),
		ImageRef:             loadImageRefConfig(),
		PublicNetworkID:      loadPublicNetworkIDConfig(),
		LogstashConfig:       loadLogstashConfig(),
		APIEndpoints:         loadAPIEndpointsConfig(),
		OpenStackApiConfig:   loadOpenStackApiConfig(),
		VkeAgentConfig:       loadVkeAgentConfig(),
		OpenStackRolesConfig: loadOpenstackRolesConfig(),
	}

	return GlobalConfig
}

func loadWebConfig() WebConfig {
	return WebConfig{
		AppName:  viper.GetString("APP_NAME"),
		Port:     viper.GetString("PORT"),
		Env:      viper.GetString("ENV"),
		Version:  viper.GetString("VERSION"),
		Endpoint: viper.GetString("ENDPOINT"),
	}
}

func loadLanguageConfig() LanguageConfig {
	return LanguageConfig{
		Default: language.English,
		Languages: []language.Tag{
			language.English,
		},
	}
}

func loadCloudflareConfig() CloudflareConfig {
	return CloudflareConfig{
		CfToken: viper.GetString("CLOUDFLARE_AUTH_TOKEN"),
		ZoneID:  viper.GetString("CLOUDFLARE_ZONE_ID"),
		Domain:  viper.GetString("CLOUDFLARE_DOMAIN"),
	}
}

func loadImageRefConfig() ImageRef {
	return ImageRef{
		ImageRef: viper.GetString("IMAGE_REF"),
	}
}

func loadPublicNetworkIDConfig() PublicNetworkID {
	return PublicNetworkID{
		PublicNetworkID: viper.GetString("PUBLIC_NETWORK_ID"),
	}
}

func loadMysqlDBConfig() MysqlDBConfig {
	return MysqlDBConfig{
		URL: viper.GetString("MYSQL_URL"),
	}
}

func loadRabbitMQConfig() RabbitMQConfig {
	conc := viper.GetInt("WORKER_CONCURRENCY")
	if conc <= 0 {
		conc = 8
	}
	if conc > 64 {
		conc = 64
	}
	return RabbitMQConfig{
		URL:         viper.GetString("RABBITMQ_URL"),
		QueueName:   viper.GetString("RABBITMQ_QUEUE"),
		Concurrency: conc,
	}
}

func loadEncryptionConfig() EncryptionConfig {
	return EncryptionConfig{
		Key: viper.GetString("VKE_ENCRYPTION_KEY"),
	}
}

func loadAPIEndpointsConfig() APIEndpointsConfig {
	return APIEndpointsConfig{
		ComputeEndpoint:      viper.GetString("COMPUTE_ENDPOINT"),
		NetworkEndpoint:      viper.GetString("NETWORK_ENDPOINT"),
		LoadBalancerEndpoint: viper.GetString("LOAD_BALANCER_ENDPOINT"),
		IdentityEndpoint:     viper.GetString("IDENTITY_ENDPOINT"),
		BlockStorageEndpoint: viper.GetString("BLOCK_STORAGE_ENDPOINT"),
		EnvoyEndpoint:        viper.GetString("ENVOY_ENDPOINT"),
	}
}

func loadOpenStackApiConfig() OpenStackApiConfig {
	return OpenStackApiConfig{
		NovaMicroVersion:     viper.GetString("NOVA_MICRO_VERSION"),
		LoadbalancerProvider: viper.GetString("LOADBALANCER_PROVIDER"),
	}
}

func loadVkeAgentConfig() VkeAgentConfig {
	return VkeAgentConfig{
		VkeAgentVersion:     viper.GetString("VKE_AGENT_VERSION"),
		ClusterAgentVersion: viper.GetString("CLUSTER_AGENT_VERSION"),
	}
}

func loadOpenstackRolesConfig() OpenStackRolesConfig {
	return OpenStackRolesConfig{
		OpenstackLoadbalancerRole: viper.GetString("OPENSTACK_LOADBALANCER_ADMIN_ROLE"),
		OpenstackMemberOrUserRole: viper.GetString("OPENSTACK_USER_OR_MEMBER_ROLE"),
	}
}

func loadLogstashConfig() LogstashConfig {
	return LogstashConfig{
		Host: viper.GetString("LOGSTASH_HOST"),
		Port: viper.GetInt("LOGSTASH_PORT"),
	}
}

func (c *configureManager) GetWebConfig() WebConfig {
	return c.Web
}

func (c *configureManager) GetLanguageConfig() LanguageConfig {
	return c.Language
}

func (c *configureManager) GetMysqlDBConfig() MysqlDBConfig {
	return c.Mysql
}

func (c *configureManager) GetRabbitMQConfig() RabbitMQConfig {
	return c.RabbitMQ
}

func (c *configureManager) GetEncryptionConfig() EncryptionConfig {
	return c.Encryption
}

func (c *configureManager) GetCloudflareConfig() CloudflareConfig {
	return c.Cloudflare
}

func (c *configureManager) GetImageRefConfig() ImageRef {
	return c.ImageRef
}

func (c *configureManager) GetPublicNetworkIDConfig() PublicNetworkID {
	return c.PublicNetworkID
}

func (c *configureManager) GetEndpointsConfig() APIEndpointsConfig {
	return APIEndpointsConfig{
		ComputeEndpoint:      viper.GetString("COMPUTE_ENDPOINT"),
		NetworkEndpoint:      viper.GetString("NETWORK_ENDPOINT"),
		LoadBalancerEndpoint: viper.GetString("LOAD_BALANCER_ENDPOINT"),
		IdentityEndpoint:     viper.GetString("IDENTITY_ENDPOINT"),
		BlockStorageEndpoint: viper.GetString("BLOCK_STORAGE_ENDPOINT"),
		EnvoyEndpoint:        viper.GetString("ENVOY_ENDPOINT"),
	}
}

func (c *configureManager) GetOpenStackApiConfig() OpenStackApiConfig {
	return OpenStackApiConfig{
		NovaMicroVersion:     viper.GetString("NOVA_MICRO_VERSION"),
		LoadbalancerProvider: viper.GetString("LOADBALANCER_PROVIDER"),
	}
}

func (c *configureManager) GetVkeAgentConfig() VkeAgentConfig {
	return VkeAgentConfig{
		VkeAgentVersion:          viper.GetString("VKE_AGENT_VERSION"),
		ClusterAgentVersion:      viper.GetString("CLUSTER_AGENT_VERSION"),
		ClusterAutoscalerVersion: viper.GetString("CLUSTER_AUTOSCALER_VERSION"),
		CloudProviderVkeVersion:  viper.GetString("CLOUD_PROVIDER_VKE_VERSION"),
	}
}

func (c *configureManager) GetOpenstackRolesConfig() OpenStackRolesConfig {
	return OpenStackRolesConfig{
		OpenstackLoadbalancerRole: viper.GetString("OPENSTACK_LOADBALANCER_ADMIN_ROLE"),
		OpenstackMemberOrUserRole: viper.GetString("OPENSTACK_USER_OR_MEMBER_ROLE"),
	}
}

func (c *configureManager) GetLogstashConfig() LogstashConfig {
	return c.LogstashConfig
}

const (
	defaultProvisionCredentialTTLHours = 6
	defaultDeleteCredentialTTLHours    = 48
)

// GetCredentialConfig reads the TTLs on every call (like the endpoint getters) so tests and config
// reloads take effect; unset or non-positive values fall back to the defaults.
func (c *configureManager) GetCredentialConfig() CredentialConfig {
	return CredentialConfig{
		ProvisionTTL: hoursOrDefault("PROVISION_CREDENTIAL_TTL_HOURS", defaultProvisionCredentialTTLHours),
		DeleteTTL:    hoursOrDefault("DELETE_CREDENTIAL_TTL_HOURS", defaultDeleteCredentialTTLHours),

		RequireKubeconfigPublicKey: viper.GetBool("KUBECONFIG_REQUIRE_PUBLIC_KEY"),
	}
}

const defaultNodeBootstrapTokenTTLMinutes = 30

// GetNodeBootstrapConfig is read on every call, like GetCredentialConfig.
func (c *configureManager) GetNodeBootstrapConfig() NodeBootstrapConfig {
	minutes := viper.GetInt("NODE_BOOTSTRAP_TOKEN_TTL_MINUTES")
	if minutes <= 0 {
		minutes = defaultNodeBootstrapTokenTTLMinutes
	}
	return NodeBootstrapConfig{
		TokenEnabled: viper.GetBool("NODE_BOOTSTRAP_TOKEN_ENABLED"),
		TokenTTL:     time.Duration(minutes) * time.Minute,
	}
}

func hoursOrDefault(key string, def int) time.Duration {
	h := viper.GetInt(key)
	if h <= 0 {
		h = def
	}
	return time.Duration(h) * time.Hour
}
