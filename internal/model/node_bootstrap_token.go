package model

import "time"

// NodeBootstrapToken lets one new node fetch, once, what it needs to join its cluster. Only the SHA-256
// of the token is stored; the token itself exists in that node's user data and nowhere else. The row is
// deleted when the node redeems it, and by the worker's reaper once expires_at passes.
//
// The row also says what the node is. User data names neither the cluster nor the node's part in it, so
// this is where VKE remembers them until the node asks.
type NodeBootstrapToken struct {
	ID          int64  `json:"-" gorm:"primary_key;auto_increment"`
	ClusterUUID string `json:"-" gorm:"column:cluster_uuid;type:varchar(36)"`
	TokenHash   string `json:"-" gorm:"column:token_hash;type:char(64)"`
	Role        string `json:"-" gorm:"column:role;type:varchar(16)"`
	// AgentType is the RKE2 role the node starts as: server or agent.
	AgentType string `json:"-" gorm:"column:agent_type;type:varchar(16)"`
	// KubeVersion is the RKE2 version the node installs.
	KubeVersion string `json:"-" gorm:"column:kube_version;type:varchar(64)"`
	// ServerAddress is the cluster API address the node registers with.
	ServerAddress string `json:"-" gorm:"column:server_address;type:varchar(255)"`
	// NodeLabels and NodeTaints are comma-separated, the way RKE2 takes them.
	NodeLabels string    `json:"-" gorm:"column:node_labels;type:text"`
	NodeTaints string    `json:"-" gorm:"column:node_taints;type:text"`
	ExpiresAt  time.Time `json:"-" gorm:"column:expires_at;type:datetime"`
	CreatedAt  time.Time `json:"-" gorm:"column:created_at;type:datetime"`
}

func (NodeBootstrapToken) TableName() string {
	return "node_bootstrap_tokens"
}
