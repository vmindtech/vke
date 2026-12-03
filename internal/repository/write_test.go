package repository

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vmindtech/vke/internal/model"
)

func TestRepositoryInserts(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, table string
		call        func(*repositoryDB) error
	}{
		{"cluster", "clusters", func(d *repositoryDB) error {
			return NewClusterRepository(d).CreateCluster(ctx, &model.Cluster{ClusterUUID: "cid"})
		}},
		{"audit", "audit_log", func(d *repositoryDB) error {
			return NewAuditLogRepository(d).CreateAuditLog(ctx, &model.AuditLog{ClusterUUID: "cid", Event: "create"})
		}},
		{"node group", "node_groups", func(d *repositoryDB) error {
			return NewNodeGroupsRepository(d).CreateNodeGroups(ctx, &model.NodeGroups{ClusterUUID: "cid", NodeGroupUUID: "ng"})
		}},
		{"resource", "resources", func(d *repositoryDB) error {
			return NewResourcesRepository(d).CreateResource(ctx, &model.Resource{ClusterUUID: "cid", ResourceType: "port", ResourceUUID: "port-1"})
		}},
		{"error", "errors", func(d *repositoryDB) error {
			return NewErrorRepository(d).CreateError(ctx, &model.Error{ClusterUUID: "cid", ErrorMessage: "failed"})
		}},
		{"job", "jobs", func(d *repositoryDB) error {
			return NewJobsRepository(d).CreateJob(ctx, &model.Job{ClusterUUID: "cid", JobUUID: "job", IdempotencyKey: "key"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, fail := range []bool{false, true} {
				boom := errors.New("insert failed")
				step := sqlStep{pattern: "^INSERT INTO `" + tc.table + "` \\(.*\\) VALUES \\(.*\\)$", affected: 1, check: func(t *testing.T, args []driver.NamedValue) {
					values := []any{}
					for _, a := range args {
						values = append(values, a.Value)
					}
					assert.Contains(t, values, "cid")
				}}
				if fail {
					step.err = boom
				}
				db, _ := newRepositoryDB(t, step)
				err := tc.call(db)
				if fail {
					require.ErrorIs(t, err, boom)
				} else {
					require.NoError(t, err)
				}
			}
		})
	}
}

func TestRepositoryUpdates(t *testing.T) {
	ctx := context.Background()
	next := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, pattern string
		values        []any
		call          func(*repositoryDB) error
	}{
		{"cluster", "^UPDATE `clusters` SET .* WHERE `clusters`.`cluster_uuid` = \\?$", []any{"cid", "renamed"}, func(d *repositoryDB) error {
			cl := &model.Cluster{ClusterUUID: "cid", ClusterName: "renamed"}
			start := time.Now()
			err := NewClusterRepository(d).UpdateCluster(ctx, cl)
			assert.False(t, cl.ClusterUpdateDate.Before(start))
			return err
		}},
		{"delete cluster", "^UPDATE `clusters` SET .* WHERE `clusters`.`cluster_uuid` = \\?$", []any{"Deleted", "COMPLETED", "cid"}, func(d *repositoryDB) error {
			return NewClusterRepository(d).DeleteUpdateCluster(ctx, &model.Cluster{ClusterStatus: "Deleted", DeleteState: "COMPLETED", ClusterDeleteDate: next}, "cid")
		}},
		{"clear matching LB", "^UPDATE `clusters` SET `cluster_loadbalancer_uuid`=\\? WHERE cluster_uuid = \\? AND cluster_loadbalancer_uuid = \\?$", []any{"", "cid", "lb"}, func(d *repositoryDB) error {
			return NewClusterRepository(d).ClearLoadbalancerUUIDIfMatches(ctx, "cid", "lb")
		}},
		{"node group", "^UPDATE `node_groups` SET .* WHERE `node_groups`.`node_group_uuid` = \\?$", []any{"ng", "workers"}, func(d *repositoryDB) error {
			return NewNodeGroupsRepository(d).UpdateNodeGroups(ctx, &model.NodeGroups{NodeGroupUUID: "ng", NodeGroupName: "workers"})
		}},
		{"resource UUID", "^UPDATE `resources` SET `resource_uuid`=\\? WHERE cluster_uuid = \\? AND resource_type = \\?$", []any{"port-1", "cid", "port"}, func(d *repositoryDB) error {
			return NewResourcesRepository(d).SetResourceUUIDByClusterAndType(ctx, "cid", "port", "port-1")
		}},
		{"delete exact resource", "^DELETE FROM `resources` WHERE cluster_uuid = \\? AND resource_type = \\? AND resource_uuid = \\?$", []any{"cid", "port", "port-1"}, func(d *repositoryDB) error {
			return NewResourcesRepository(d).DeleteResourcesByClusterTypeAndUUID(ctx, "cid", "port", "port-1")
		}},
		{"job queued", "^UPDATE `jobs` SET .* WHERE `jobs`.`job_uuid` = \\?$", []any{next, "QUEUED", "job"}, func(d *repositoryDB) error { return NewJobsRepository(d).MarkJobQueued(ctx, "job", next) }},
		{"job succeeded clears error", "^UPDATE `jobs` SET `status`=\\?,`last_error`=\\?,`updated_at`=\\? WHERE `jobs`.`job_uuid` = \\?$", []any{"", "SUCCEEDED", "job"}, func(d *repositoryDB) error { return NewJobsRepository(d).MarkJobSucceeded(ctx, "job") }},
		{"job failed", "^UPDATE `jobs` SET .* WHERE `jobs`.`job_uuid` = \\?$", []any{int64(2), "retryable", next, "FAILED", "job"}, func(d *repositoryDB) error {
			return NewJobsRepository(d).MarkJobFailed(ctx, "job", "retryable", next, 2)
		}},
		{"heartbeat only owned running job", "^UPDATE `jobs` SET .* WHERE job_uuid = \\? AND locked_by = \\? AND status = \\?$", []any{"job", "worker-1", "RUNNING"}, func(d *repositoryDB) error { return NewJobsRepository(d).TouchJobLock(ctx, "job", "worker-1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, fail := range []bool{false, true} {
				boom := errors.New("update failed")
				step := sqlStep{pattern: tc.pattern, affected: 1, check: func(t *testing.T, args []driver.NamedValue) {
					values := []any{}
					for _, a := range args {
						values = append(values, a.Value)
					}
					for _, want := range tc.values {
						assert.Contains(t, values, want)
					}
				}}
				if fail {
					step.err = boom
				}
				db, _ := newRepositoryDB(t, step)
				err := tc.call(db)
				if fail {
					require.ErrorIs(t, err, boom)
				} else {
					require.NoError(t, err)
				}
			}
		})
	}
}

func TestKubeconfigWrites(t *testing.T) {
	const cid = "cluster-id"
	const encoded = "new-config"
	boom := errors.New("database unavailable")
	remove := sqlStep{query: "DELETE FROM `kubeconfigs` WHERE cluster_uuid = ?", args: []any{cid}}
	lookup := sqlStep{query: "SELECT * FROM `kubeconfigs` WHERE cluster_uuid = ? ORDER BY `kubeconfigs`.`id` LIMIT ?", args: []any{cid, int64(1)}, columns: []string{"id"}}
	existing := lookup
	existing.rows = [][]driver.Value{{int64(3)}}
	insert := sqlStep{pattern: "^INSERT INTO `kubeconfigs` ", check: func(t *testing.T, args []driver.NamedValue) {
		require.GreaterOrEqual(t, len(args), 2)
		assert.Equal(t, cid, args[0].Value)
		assert.Equal(t, encoded, args[1].Value)
	}}
	update := sqlStep{query: "UPDATE `kubeconfigs` SET `kubeconfig`=?,`update_date`=? WHERE cluster_uuid = ?", check: func(t *testing.T, args []driver.NamedValue) {
		require.Len(t, args, 3)
		assert.Equal(t, encoded, args[0].Value)
		assert.IsType(t, time.Time{}, args[1].Value)
		assert.Equal(t, cid, args[2].Value)
	}}
	fail := func(s sqlStep) sqlStep { s.err = boom; return s }
	for _, tc := range []struct {
		name    string
		create  bool
		steps   []sqlStep
		wantErr error
	}{
		{"create replaces old row", true, []sqlStep{remove, insert}, nil},
		{"delete fails", true, []sqlStep{fail(remove)}, boom},
		{"replacement insert fails", true, []sqlStep{remove, fail(insert)}, boom},
		{"update existing row", false, []sqlStep{existing, update}, nil},
		{"update creates missing row", false, []sqlStep{lookup, insert}, nil},
		{"lookup fails", false, []sqlStep{fail(lookup)}, boom},
		{"update fails", false, []sqlStep{existing, fail(update)}, boom},
		{"missing row insert fails", false, []sqlStep{lookup, fail(insert)}, boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, script := newRepositoryDB(t, tc.steps...)
			repo := NewKubeconfigRepository(db)
			var err error
			if tc.create {
				err = repo.CreateKubeconfig(context.Background(), &model.Kubeconfigs{ClusterUUID: cid, KubeConfig: encoded})
			} else {
				err = repo.UpdateKubeconfig(context.Background(), cid, encoded)
			}
			require.ErrorIs(t, err, tc.wantErr)
			assert.True(t, script.began)
			assert.Equal(t, tc.wantErr == nil, script.committed)
			assert.Equal(t, tc.wantErr != nil, script.rolledBack)
		})
	}
}

func TestClaimJobAndRetireIdempotencyKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows int64
		err  error
	}{{"acquired", 1, nil}, {"held by another worker", 0, nil}, {"database failure", 0, errors.New("failed")}} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			db, _ := newRepositoryDB(t, sqlStep{query: "UPDATE `jobs` SET `status`=?,`locked_by`=?,`locked_at`=?,`updated_at`=? WHERE job_uuid = ? AND (status <> ? OR locked_at IS NULL OR locked_at < ?)", affected: tc.rows, err: tc.err, check: func(t *testing.T, args []driver.NamedValue) {
				require.Len(t, args, 7)
				assert.Equal(t, "worker", args[1].Value)
				assert.Equal(t, "RUNNING", args[0].Value)
				assert.Equal(t, "job", args[4].Value)
				assert.Equal(t, "RUNNING", args[5].Value)
				lockedAt, ok := args[2].Value.(time.Time)
				require.True(t, ok, "locked_at must be a timestamp")
				assert.WithinDuration(t, start, lockedAt, time.Second)
				staleBefore, ok := args[6].Value.(time.Time)
				require.True(t, ok, "stale-lock cutoff must be a timestamp")
				assert.Equal(t, lockedAt.Add(-3*time.Minute), staleBefore)
			}})
			got, err := NewJobsRepository(db).TryMarkJobStarted(context.Background(), "job", "worker", 3*time.Minute)
			assert.Equal(t, tc.rows > 0, got)
			require.ErrorIs(t, err, tc.err)
		})
	}
	db, _ := newRepositoryDB(t, sqlStep{query: "UPDATE `jobs` SET `idempotency_key`=?,`updated_at`=? WHERE `jobs`.`job_uuid` = ?", affected: 1, check: func(t *testing.T, args []driver.NamedValue) {
		require.Len(t, args, 3)
		assert.Regexp(t, `^retired:job:[0-9]+$`, args[0].Value)
		assert.Equal(t, "job", args[2].Value)
	}})
	require.NoError(t, NewJobsRepository(db).RetireIdempotencyKey(context.Background(), "job"))
}

func TestRepositoryCompositionAndTransactions(t *testing.T) {
	for _, tc := range []struct {
		name                string
		beginErr, commitErr error
	}{{"success", nil, nil}, {"begin error", errors.New("begin failed"), nil}, {"commit error", nil, errors.New("commit failed")}} {
		t.Run(tc.name, func(t *testing.T) {
			db, script := newRepositoryDB(t)
			script.beginErr = tc.beginErr
			script.commitErr = tc.commitErr
			cl, au, kc, ng, rs, er, jb := NewClusterRepository(db), NewAuditLogRepository(db), NewKubeconfigRepository(db), NewNodeGroupsRepository(db), NewResourcesRepository(db), NewErrorRepository(db), NewJobsRepository(db)
			secrets := NewSecretsRepository(db)
			r := NewRepository(db, cl, au, kc, ng, rs, er, jb, secrets)
			assert.Same(t, cl, r.Cluster())
			assert.Same(t, au, r.AuditLog())
			assert.Same(t, kc, r.Kubeconfig())
			assert.Same(t, ng, r.NodeGroups())
			assert.Same(t, rs, r.Resources())
			assert.Same(t, er, r.Error())
			assert.Same(t, jb, r.Jobs())
			assert.Same(t, secrets, r.Secrets())
			tx, err := r.StartDBTransaction(context.Background())
			assert.True(t, script.began)
			if tc.beginErr != nil {
				require.ErrorIs(t, err, tc.beginErr)
				assert.Nil(t, tx)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, tx)
			require.ErrorIs(t, r.CommitDBTransaction(tx), tc.commitErr)
			assert.True(t, script.committed)
		})
	}
}
