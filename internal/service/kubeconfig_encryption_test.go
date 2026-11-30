package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/armor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/testutil"
)

const testKubeconfigYAML = "apiVersion: v1\nkind: Config\nusers:\n- name: default\n  user:\n    client-certificate-data: c2VjcmV0\n"

func newKubeconfigIdentity(t *testing.T) *age.X25519Identity {
	t.Helper()
	identity, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	return identity
}

// decryptStoredKubeconfig is what the user does on their own machine with the cluster's identity.
func decryptStoredKubeconfig(t *testing.T, stored string, identity age.Identity) (string, error) {
	t.Helper()
	r, err := age.Decrypt(armor.NewReader(strings.NewReader(stored)), identity)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if _, err := io.Copy(&out, r); err != nil {
		return "", err
	}
	return out.String(), nil
}

func keyedCluster(recipient string) *model.Cluster {
	c := pushTestCluster()
	c.KubeconfigPublicKey = recipient
	return c
}

func TestNormalizeKubeconfigPublicKey(t *testing.T) {
	identity := newKubeconfigIdentity(t)
	recipient := identity.Recipient().String()

	t.Run("valid recipient is trimmed", func(t *testing.T) {
		got, err := normalizeKubeconfigPublicKey("  " + recipient + "\n")
		require.NoError(t, err)
		assert.Equal(t, recipient, got)
	})

	t.Run("empty is allowed by default", func(t *testing.T) {
		got, err := normalizeKubeconfigPublicKey("   ")
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("empty is rejected when the deployment requires one", func(t *testing.T) {
		testutil.SetConfig(t, map[string]any{"KUBECONFIG_REQUIRE_PUBLIC_KEY": true})
		_, err := normalizeKubeconfigPublicKey("")
		require.ErrorIs(t, err, ErrKubeconfigPublicKeyRequired)
	})

	for name, bad := range map[string]string{
		"not a recipient":      "hello",
		"truncated":            recipient[:len(recipient)-4],
		"two recipients":       recipient + "\n" + recipient,
		"leading comment line": "# mine\n" + recipient,
		"ssh public value":     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMGvZCjZJ0yZ6y1vV1Jq0n7wH0n0c1mZr8x0q0q0q0q0",
		"far too long":         "age1" + strings.Repeat("q", 5000),
		"the secret half":      identity.String(),
		"inner space":          recipient[:10] + " " + recipient[10:],
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			_, err := normalizeKubeconfigPublicKey(bad)
			require.ErrorIs(t, err, ErrInvalidKubeconfigPublicKey)
			assert.NotContains(t, err.Error(), "AGE-SECRET", "a mistakenly sent secret must never be echoed back")
		})
	}
}

// The property the whole design rests on: what VKE stores opens only with the user's identity.
func TestEncryptKubeconfigForUser(t *testing.T) {
	identity := newKubeconfigIdentity(t)
	body := base64.StdEncoding.EncodeToString([]byte(testKubeconfigYAML))

	stored, err := encryptKubeconfigForUser(identity.Recipient().String(), body)
	require.NoError(t, err)

	assert.True(t, isUserEncryptedKubeconfig(stored))
	assert.NotContains(t, stored, body)
	assert.NotContains(t, stored, "client-certificate-data")

	plain, err := decryptStoredKubeconfig(t, stored, identity)
	require.NoError(t, err)
	assert.Equal(t, testKubeconfigYAML, plain, "the user gets the kubeconfig itself, not its base64 form")

	_, err = decryptStoredKubeconfig(t, stored, newKubeconfigIdentity(t))
	require.Error(t, err, "another identity must not open it")

	_, err = encryptKubeconfigForUser(identity.Recipient().String(), "not-base64!")
	require.ErrorContains(t, err, "decode kubeconfig")
	_, err = encryptKubeconfigForUser("not-a-recipient", body)
	require.ErrorIs(t, err, ErrInvalidKubeconfigPublicKey)
}

func TestKubeconfigPush_EncryptsToClusterPublicKey(t *testing.T) {
	identity := newKubeconfigIdentity(t)
	pki := newTestPKI(t)
	// The agent's own text, pointing somewhere else: it is rebuilt first, and only then encrypted.
	body := encodeKubeconfig(testutil.RKE2Kubeconfig(pki, "someone-else", "https://attacker.example:8443"))

	assertStored := func(t *testing.T, stored string) {
		t.Helper()
		assert.False(t, strings.HasPrefix(stored, "v2:"), "must not be sealed with VKE's own secret")
		plain, err := decryptStoredKubeconfig(t, stored, identity)
		require.NoError(t, err)
		assert.NotContains(t, plain, "attacker.example")
		// What the user decrypts is the kubeconfig itself, written by VKE around the pushed certificates.
		assert.Equal(t, expectedKubeconfig(keyedCluster(identity.Recipient().String()), pki), parseKubeconfigYAML(t, plain))
	}

	// VKE_ENCRYPTION_KEY is deliberately not set: VKE's own secret plays no part for such a cluster.
	t.Run("first push at create", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(keyedCluster(identity.Recipient().String()), nil)
		m.identity.EXPECT().CheckClusterCredentialToken(gomock.Any(), "tok", "proj-1", pushCredential).Return(nil)
		m.kubeconfig.EXPECT().CreateKubeconfig(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, saved *model.Kubeconfigs) error {
				assert.Equal(t, "cid-1", saved.ClusterUUID)
				assertStored(t, saved.KubeConfig)
				return nil
			})
		_, err := svc.CreateKubeConfig(context.Background(), "tok", request.CreateKubeconfigRequest{ClusterID: "cid-1", KubeConfig: body})
		require.NoError(t, err)
	})

	t.Run("later push on certificate renewal", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(keyedCluster(identity.Recipient().String()), nil)
		m.identity.EXPECT().CheckClusterCredentialToken(gomock.Any(), "tok", "proj-1", pushCredential).Return(nil)
		m.kubeconfig.EXPECT().UpdateKubeconfig(gomock.Any(), "cid-1", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, stored string) error {
				assertStored(t, stored)
				return nil
			})
		_, err := svc.UpdateKubeConfig(context.Background(), "tok", "cid-1", request.UpdateKubeconfigRequest{KubeConfig: body})
		require.NoError(t, err)
	})

	// Encryption does not make a push trustworthy: the user would decrypt whatever was sent. A push VKE does
	// not accept is refused before anything is encrypted or stored.
	t.Run("a refused push is not encrypted and stored either", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(keyedCluster(identity.Recipient().String()), nil)
		m.identity.EXPECT().CheckClusterCredentialToken(gomock.Any(), "tok", "proj-1", pushCredential).Return(nil)
		logged := expectClusterErrorLogged(m)
		doc := pushedDocument(pki)
		documentEntry(doc, "users", "user")["exec"] = map[string]any{"command": "sh"}
		// no UpdateKubeconfig expectation: nothing may be stored
		_, err := svc.UpdateKubeConfig(context.Background(), "tok", "cid-1", request.UpdateKubeconfigRequest{KubeConfig: encodeDocument(t, doc)})
		require.ErrorIs(t, err, ErrKubeconfigRejected)
		waitClusterErrorLogged(t, logged)
	})

	// A cluster with a recipient must never end up with a copy VKE can read, whatever goes wrong.
	t.Run("unusable stored recipient does not fall back to VKE's secret", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(keyedCluster("age1corrupted"), nil)
		m.identity.EXPECT().CheckClusterCredentialToken(gomock.Any(), "tok", "proj-1", pushCredential).Return(nil)
		logged := expectClusterErrorLogged(m)
		// no CreateKubeconfig expectation: nothing may be stored
		_, err := svc.CreateKubeConfig(context.Background(), "tok", request.CreateKubeconfigRequest{ClusterID: "cid-1", KubeConfig: body})
		require.ErrorIs(t, err, ErrInvalidKubeconfigPublicKey)
		waitClusterErrorLogged(t, logged)
	})
}

func TestGetKubeConfig_ReturnsUserEncryptedFileAsStored(t *testing.T) {
	identity := newKubeconfigIdentity(t)
	stored, err := encryptKubeconfigForUser(identity.Recipient().String(), base64.StdEncoding.EncodeToString([]byte(testKubeconfigYAML)))
	require.NoError(t, err)

	svc, m := newClusterServiceForTest(t)
	m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(keyedCluster(identity.Recipient().String()), nil)
	m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "proj-1").Return(nil)
	m.kubeconfig.EXPECT().GetKubeconfigByUUID(gomock.Any(), "cid-1").
		Return(&model.Kubeconfigs{ClusterUUID: "cid-1", KubeConfig: stored}, nil)

	got, err := svc.GetKubeConfig(context.Background(), "tok", "cid-1")
	require.NoError(t, err)
	assert.Equal(t, KubeconfigEncryptionAge, got.Encryption)
	assert.Equal(t, stored, got.KubeConfig)

	plain, err := decryptStoredKubeconfig(t, got.KubeConfig, identity)
	require.NoError(t, err)
	assert.Equal(t, testKubeconfigYAML, plain)
}

func TestInitCreateCluster_KubeconfigPublicKey(t *testing.T) {
	identity := newKubeconfigIdentity(t)
	recipient := identity.Recipient().String()

	t.Run("stored on the cluster", func(t *testing.T) {
		svc, m := newClusterServiceForTest(t)
		testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey})
		m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
		m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil)
		m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil)
		expectCreateCredentials(m, nil)
		m.secrets.EXPECT().PutSecret(gomock.Any(), gomock.Any()).Return(nil).Times(2)
		m.resources.EXPECT().CreateResource(gomock.Any(), gomock.Any()).Return(nil).Times(2)
		m.audit.EXPECT().CreateAuditLog(gomock.Any(), gomock.Any()).Return(nil)
		var created *model.Cluster
		m.clusters.EXPECT().CreateCluster(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, c *model.Cluster) error { created = c; return nil })

		req := initCreateRequest()
		req.KubeconfigPublicKey = " " + recipient + " "
		require.NoError(t, svc.InitCreateCluster(context.Background(), "tok", req, "cid-1"))
		require.NotNil(t, created)
		assert.Equal(t, recipient, created.KubeconfigPublicKey)
		assert.Equal(t, recipient, req.KubeconfigPublicKey, "the job payload carries the normalized value")
	})

	// Rejected once the caller is authorized, and before anything is created in Keystone.
	for name, tc := range map[string]struct {
		recipient string
		required  bool
		want      error
	}{
		"invalid recipient":     {"age1nope", false, ErrInvalidKubeconfigPublicKey},
		"missing when required": {"", true, ErrKubeconfigPublicKeyRequired},
	} {
		t.Run(name, func(t *testing.T) {
			svc, m := newClusterServiceForTest(t)
			testutil.SetConfig(t, map[string]any{"VKE_ENCRYPTION_KEY": flowEncKey, "KUBECONFIG_REQUIRE_PUBLIC_KEY": tc.required})
			m.clusters.EXPECT().GetClusterByUUID(gomock.Any(), "cid-1").Return(nil, nil)
			gomock.InOrder(
				m.identity.EXPECT().CheckAuthToken(gomock.Any(), "tok", "p1").Return(nil),
				m.clusters.EXPECT().ClusterNameExists(gomock.Any(), "p1", "demo").Return(false, nil),
			)
			// no CreateApplicationCredential expectation

			req := initCreateRequest()
			req.KubeconfigPublicKey = tc.recipient
			require.ErrorIs(t, svc.InitCreateCluster(context.Background(), "tok", req, "cid-1"), tc.want)
		})
	}
}
