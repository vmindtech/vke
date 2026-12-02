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

// APIEndpointsConfig says where OpenStack is. Keystone is the only service with an address here: compute,
// network, load balancer and block storage are read from Keystone's service catalog by service type.
type APIEndpointsConfig struct {
	// IdentityEndpoint is Keystone. VKE reaches it there and so do the nodes of every cluster: the first
	// master is handed this address to authenticate the cluster's application credential at.
	IdentityEndpoint string
	// CatalogInterface is the endpoint interface read from the catalog: public (the default), internal
	// or admin.
	CatalogInterface string
	// CatalogRegion picks the region when the catalog lists a service in more than one.
	CatalogRegion string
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

// NodeBootstrapConfig is about the single-use token in a new node's user data, the only sensitive value
// written there. Nova keeps user data for the life of the instance and serves it from the metadata
// service to anything on the node that asks, so join secrets are never written into it; there is no
// setting for that.
type NodeBootstrapConfig struct {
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
