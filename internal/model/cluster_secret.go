package model

import "time"

// ClusterSecret is a short-lived, sealed credential staged for one cluster operation (create or delete).
// Rows are hard-deleted when the operation ends and by the worker's reaper once expires_at passes;
// the credential itself also expires in Keystone, so a row leaked from a backup is already dead.
type ClusterSecret struct {
	ID           int64     `json:"-" gorm:"primary_key;auto_increment"`
	ClusterUUID  string    `json:"-" gorm:"column:cluster_uuid;type:varchar(36)"`
	Purpose      string    `json:"-" gorm:"column:purpose;type:varchar(32)"`
	CredentialID string    `json:"-" gorm:"column:credential_id;type:varchar(64)"`
	SecretEnc    string    `json:"-" gorm:"column:secret_enc;type:text"`
	ExpiresAt    time.Time `json:"-" gorm:"column:expires_at;type:datetime"`
	CreatedAt    time.Time `json:"-" gorm:"column:created_at;type:datetime"`
}

func (ClusterSecret) TableName() string {
	return "cluster_secrets"
}
