package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/datatypes"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/model"
	repomocks "github.com/vmindtech/vke/internal/repository/mocks"
	"github.com/vmindtech/vke/internal/service"
	svcmocks "github.com/vmindtech/vke/internal/service/mocks"
)

type jobDeliveryMocks struct {
	repo       *repomocks.MockIRepository
	jobs       *repomocks.MockIJobsRepository
	secrets    *repomocks.MockISecretsRepository
	kubeconfig *repomocks.MockIKubeconfigRepository
	errs       *repomocks.MockIErrorRepository
	svc        *svcmocks.MockIClusterService
}

func newJobDelivery(t *testing.T, jobType string, payload any, attempts int) (jobDeliveryMocks, amqp.Delivery) {
	t.Helper()
	ctrl := gomock.NewController(t)
	m := jobDeliveryMocks{
		repo:       repomocks.NewMockIRepository(ctrl),
		jobs:       repomocks.NewMockIJobsRepository(ctrl),
		secrets:    repomocks.NewMockISecretsRepository(ctrl),
		kubeconfig: repomocks.NewMockIKubeconfigRepository(ctrl),
		errs:       repomocks.NewMockIErrorRepository(ctrl),
		svc:        svcmocks.NewMockIClusterService(ctrl),
	}
	m.repo.EXPECT().Jobs().Return(m.jobs).AnyTimes()
	m.repo.EXPECT().Secrets().Return(m.secrets).AnyTimes()
	m.repo.EXPECT().Kubeconfig().Return(m.kubeconfig).AnyTimes()
	m.repo.EXPECT().Error().Return(m.errs).AnyTimes()

	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	m.jobs.EXPECT().GetJobByUUID(gomock.Any(), "job-1").Return(&model.Job{
		JobUUID: "job-1", JobType: jobType, Status: "QUEUED", ClusterUUID: "cid-1",
		Payload: datatypes.JSON(raw), Attempts: attempts, MaxAttempts: 10,
	}, nil)
	m.jobs.EXPECT().TryMarkJobStarted(gomock.Any(), "job-1", gomock.Any(), gomock.Any()).Return(true, nil)

	body, err := json.Marshal(request.JobMessage{JobUUID: "job-1"})
	require.NoError(t, err)
	return m, amqp.Delivery{Body: body}
}

// Delete jobs enqueued by this build carry no token: the service works with the staged delete credential.
func TestHandleDelivery_DeleteJobWithoutTokenRunsWithStagedCredential(t *testing.T) {
	m, d := newJobDelivery(t, "CLUSTER_DELETE", request.DeleteClusterJobPayload{ClusterID: "cid-1"}, 0)
	m.svc.EXPECT().RunDestroyCluster(gomock.Any(), "", "cid-1").Return(nil)
	m.jobs.EXPECT().MarkJobSucceeded(gomock.Any(), "job-1").Return(nil)
	m.jobs.EXPECT().ScrubJobAuthToken(gomock.Any(), "job-1").Return(nil)

	requeue, _, err := handleDelivery(context.Background(), quietLogger(), m.repo, m.svc, d)
	require.NoError(t, err)
	assert.False(t, requeue)
}

// A retried delete still needs its credential; it is only dropped when the job is given up.
func TestHandleDelivery_DeleteRetryKeepsStagedCredential(t *testing.T) {
	m, d := newJobDelivery(t, "CLUSTER_DELETE", request.DeleteClusterJobPayload{ClusterID: "cid-1"}, 0)
	m.svc.EXPECT().RunDestroyCluster(gomock.Any(), "", "cid-1").Return(errors.New("openstack unavailable"))
	m.jobs.EXPECT().MarkJobFailed(gomock.Any(), "job-1", gomock.Any(), gomock.Any(), 1).Return(nil)
	// no DeleteSecrets expectation

	requeue, _, err := handleDelivery(context.Background(), quietLogger(), m.repo, m.svc, d)
	require.Error(t, err)
	assert.True(t, requeue)
}

func TestHandleDelivery_CreateFailuresThatCannotRetryDropStagedCredentials(t *testing.T) {
	create := request.CreateClusterJobPayload{ClusterUUID: "cid-1"}
	for _, tc := range []struct {
		name     string
		err      error
		attempts int
		// attemptsRecorded is what MarkJobFailed stores; MaxAttempts marks the job as exhausted.
		attemptsRecorded int
	}{
		{"provision credential unavailable", fmt.Errorf("%w: expired", service.ErrProvisionCredentialUnavailable), 0, 10},
		{"kubeconfig never arrived", service.ErrKubeconfigTimeout, 0, 10},
		{"attempts exhausted", errors.New("neutron down"), 9, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, d := newJobDelivery(t, "CLUSTER_CREATE", create, tc.attempts)
			m.svc.EXPECT().RunCreateCluster(gomock.Any(), "cid-1").Return(tc.err)
			m.jobs.EXPECT().MarkJobFailed(gomock.Any(), "job-1", gomock.Any(), gomock.Any(), tc.attemptsRecorded).Return(nil)
			m.secrets.EXPECT().DeleteSecrets(gomock.Any(), "cid-1", service.SecretPurposeProvision, service.SecretPurposeCluster).Return(nil)

			requeue, _, err := handleDelivery(context.Background(), quietLogger(), m.repo, m.svc, d)
			require.ErrorIs(t, err, tc.err)
			assert.False(t, requeue, "the job must not be republished")
		})
	}
}

func TestHandleDelivery_CreateRetryKeepsStagedCredentials(t *testing.T) {
	m, d := newJobDelivery(t, "CLUSTER_CREATE", request.CreateClusterJobPayload{ClusterUUID: "cid-1"}, 0)
	m.svc.EXPECT().RunCreateCluster(gomock.Any(), "cid-1").Return(errors.New("neutron down"))
	m.jobs.EXPECT().MarkJobFailed(gomock.Any(), "job-1", gomock.Any(), gomock.Any(), 1).Return(nil)
	// no DeleteSecrets expectation: the next attempt authenticates with the same staged credential

	requeue, _, err := handleDelivery(context.Background(), quietLogger(), m.repo, m.svc, d)
	require.Error(t, err)
	assert.True(t, requeue)
}

func TestReapExpiredSecrets(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := repomocks.NewMockIRepository(ctrl)
	secrets := repomocks.NewMockISecretsRepository(ctrl)
	repo.EXPECT().Secrets().Return(secrets).AnyTimes()

	secrets.EXPECT().DeleteExpiredSecrets(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, now time.Time) (int64, error) {
			assert.WithinDuration(t, time.Now(), now, time.Minute)
			return 2, nil
		})
	secrets.EXPECT().DeleteExpiredBootstrapTokens(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, now time.Time) (int64, error) {
			assert.WithinDuration(t, time.Now(), now, time.Minute)
			return 1, nil
		})
	// no Kubeconfig() expectation: stored kubeconfigs are never removed automatically

	reapExpiredSecrets(context.Background(), quietLogger(), repo)
}

// A failed sweep is logged and retried on the next tick; it must not stop the worker.
func TestReapExpiredSecrets_FailureIsNotFatal(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := repomocks.NewMockIRepository(ctrl)
	secrets := repomocks.NewMockISecretsRepository(ctrl)
	repo.EXPECT().Secrets().Return(secrets).AnyTimes()
	secrets.EXPECT().DeleteExpiredSecrets(gomock.Any(), gomock.Any()).Return(int64(0), errors.New("database unavailable"))
	// one failed sweep does not skip the other
	secrets.EXPECT().DeleteExpiredBootstrapTokens(gomock.Any(), gomock.Any()).Return(int64(0), errors.New("database unavailable"))

	reapExpiredSecrets(context.Background(), quietLogger(), repo)
}

func TestRunSecretReaper_RunsImmediatelyAndStopsWithContext(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := repomocks.NewMockIRepository(ctrl)
	secrets := repomocks.NewMockISecretsRepository(ctrl)
	repo.EXPECT().Secrets().Return(secrets).AnyTimes()

	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	secrets.EXPECT().DeleteExpiredSecrets(gomock.Any(), gomock.Any()).DoAndReturn(
		func(context.Context, time.Time) (int64, error) {
			close(ran)
			return 0, nil
		})
	secrets.EXPECT().DeleteExpiredBootstrapTokens(gomock.Any(), gomock.Any()).Return(int64(0), nil)

	done := make(chan struct{})
	go func() {
		runSecretReaper(ctx, quietLogger(), repo, time.Hour)
		close(done)
	}()
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("reaper did not run on start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reaper did not stop when its context was cancelled")
	}
}
