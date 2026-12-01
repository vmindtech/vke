package resource

import "time"

type ClusterInfoResource struct {
	ClusterName string `json:"cluster_name"`
	ClusterID   string `json:"cluster_id"`
}

type CreateClusterResponse struct {
	ClusterUUID      string `json:"cluster_uuid"`
	ClusterName      string `json:"cluster_name"`
	ClusterStatus    string `json:"cluster_status"`
	JobUUID          string `json:"job_uuid,omitempty"`
	IdempotencyKey   string `json:"idempotency_key,omitempty"`
	// KubeconfigPublicKey is the age public key stored for the cluster, as it is on the cluster's row,
	// not as it was sent. Absent when the cluster has none: its kubeconfig is then readable by VKE.
	KubeconfigPublicKey string `json:"kubeconfig_public_key,omitempty"`
}

type GetClusterDetailsResponse struct {
	ClusterUUID                  string      `json:"cluster_uuid"`
	ClusterName                  string      `json:"cluster_name"`
	ClusterVersion               string      `json:"cluster_version"`
	ClusterStatus                string      `json:"cluster_status"`
	ClusterProjectUUID           string      `json:"cluster_project_uuid"`
	ClusterLoadbalancerUUID      string      `json:"cluster_loadbalancer_uuid"`
	ClusterMasterServerGroup     NodeGroup   `json:"cluster_master_server_group_uuid"`
	ClusterWorkerServerGroups    []NodeGroup `json:"cluster_worker_server_groups_uuid"`
	ClusterSubnets               []string    `json:"cluster_subnets"`
	ClusterEndpoint              string      `json:"cluster_endpoint"`
	ClusterAPIAccess             string      `json:"cluster_api_access"`
	ClusterCertificateExpireDate time.Time   `json:"cluster_certificate_expire_date"`
	// KubeconfigPublicKey is the age public key the cluster's kubeconfig is encrypted to; empty when the
	// cluster has none and its kubeconfig is readable by VKE. It is a public key, not a secret.
	KubeconfigPublicKey string `json:"kubeconfig_public_key"`
}

type GetClusterResponse struct {
	ClusterName                  string    `json:"clusterName"`
	ClusterID                    string    `json:"clusterId"`
	ProjectID                    string    `json:"projectId"`
	KubernetesVersion            string    `json:"kubernetesVersion"`
	ClusterAPIAccess             string    `json:"clusterApiAccess"`
	ClusterStatus                string    `json:"clusterStatus"`
	ClusterSharedSecurityGroup   string    `json:"clusterSharedSecurityGroup"`
	ClusterCertificateExpireDate time.Time `json:"cluster_certificate_expire_date"`
}

type DestroyCluster struct {
	ClusterID         string    `json:"cluster_id"`
	ClusterDeleteDate time.Time `json:"cluster_delete_date"`
	ClusterStatus     string    `json:"cluster_status"`
}

type GetKubeConfigResponse struct {
	ClusterUUID string `json:"cluster_uuid"`
	KubeConfig  string `json:"kubeconfig"`
	// Encryption is "age" when KubeConfig is an armored age file encrypted to the cluster's kubeconfig
	// public key (VKE cannot decrypt it), and empty when KubeConfig is the base64 kubeconfig itself.
	Encryption string `json:"encryption,omitempty"`
}

// NodeBootstrapResponse is what a new node receives in exchange for the bootstrap token in its user data:
// everything it needs to join, since user data says nothing about the cluster or the node.
type NodeBootstrapResponse struct {
	RKE2Token string `json:"rke2Token"`
	// The in-cluster application credential; set only for the first master, which installs the
	// components that use it.
	ApplicationCredentialID     string `json:"applicationCredentialId,omitempty"`
	ApplicationCredentialSecret string `json:"applicationCredentialSecret,omitempty"`

	// What the node is and how it joins. Initialize is true for the first master only.
	Initialize    bool   `json:"initialize"`
	RKE2AgentType string `json:"rke2AgentType"`
	ServerAddress string `json:"serverAddress"`
	KubeVersion   string `json:"kubeVersion"`
	// Comma-separated, the way RKE2 takes them.
	NodeLabels string `json:"nodeLabels,omitempty"`
	NodeTaints string `json:"nodeTaints,omitempty"`

	// Set only for the first master, which registers the cluster with VKE and installs its components.
	// A joining node is not told which cluster it is in.
	ClusterName                   string `json:"clusterName,omitempty"`
	ClusterUUID                   string `json:"clusterUuid,omitempty"`
	ProjectUUID                   string `json:"projectUuid,omitempty"`
	CloudAuthURL                  string `json:"cloudAuthUrl,omitempty"`
	ClusterAutoscalerVersion      string `json:"clusterAutoscalerVersion,omitempty"`
	CloudProviderVkeVersion       string `json:"cloudProviderVkeVersion,omitempty"`
	ClusterAgentVersion           string `json:"clusterAgentVersion,omitempty"`
	LoadBalancerFloatingNetworkID string `json:"loadBalancerFloatingNetworkId,omitempty"`
}

type GetClusterErrorsResponse struct {
	ClusterUUID  string    `json:"cluster_uuid"`
	ErrorMessage string    `json:"error_message"`
	CreatedAt    time.Time `json:"created_at"`
}

type CreateKubeconfigResponse struct {
	ClusterUUID string `json:"cluster_uuid"`
}

type UpdateKubeconfigResponse struct {
	ClusterUUID string `json:"cluster_uuid"`
}

type UpdateClusterResponse struct {
	ClusterUUID string `json:"cluster_uuid"`
}
