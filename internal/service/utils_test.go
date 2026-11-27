package service

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmindtech/vke/internal/testutil"
	"gorm.io/datatypes"
)

func TestBase64Encoder(t *testing.T) {
	t.Parallel()

	got := Base64Encoder("hello vke")
	decoded, err := base64.StdEncoding.DecodeString(got)
	require.NoError(t, err)
	assert.Equal(t, "hello vke", string(decoded))
	assert.Empty(t, Base64Encoder(""))
}

func TestIsValidBase64(t *testing.T) {
	t.Parallel()

	assert.True(t, IsValidBase64("aGVsbG8="))
	assert.False(t, IsValidBase64("!!!not-base64!!!"))
	assert.True(t, IsValidBase64(""), "empty string is currently accepted")
}

func TestConvertDataJSONtoStringArray(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"x", "y"}, ConvertDataJSONtoStringArray(datatypes.JSON(`["x","y"]`)))
	assert.Empty(t, ConvertDataJSONtoStringArray(datatypes.JSON(`{invalid`)))
	assert.Empty(t, ConvertDataJSONtoStringArray(datatypes.JSON(``)))
}

func TestDeleteItemFromArray(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   []string
		item string
		want []string
	}{
		{"head", []string{"a", "b", "c"}, "a", []string{"b", "c"}},
		{"middle", []string{"a", "b", "c"}, "b", []string{"a", "c"}},
		{"tail", []string{"a", "b", "c"}, "c", []string{"a", "b"}},
		{"absent", []string{"a", "b"}, "x", []string{"a", "b"}},
		{"only first duplicate removed", []string{"a", "b", "a"}, "a", []string{"b", "a"}},
		{"empty", []string{}, "a", []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, DeleteItemFromArray(tt.in, tt.item))
		})
	}
}

func TestGetRandomStringFromArray(t *testing.T) {
	t.Parallel()

	arr := []string{"subnet-1", "subnet-2", "subnet-3"}
	assert.Contains(t, arr, GetRandomStringFromArray(arr))
	assert.Equal(t, "only", GetRandomStringFromArray([]string{"only"}))
}

func TestCreateHTTPClient(t *testing.T) {
	t.Parallel()

	c := CreateHTTPClient()
	assert.Equal(t, int64(30), int64(c.Timeout.Seconds()))
	assert.NotNil(t, c.Transport)
}

func TestGenerateUserDataFromTemplate(t *testing.T) {
	testutil.ChdirRepoRoot(t)

	got, err := GenerateUserDataFromTemplate(
		"true", "server", "10.0.0.5", "v1.28.3",
		"demo-cluster", "cluster-uuid-1", "project-uuid-1", "https://vke.example.com",
		"v1.0.0", "node-label", "taint-a", "https://auth.example.com",
		"v1.28.0", "v0.2.0", "v0.3.0", "public-net-id", "one-time-token",
	)
	require.NoError(t, err)
	args := strings.Fields(got)
	for _, want := range []string{
		"--initialize=true",
		"--rke2AgentType=server",
		"--serverAddress=10.0.0.5",
		"--rke2ClusterName=demo-cluster",
		"--rke2ClusterUUID=cluster-uuid-1",
		"--rke2ClusterProjectUUID=project-uuid-1",
		"--rke2AgentVKEAPIEndpoint=https://vke.example.com",
		"--vkeCloudAuthURL=https://auth.example.com",
		"--loadBalancerFloatingNetworkID=public-net-id",
		"--bootstrapToken=one-time-token",
	} {
		assert.Contains(t, args, want)
	}
}

// The template has no flag that could carry a join token, a Keystone token or an application
// credential: user data is readable from the metadata service for the life of the instance.
func TestGenerateUserDataFromTemplate_HasNoPlaceForJoinSecrets(t *testing.T) {
	testutil.ChdirRepoRoot(t)

	template, err := os.ReadFile("scripts/rke2-init-sh.tpl")
	require.NoError(t, err)
	got, err := GenerateUserDataFromTemplate(
		"true", "server", "10.0.0.5", "v1.28.3",
		"demo-cluster", "cluster-uuid-1", "project-uuid-1", "https://vke.example.com",
		"v1.0.0", "", "", "https://auth.example.com",
		"v1.28.0", "v0.2.0", "v0.3.0", "public-net-id", "one-time-token",
	)
	require.NoError(t, err)
	for _, text := range []string{string(template), got} {
		for _, gone := range []string{"rke2Token", "AuthToken", "applicationCredential", "Secret"} {
			assert.NotContains(t, text, gone)
		}
	}
}

// A script without a bootstrap token would start a node that has no way to get its join secrets.
func TestGenerateUserDataFromTemplate_RequiresBootstrapToken(t *testing.T) {
	testutil.ChdirRepoRoot(t)

	got, err := GenerateUserDataFromTemplate(
		"false", "agent", "10.0.0.5", "v1.28.3",
		"demo-cluster", "cluster-uuid-1", "", "https://vke.example.com",
		"v1.0.0", "node-label", "", "", "", "", "", "public-net-id", "",
	)
	require.ErrorContains(t, err, "bootstrap token")
	assert.Empty(t, got)
}

func TestGenerateUserDataFromTemplate_MissingTemplate(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(t.TempDir()))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	_, err = GenerateUserDataFromTemplate(
		"true", "server", "a", "v", "c", "u", "p", "e",
		"v", "l", "t", "u", "v", "v", "v", "n", "token",
	)
	require.Error(t, err)
}
