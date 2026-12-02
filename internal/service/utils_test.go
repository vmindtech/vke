package service

import (
	"encoding/base64"
	"os"
	"regexp"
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

// The whole script, so that anything added to it shows up here.
func TestGenerateUserDataFromTemplate(t *testing.T) {
	testutil.ChdirRepoRoot(t)

	got, err := GenerateUserDataFromTemplate("https://vke.example.com/api/v1", "1.5.0", "one-time-token")
	require.NoError(t, err)
	assert.Equal(t, []string{
		"#!/bin/bash",
		"curl -fLO https://github.com/vmindtech/vke-agent/releases/download/v1.5.0/vke-agent_v1.5.0_linux_amd64.tar.gz",
		"systemctl stop ufw",
		"systemctl disable ufw",
		"tar -xvf vke-agent_v1.5.0_linux_amd64.tar.gz",
		"chmod +x vke-agent",
		"./vke-agent --vkeAPIEndpoint=https://vke.example.com/api/v1 --bootstrapToken=one-time-token",
	}, strings.Split(got, "\n"))
}

// User data is readable from the metadata service for the life of the instance, so the template has a
// place for three values and no more. Nothing in it names the cluster or the node, and it has no flag
// that could carry a join token, a Keystone token or an application credential.
func TestGenerateUserDataFromTemplate_HasNoPlaceForAnythingElse(t *testing.T) {
	testutil.ChdirRepoRoot(t)

	template, err := os.ReadFile("scripts/rke2-init-sh.tpl")
	require.NoError(t, err)
	matches := regexp.MustCompile(`\{\{\s*\.(\w+)\s*\}\}`).FindAllStringSubmatch(string(template), -1)
	places := map[string]bool{}
	for _, match := range matches {
		places[match[1]] = true
	}
	assert.Equal(t, map[string]bool{"vkeAPIEndpoint": true, "vkeAgentVersion": true, "bootstrapToken": true}, places)
	assert.Len(t, matches, strings.Count(string(template), "{{"), "every template action is one of the three values")

	got, err := GenerateUserDataFromTemplate("https://vke.example.com", "1.5.0", "one-time-token")
	require.NoError(t, err)
	for _, text := range []string{string(template), got} {
		for _, gone := range []string{
			"rke2Token", "AuthToken", "applicationCredential", "Secret",
			"luster", "roject", "initialize", "serverAddress", "tlsSan", "kubeversion", "Label", "Taint", "AuthURL", "FloatingNetwork",
		} {
			assert.NotContains(t, text, gone)
		}
	}
}

// A script without a bootstrap token would start a node that has no way to learn what it is.
func TestGenerateUserDataFromTemplate_RequiresBootstrapToken(t *testing.T) {
	testutil.ChdirRepoRoot(t)

	got, err := GenerateUserDataFromTemplate("https://vke.example.com", "1.5.0", "")
	require.ErrorContains(t, err, "bootstrap token")
	assert.Empty(t, got)
}

func TestGenerateUserDataFromTemplate_MissingTemplate(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(t.TempDir()))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	_, err = GenerateUserDataFromTemplate("https://vke.example.com", "1.5.0", "token")
	require.Error(t, err)
}
