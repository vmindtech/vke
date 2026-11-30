package service

import (
	"context"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/model"
)

// The error row is inserted from a goroutine, after the request that caused it has returned. The cluster
// ID reaches logClusterError as Fiber read it from the URL: a view into a buffer the next request
// overwrites. The row must still carry the ID and the text it was called with, or one project's failure
// lands in the error list of whichever cluster the next request named.
func TestLogClusterError_KeepsTheClusterItWasCalledWith(t *testing.T) {
	const (
		firstCluster  = "11111111-1111-4111-8111-111111111111"
		secondCluster = "22222222-2222-4222-8222-222222222222"
		firstMessage  = "kubeconfig push refused for the first cluster"
	)
	svc, m := newClusterServiceForTest(t)

	// Strings that share their bytes with a buffer, as a URL parameter does.
	idBuffer := []byte(firstCluster)
	messageBuffer := []byte(firstMessage)
	clusterID := unsafe.String(&idBuffer[0], len(idBuffer))
	message := unsafe.String(&messageBuffer[0], len(messageBuffer))

	insert := make(chan struct{})
	written := make(chan model.Error, 1)
	m.errs.EXPECT().CreateError(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, row *model.Error) error {
			<-insert // the insert reads the row only now, once the next request has come in
			written <- model.Error{
				ClusterUUID:  strings.Clone(row.ClusterUUID),
				ErrorMessage: strings.Clone(row.ErrorMessage),
			}
			return nil
		})

	svc.logClusterError(context.Background(), clusterID, message)

	// The next request reuses the buffer for another cluster.
	copy(idBuffer, secondCluster)
	copy(messageBuffer, strings.Repeat("X", len(messageBuffer)))
	close(insert)

	select {
	case row := <-written:
		assert.Equal(t, firstCluster, row.ClusterUUID)
		assert.Equal(t, firstMessage, row.ErrorMessage)
	case <-time.After(5 * time.Second):
		t.Fatal("the error row was never written")
	}
}
