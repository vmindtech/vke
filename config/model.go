package config

import (
	"time"

	"golang.org/x/text/language"
)

const (
	productionEnv = "production"
)

type WebConfig struct {
	AppName  string
	Port     string
	Env      string
	Version  string
	Endpoint string
}

type LogstashConfig struct {
	Host string
	Port int
}

type LanguageConfig struct {
	Default   language.Tag
	Languages []language.Tag
}

type MysqlDBConfig struct {
	URL string
}

type RabbitMQConfig struct {
	URL       string
	QueueName string
	// Concurrency is how many jobs the worker processes in parallel (delete/create can overlap across clusters).
	Concurrency int
}

type EncryptionConfig struct {
	Key string
}

type APIEndpointsConfig struct {
	ComputeEndpoint      string
	NetworkEndpoint      string
	LoadBalancerEndpoint string
	IdentityEndpoint     string
	BlockStorageEndpoint string
	EnvoyEndpoint        string
}

type CloudflareConfig struct {
	CfToken string
	ZoneID  string
	Domain  string
}

type ImageRef struct {
	ImageRef string
}

type PublicNetworkID struct {
	PublicNetworkID string
}

type OpenStackApiConfig struct {
	NovaMicroVersion     string
	LoadbalancerProvider string
}

type VkeAgentConfig struct {
	VkeAgentVersion          string
	ClusterAgentVersion      string
	ClusterAutoscalerVersion string
	CloudProviderVkeVersion  string
}

// CredentialConfig bounds how long VKE can act on a customer project. Each value is enforced by
// Keystone (application credential expires_at) or by the worker's reaper, not only by VKE's own cleanup.
type CredentialConfig struct {
	// ProvisionTTL is the lifetime of the credential the worker uses to build a cluster.
	ProvisionTTL time.Duration
	// DeleteTTL is the lifetime of the credential minted when a cluster delete is requested.
	DeleteTTL time.Duration
	// RequireKubeconfigPublicKey rejects create requests without a kubeconfig public key, so that
	// VKE never stores a kubeconfig it can decrypt for a new cluster.
	RequireKubeconfigPublicKey bool
}

// NodeBootstrapConfig controls what a new node's user data carries. Nova keeps user data for the life
// of the instance and serves it from the metadata service to anything on the node that asks.
type NodeBootstrapConfig struct {
	// TokenEnabled puts a single-use token in user data instead of the join secrets themselves; the
	// node trades it for them over the VKE API. It needs a vke-agent release that knows --bootstrapToken
	// (VKE_AGENT_VERSION): an older agent rejects the flag and the node never joins.
	TokenEnabled bool
	// TokenTTL is how long a node has, from the moment its server is requested, to redeem its token.
	TokenTTL time.Duration
}

type OpenStackRolesConfig struct {
	OpenstackLoadbalancerRole string
	OpenstackMemberOrUserRole string
}

func (w WebConfig) IsProductionEnv() bool {
	return w.Env == productionEnv
}
