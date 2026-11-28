package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// LogMode keeps the recorder in place for queries built with Debug(), which swaps the logger for the one
// LogMode returns.
func (r *sqlRecorder) LogMode(logger.LogLevel) logger.Interface { return r }

func newDryRunDB(t *testing.T) (dryRunInstance, *sqlRecorder) {
	t.Helper()
	// sql.Open does not connect; DryRun never executes the statement.
	sqlDB, err := sql.Open("mysql", "user:pass@tcp(127.0.0.1:1)/vke")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	recorder := &sqlRecorder{Interface: logger.Discard}
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}),
		&gorm.Config{DryRun: true, DisableAutomaticPing: true, Logger: recorder, SkipDefaultTransaction: true})
	require.NoError(t, err)
	return dryRunInstance{db: db}, recorder
}

type lookup struct {
	name string
	run  func(db dryRunInstance, id string) error
	// column the ID must be compared with, whatever the ID is
	column string
}

func lookups(ctx context.Context) []lookup {
	return []lookup{
		{"cluster by uuid", func(db dryRunInstance, id string) error {
			_, err := NewClusterRepository(db).GetClusterByUUID(ctx, id)
			return err
		}, "cluster_uuid"},
		{"clusters of project", func(db dryRunInstance, id string) error {
			_, err := NewClusterRepository(db).GetClustersByProjectId(ctx, id)
			return err
		}, "cluster_project_uuid"},
		{"kubeconfig of cluster", func(db dryRunInstance, id string) error {
			_, err := NewKubeconfigRepository(db).GetKubeconfigByUUID(ctx, id)
			return err
		}, "cluster_uuid"},
		{"node group by uuid", func(db dryRunInstance, id string) error {
			_, err := NewNodeGroupsRepository(db).GetNodeGroupByUUID(ctx, id)
			return err
		}, "node_group_uuid"},
		{"cluster of node group", func(db dryRunInstance, id string) error {
			_, err := NewNodeGroupsRepository(db).GetClusterProjectUUIDByNodeGroupUUID(ctx, id)
			return err
		}, "node_group_uuid"},
		{"node groups of cluster", func(db dryRunInstance, id string) error {
			_, err := NewNodeGroupsRepository(db).GetNodeGroupsByClusterUUID(ctx, id, "", "")
			return err
		}, "cluster_uuid"},
		{"errors of cluster", func(db dryRunInstance, id string) error {
			_, err := NewErrorRepository(db).GetErrorsByClusterUUID(ctx, id)
			return err
		}, "cluster_uuid"},
		{"job by uuid", func(db dryRunInstance, id string) error {
			_, err := NewJobsRepository(db).GetJobByUUID(ctx, id)
			return err
		}, "job_uuid"},
		{"job by idempotency key", func(db dryRunInstance, id string) error {
			_, err := NewJobsRepository(db).GetJobByIdempotencyKey(ctx, id)
			return err
		}, "idempotency_key"},
	}
}

// gorm drops zero-valued fields from a struct condition. Written as Where(&model.Cluster{ClusterUUID: id}),
// these lookups lost their WHERE for an empty ID and returned the first cluster, kubeconfig or node group in
// the table (or every row), whoever owns it. The ID is a condition whatever its value.
func TestLookups_EmptyIDIsStillACondition(t *testing.T) {
	for _, tt := range lookups(context.Background()) {
		for _, id := range []string{"", "id-1"} {
			t.Run(tt.name+"/id="+id, func(t *testing.T) {
				db, recorder := newDryRunDB(t)
				require.NoError(t, tt.run(db, id))
				require.NotEmpty(t, recorder.last, "no statement recorded")
				assert.Contains(t, recorder.last, tt.column+" = '"+id+"'")
			})
		}
	}
}

func TestGetClustersByProjectId_SkipsDeletedClusters(t *testing.T) {
	db, recorder := newDryRunDB(t)
	_, err := NewClusterRepository(db).GetClustersByProjectId(context.Background(), "p1")
	require.NoError(t, err)
	assert.Contains(t, recorder.last, "cluster_project_uuid = 'p1'")
	assert.Contains(t, recorder.last, "`cluster_status` <> 'Deleted'")
}

func TestGetNodeGroupsByClusterUUID_OptionalFilters(t *testing.T) {
	for _, tt := range []struct {
		name     string
		nodeType string
		status   string
		contains []string
		excludes []string
	}{
		{"no filter", "", "", nil, []string{"node_groups_status", "node_groups_type"}},
		{"status", "", "Active", []string{"node_groups_status = 'Active'"}, []string{"node_groups_type"}},
		{"type", "worker", "", []string{"node_groups_type = 'worker'"}, []string{"node_groups_status"}},
		{"both", "master", "Active", []string{"node_groups_status = 'Active'", "node_groups_type = 'master'"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, recorder := newDryRunDB(t)
			_, err := NewNodeGroupsRepository(db).GetNodeGroupsByClusterUUID(context.Background(), "cid-1", tt.nodeType, tt.status)
			require.NoError(t, err)
			assert.Contains(t, recorder.last, "cluster_uuid = 'cid-1'")
			for _, want := range tt.contains {
				assert.Contains(t, recorder.last, want)
			}
			for _, unwanted := range tt.excludes {
				assert.NotContains(t, recorder.last, unwanted)
			}
		})
	}
}
