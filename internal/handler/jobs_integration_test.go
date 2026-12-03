//go:build integration

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/testutil"
	"github.com/vmindtech/vke/pkg/queue"
)

// Tests the HTTP-to-broker boundary with mocked persistence and cluster services.
func TestClusterJobs_PublishToLocalBroker(t *testing.T) {
	u := os.Getenv("VKE_TEST_RABBITMQ_URL")
	if u == "" {
		t.Skip("set VKE_TEST_RABBITMQ_URL to a disposable local RabbitMQ broker")
	}
	parsed, err := url.Parse(u)
	require.NoError(t, err)
	require.Contains(t, []string{"localhost", "127.0.0.1", "::1"}, parsed.Hostname())
	conn, err := amqp.Dial(u)
	require.NoError(t, err)
	defer conn.Close()
	ch, err := conn.Channel()
	require.NoError(t, err)
	defer ch.Close()
	for _, action := range []string{"create", "delete"} {
		t.Run(action, func(t *testing.T) {
			name := "vke-handler-test-" + uuid.NewString()
			t.Cleanup(func() { _, err := ch.QueueDelete(name, false, false, false); assert.NoError(t, err) })
			testutil.SetConfig(t, map[string]any{"RABBITMQ_URL": u, "RABBITMQ_QUEUE": name})
			h, m := newHandlerMocks(t)
			app := fiber.New()
			var saved model.Job
			save := m.jobs.EXPECT().CreateJob(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, job *model.Job) error {
				saved = *job
				return nil
			})
			var req *http.Request
			if action == "create" {
				gomock.InOrder(
					m.cluster.EXPECT().AuthorizeProject(gomock.Any(), "tok", "project").Return(nil),
					m.jobs.EXPECT().GetJobByIdempotencyKey(gomock.Any(), "client-key").Return(nil, errors.New("not found")),
					m.cluster.EXPECT().InitCreateCluster(gomock.Any(), "tok", gomock.Any(), gomock.Any()).Return(nil),
					save,
					m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, id string) (*model.Cluster, error) {
						assert.Equal(t, saved.ClusterUUID, id)
						return &model.Cluster{ClusterUUID: id, KubeconfigPublicKey: "stored-recipient"}, nil
					}),
				)
				app.Post("/api/v1/cluster", h.CreateCluster)
				req = httptest.NewRequest(http.MethodPost, "/api/v1/cluster", strings.NewReader(`{"clusterName":"demo","projectId":"project"}`))
			} else {
				gomock.InOrder(
					m.cluster.EXPECT().GetCluster(gomock.Any(), "tok", "cid").Return(resource.GetClusterResponse{ClusterID: "cid", ProjectID: "project"}, nil),
					m.cluster.EXPECT().IssueDeleteCredential(gomock.Any(), "tok", "cid").Return(nil),
					save,
					m.cluster.EXPECT().RevokeClusterCredentials(gomock.Any(), "tok", "cid").Return(nil),
				)
				app.Delete("/api/v1/cluster/:cluster_id", h.DestroyCluster)
				req = httptest.NewRequest(http.MethodDelete, "/api/v1/cluster/cid", nil)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer tok")
			req.Header.Set("Idempotency-Key", "client-key")
			resp, err := app.Test(req, 10000)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, 200, resp.StatusCode)
			var body struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
			require.NotEmpty(t, saved.JobUUID)
			if action == "create" {
				assert.Equal(t, "client-key", saved.IdempotencyKey)
				assert.Equal(t, saved.JobUUID, body.Data["job_uuid"])
				assert.Equal(t, saved.ClusterUUID, body.Data["cluster_uuid"])
				assert.Equal(t, "CREATING", body.Data["cluster_status"])
				assert.Equal(t, "stored-recipient", body.Data["kubeconfig_public_key"])
			} else {
				assert.Equal(t, "delete_cluster:cid:client-key", saved.IdempotencyKey)
				assert.Equal(t, "project", saved.ProjectUUID)
				assert.Equal(t, "cid", body.Data["cluster_id"])
				assert.Equal(t, "Deleting", body.Data["cluster_status"])
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			deliveries, closeFn, err := queue.NewRabbitMQ(u, name).Consume(ctx, "handler-test", 1)
			require.NoError(t, err)
			defer closeFn()
			select {
			case d, ok := <-deliveries:
				require.True(t, ok)
				var msg request.JobMessage
				require.NoError(t, json.Unmarshal(d.Body, &msg))
				assert.Equal(t, saved.JobUUID, msg.JobUUID)
				require.NoError(t, d.Ack(false))
			case <-ctx.Done():
				t.Fatal("HTTP response succeeded without a broker delivery")
			}
		})
	}
}
