package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/pkg/mysqldb"
)

// LegacyRepository is the database access of the one-off migration that brings clusters created by older
// builds to the current storage rules (cmd/migrate-legacy). It is deliberately not part of IRepository:
// the API and the worker never use it.
type LegacyRepository struct {
	mysqlInstance mysqldb.IMysqlInstance
}

func NewLegacyRepository(mysqlInstance mysqldb.IMysqlInstance) *LegacyRepository {
	return &LegacyRepository{mysqlInstance: mysqlInstance}
}

// ErrLegacyRowChanged means a row no longer held the value the migration had read when it came to write:
// something else (a node pushing a kubeconfig, a running job) wrote to it in between. Nothing of that
// cluster's change is kept; running the migration again picks up the new value.
var ErrLegacyRowChanged = errors.New("row changed since it was read")

// LegacyValueChange replaces Old with New in a column, only if the column still holds Old.
type LegacyValueChange struct {
	Old string
	New string
}

// LegacyKubeconfigChange replaces the kubeconfig of one kubeconfigs row.
type LegacyKubeconfigChange struct {
	ID  int
	Old string
	New string
}

// LegacyClusterChange is everything the migration writes for one cluster. Unset fields change nothing.
type LegacyClusterChange struct {
	ClusterUUID   string
	RegisterToken *LegacyValueChange
	AgentToken    *LegacyValueChange
	// KubeconfigPublicKey is stored only if the cluster has none yet.
	KubeconfigPublicKey string
	Kubeconfigs         []LegacyKubeconfigChange
	// ClearCredentialSecret sets clusters.application_credential_secret_enc to NULL.
	ClearCredentialSecret bool
}

// IsEmpty reports whether the change would write nothing.
func (c LegacyClusterChange) IsEmpty() bool {
	return c.RegisterToken == nil && c.AgentToken == nil && c.KubeconfigPublicKey == "" &&
		len(c.Kubeconfigs) == 0 && !c.ClearCredentialSecret
}

type legacyStatement struct {
	sql  string
	args []any
	// guarded statements must change exactly one row, otherwise the value was changed by someone else.
	guarded bool
}

// legacyStatements turns a change into its SQL. The values being replaced are part of each WHERE clause,
// so a row that changed after it was read is left alone.
func legacyStatements(change LegacyClusterChange, now time.Time) []legacyStatement {
	var out []legacyStatement
	if c := change.RegisterToken; c != nil {
		out = append(out, legacyStatement{
			sql:     "UPDATE `clusters` SET `cluster_register_token` = ? WHERE `cluster_uuid` = ? AND `cluster_register_token` = ?",
			args:    []any{c.New, change.ClusterUUID, c.Old},
			guarded: true,
		})
	}
	if c := change.AgentToken; c != nil {
		out = append(out, legacyStatement{
			sql:     "UPDATE `clusters` SET `cluster_agent_token` = ? WHERE `cluster_uuid` = ? AND `cluster_agent_token` = ?",
			args:    []any{c.New, change.ClusterUUID, c.Old},
			guarded: true,
		})
	}
	if change.KubeconfigPublicKey != "" {
		out = append(out, legacyStatement{
			sql:     "UPDATE `clusters` SET `kubeconfig_public_key` = ? WHERE `cluster_uuid` = ? AND (`kubeconfig_public_key` IS NULL OR `kubeconfig_public_key` = '')",
			args:    []any{change.KubeconfigPublicKey, change.ClusterUUID},
			guarded: true,
		})
	}
	for _, k := range change.Kubeconfigs {
		out = append(out, legacyStatement{
			sql:     "UPDATE `kubeconfigs` SET `kubeconfig` = ?, `update_date` = ? WHERE `id` = ? AND `cluster_uuid` = ? AND `kubeconfig` = ?",
			args:    []any{k.New, now, k.ID, change.ClusterUUID, k.Old},
			guarded: true,
		})
	}
	if change.ClearCredentialSecret {
		out = append(out, legacyStatement{
			sql:  "UPDATE `clusters` SET `application_credential_secret_enc` = NULL WHERE `cluster_uuid` = ?",
			args: []any{change.ClusterUUID},
		})
	}
	return out
}

// db returns a session that never logs statements: the ones issued here carry tokens and kubeconfigs as
// values, and gorm's default logger prints the full statement for errors and slow queries.
func (r *LegacyRepository) db(ctx context.Context) *gorm.DB {
	return r.mysqlInstance.Database().Session(&gorm.Session{Logger: logger.Discard}).WithContext(ctx)
}

func legacyClustersQuery(db *gorm.DB, clusterUUIDs []string) *gorm.DB {
	q := db.Order("id")
	if len(clusterUUIDs) > 0 {
		q = q.Where("cluster_uuid IN ?", clusterUUIDs)
	}
	return q
}

// legacyUnfinishedJobsQuery selects the cluster's jobs that can still run: queued, running, or failed
// with attempts left.
func legacyUnfinishedJobsQuery(db *gorm.DB, clusterUUID string) *gorm.DB {
	return db.Model(&model.Job{}).
		Where("cluster_uuid = ? AND (status IN ? OR (status = ? AND attempts < max_attempts))",
			clusterUUID, []string{"QUEUED", "RUNNING"}, "FAILED")
}

func legacyKubeconfigsQuery(db *gorm.DB, clusterUUID string) *gorm.DB {
	return db.Where("cluster_uuid = ?", clusterUUID).Order("id")
}

// ListClusters returns every cluster, deleted ones included, or only the given ones.
func (r *LegacyRepository) ListClusters(ctx context.Context, clusterUUIDs []string) ([]model.Cluster, error) {
	var clusters []model.Cluster
	if err := legacyClustersQuery(r.db(ctx), clusterUUIDs).Find(&clusters).Error; err != nil {
		return nil, err
	}
	return clusters, nil
}

// HasUnfinishedJob reports whether a job of the cluster can still run. Such a job may hold values it read
// earlier and write them back.
func (r *LegacyRepository) HasUnfinishedJob(ctx context.Context, clusterUUID string) (bool, error) {
	var n int64
	err := legacyUnfinishedJobsQuery(r.db(ctx), clusterUUID).Count(&n).Error
	return n > 0, err
}

// ListKubeconfigs returns all kubeconfig rows of the cluster; older builds could leave more than one.
func (r *LegacyRepository) ListKubeconfigs(ctx context.Context, clusterUUID string) ([]model.Kubeconfigs, error) {
	var rows []model.Kubeconfigs
	if err := legacyKubeconfigsQuery(r.db(ctx), clusterUUID).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ApplyClusterChange writes one cluster's change in a single transaction: all of it, or none.
func (r *LegacyRepository) ApplyClusterChange(ctx context.Context, change LegacyClusterChange) error {
	statements := legacyStatements(change, time.Now())
	if len(statements) == 0 {
		return nil
	}
	return r.db(ctx).Transaction(func(tx *gorm.DB) error {
		for _, st := range statements {
			res := tx.Exec(st.sql, st.args...)
			if res.Error != nil {
				return res.Error
			}
			if st.guarded && res.RowsAffected != 1 {
				return ErrLegacyRowChanged
			}
		}
		return nil
	})
}
