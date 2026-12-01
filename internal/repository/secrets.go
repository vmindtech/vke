package repository

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/pkg/mysqldb"
)

type ISecretsRepository interface {
	// PutSecret stores the secret for (cluster, purpose), replacing any previous one.
	PutSecret(ctx context.Context, secret *model.ClusterSecret) error
	// GetSecret returns the unexpired secret for (cluster, purpose), or gorm.ErrRecordNotFound.
	GetSecret(ctx context.Context, clusterUUID, purpose string) (*model.ClusterSecret, error)
	// DeleteSecrets removes the cluster's secrets for the given purposes; no purposes means all of them.
	DeleteSecrets(ctx context.Context, clusterUUID string, purposes ...string) error
	// DeleteExpiredSecrets removes every secret whose expires_at is not after now and returns how many.
	DeleteExpiredSecrets(ctx context.Context, now time.Time) (int64, error)

	// PutBootstrapToken stores a node bootstrap token row. A cluster can have several at once, one per
	// node that is starting.
	PutBootstrapToken(ctx context.Context, token *model.NodeBootstrapToken) error
	// GetBootstrapTokenByHash returns the unexpired bootstrap token with this hash, or
	// gorm.ErrRecordNotFound. The hash is all a node presents: the row says which cluster it is for.
	GetBootstrapTokenByHash(ctx context.Context, tokenHash string) (*model.NodeBootstrapToken, error)
	// ConsumeBootstrapToken deletes the token and reports whether this call was the one that removed it.
	// False means it was already used or reaped: the caller must hand out nothing.
	ConsumeBootstrapToken(ctx context.Context, id int64) (bool, error)
	// DeleteExpiredBootstrapTokens removes every bootstrap token whose expires_at is not after now and
	// returns how many.
	DeleteExpiredBootstrapTokens(ctx context.Context, now time.Time) (int64, error)
}

type SecretsRepository struct {
	mysqlInstance mysqldb.IMysqlInstance
}

func NewSecretsRepository(mysqlInstance mysqldb.IMysqlInstance) *SecretsRepository {
	return &SecretsRepository{mysqlInstance: mysqlInstance}
}

func (s *SecretsRepository) PutSecret(ctx context.Context, secret *model.ClusterSecret) error {
	if secret.CreatedAt.IsZero() {
		secret.CreatedAt = time.Now()
	}
	return s.mysqlInstance.Database().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.
			Where("cluster_uuid = ? AND purpose = ?", secret.ClusterUUID, secret.Purpose).
			Delete(&model.ClusterSecret{}).Error; err != nil {
			return err
		}
		return tx.Create(secret).Error
	})
}

func (s *SecretsRepository) GetSecret(ctx context.Context, clusterUUID, purpose string) (*model.ClusterSecret, error) {
	var secret model.ClusterSecret
	err := s.mysqlInstance.Database().WithContext(ctx).
		Where("cluster_uuid = ? AND purpose = ? AND expires_at > ?", clusterUUID, purpose, time.Now()).
		First(&secret).
		Error
	if err != nil {
		return nil, err
	}
	return &secret, nil
}

func (s *SecretsRepository) DeleteSecrets(ctx context.Context, clusterUUID string, purposes ...string) error {
	q := s.mysqlInstance.Database().WithContext(ctx).Where("cluster_uuid = ?", clusterUUID)
	if len(purposes) > 0 {
		q = q.Where("purpose IN ?", purposes)
	}
	return q.Delete(&model.ClusterSecret{}).Error
}

func (s *SecretsRepository) DeleteExpiredSecrets(ctx context.Context, now time.Time) (int64, error) {
	res := s.mysqlInstance.Database().WithContext(ctx).
		Where("expires_at <= ?", now).
		Delete(&model.ClusterSecret{})
	return res.RowsAffected, res.Error
}

func (s *SecretsRepository) PutBootstrapToken(ctx context.Context, token *model.NodeBootstrapToken) error {
	if token.CreatedAt.IsZero() {
		token.CreatedAt = time.Now()
	}
	return s.mysqlInstance.Database().WithContext(ctx).Create(token).Error
}

func (s *SecretsRepository) GetBootstrapTokenByHash(ctx context.Context, tokenHash string) (*model.NodeBootstrapToken, error) {
	var token model.NodeBootstrapToken
	err := s.mysqlInstance.Database().WithContext(ctx).
		Where("token_hash = ? AND expires_at > ?", tokenHash, time.Now()).
		First(&token).
		Error
	if err != nil {
		return nil, err
	}
	return &token, nil
}

func (s *SecretsRepository) ConsumeBootstrapToken(ctx context.Context, id int64) (bool, error) {
	res := s.mysqlInstance.Database().WithContext(ctx).
		Where("id = ?", id).
		Delete(&model.NodeBootstrapToken{})
	return res.RowsAffected == 1, res.Error
}

func (s *SecretsRepository) DeleteExpiredBootstrapTokens(ctx context.Context, now time.Time) (int64, error) {
	res := s.mysqlInstance.Database().WithContext(ctx).
		Where("expires_at <= ?", now).
		Delete(&model.NodeBootstrapToken{})
	return res.RowsAffected, res.Error
}
