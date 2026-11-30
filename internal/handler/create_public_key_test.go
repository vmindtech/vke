package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/model"
	repomocks "github.com/vmindtech/vke/internal/repository/mocks"
	"github.com/vmindtech/vke/internal/service/mocks"
)

// The create answer tells the caller which kubeconfig public key the cluster ended up with. It reports
// the cluster's row, never the request: a caller that sent a key and does not get it back knows the
// cluster's kubeconfig is not encrypted to it.
func TestStoredKubeconfigPublicKey_ReportsTheClustersRow(t *testing.T) {
	const key = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"

	for _, tt := range []struct {
		name    string
		cluster *model.Cluster
		err     error
		want    string
	}{
		{"cluster with a key", &model.Cluster{ClusterUUID: "cid-1", KubeconfigPublicKey: key}, nil, key},
		{"cluster without a key", &model.Cluster{ClusterUUID: "cid-1"}, nil, ""},
		// Nothing is claimed that was not seen stored.
		{"row cannot be read", nil, errors.New("connection refused"), ""},
		{"row is missing", nil, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			appService := mocks.NewMockIAppService(ctrl)
			repo := repomocks.NewMockIRepository(ctrl)
			clusters := repomocks.NewMockIClusterRepository(ctrl)
			appService.EXPECT().Repository().Return(repo).AnyTimes()
			repo.EXPECT().Cluster().Return(clusters).AnyTimes()
			clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(tt.cluster, tt.err)

			h := NewAppHandler(appService).(*appHandler)
			assert.Equal(t, tt.want, h.storedKubeconfigPublicKey(context.Background(), "cid-1"))
		})
	}
}
