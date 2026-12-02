package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/pkg/mysqldb"
)

type IKubeconfigRepository interface {
	GetKubeconfigByUUID(ctx context.Context, clusterUUID string) (*model.Kubeconfigs, error)
	// CreateKubeconfig stores the cluster's kubeconfig, replacing any row the cluster already has.
	CreateKubeconfig(ctx context.Context, kubeconfig *model.Kubeconfigs) error
	// UpdateKubeconfig replaces the cluster's kubeconfig, creating the row when it is missing
	// (for example after stored kubeconfigs were deleted by hand).
	UpdateKubeconfig(ctx context.Context, clusterUUID string, kubeConfig string) error
}

type KubeconfigRepository struct {
	mysqlInstance mysqldb.IMysqlInstance
}

func NewKubeconfigRepository(mysqlInstance mysqldb.IMysqlInstance) *KubeconfigRepository {
	return &KubeconfigRepository{
		mysqlInstance: mysqlInstance,
	}
}

func (k *KubeconfigRepository) GetKubeconfigByUUID(ctx context.Context, clusterUUID string) (*model.Kubeconfigs, error) {
	var kubeconfig model.Kubeconfigs

	err := k.mysqlInstance.
		Database().
		WithContext(ctx).
		Where("cluster_uuid = ?", clusterUUID).
		First(&kubeconfig).
		Error

	if err != nil {
		return nil, err
	}
	return &kubeconfig, nil
}

func (k *KubeconfigRepository) CreateKubeconfig(ctx context.Context, kubeconfig *model.Kubeconfigs) error {
	return k.mysqlInstance.Database().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.
			Where("cluster_uuid = ?", kubeconfig.ClusterUUID).
			Delete(&model.Kubeconfigs{}).Error; err != nil {
			return err
		}
		return tx.Create(kubeconfig).Error
	})
}

func (k *KubeconfigRepository) UpdateKubeconfig(ctx context.Context, clusterUUID string, kubeConfig string) error {
	now := time.Now()
	return k.mysqlInstance.Database().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing model.Kubeconfigs
		err := tx.Where("cluster_uuid = ?", clusterUUID).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Create(&model.Kubeconfigs{
				ClusterUUID: clusterUUID,
				KubeConfig:  kubeConfig,
				CreateDate:  now,
				UpdateDate:  now,
			}).Error
		}
		if err != nil {
			return err
		}
		return tx.Model(&model.Kubeconfigs{}).
			Where("cluster_uuid = ?", clusterUUID).
			Updates(&model.Kubeconfigs{
				KubeConfig: kubeConfig,
				UpdateDate: now,
			}).Error
	})
}
