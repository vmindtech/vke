package model

import "time"

// NodeBootstrapToken lets one new node fetch, once, what it needs to join its cluster. Only the SHA-256
// of the token is stored; the token itself exists in that node's user data and nowhere else. The row is
// deleted when the node redeems it, and by the worker's reaper once expires_at passes.
type NodeBootstrapToken struct {
	ID          int64     `json:"-" gorm:"primary_key;auto_increment"`
	ClusterUUID string    `json:"-" gorm:"column:cluster_uuid;type:varchar(36)"`
	TokenHash   string    `json:"-" gorm:"column:token_hash;type:char(64)"`
	Role        string    `json:"-" gorm:"column:role;type:varchar(16)"`
	ExpiresAt   time.Time `json:"-" gorm:"column:expires_at;type:datetime"`
	CreatedAt   time.Time `json:"-" gorm:"column:created_at;type:datetime"`
}

func (NodeBootstrapToken) TableName() string {
	return "node_bootstrap_tokens"
}
