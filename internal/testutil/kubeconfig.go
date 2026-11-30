package testutil

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Private key formats NewClusterPKI can write the admin key in.
const (
	KeyFormatEC    = "EC PRIVATE KEY"  // what RKE2 writes
	KeyFormatPKCS8 = "PRIVATE KEY"     // PKCS#8
	KeyFormatRSA   = "RSA PRIVATE KEY" // PKCS#1
)

// ClusterPKI is the key material of an RKE2 admin kubeconfig, all PEM. As in RKE2, the CA that clients
// verify the API server with (ServerCA) is not the CA that signed the admin certificate.
type ClusterPKI struct {
	ServerCA   []byte // certificate-authority-data
	ClientCert []byte // client-certificate-data: the admin certificate, then the client CA
	ClientKey  []byte // client-key-data
}

// NewClusterPKI issues the certificates of a fresh cluster. The admin certificate expires at notAfter and
// its key is written in keyFormat.
func NewClusterPKI(t *testing.T, notAfter time.Time, keyFormat string) ClusterPKI {
	t.Helper()

	serverCAKey := newECKey(t)
	serverCA := signCertificate(t, caTemplate("rke2-server-ca"), nil, serverCAKey, nil)

	clientCAKey := newECKey(t)
	clientCATemplate := caTemplate("rke2-client-ca")
	clientCA := signCertificate(t, clientCATemplate, nil, clientCAKey, nil)

	var adminKey crypto.Signer
	var keyDER []byte
	var err error
	switch keyFormat {
	case KeyFormatEC:
		key := newECKey(t)
		adminKey = key
		keyDER, err = x509.MarshalECPrivateKey(key)
	case KeyFormatPKCS8:
		key := newECKey(t)
		adminKey = key
		keyDER, err = x509.MarshalPKCS8PrivateKey(key)
	case KeyFormatRSA:
		key, genErr := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, genErr)
		adminKey = key
		keyDER = x509.MarshalPKCS1PrivateKey(key)
	default:
		t.Fatalf("unknown key format %q", keyFormat)
	}
	require.NoError(t, err)

	admin := signCertificate(t, &x509.Certificate{
		SerialNumber: newSerial(t),
		Subject:      pkix.Name{CommonName: "system:admin", Organization: []string{"system:masters"}},
		NotBefore:    notAfter.Add(-365 * 24 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, clientCATemplate, clientCAKey, adminKey.Public())

	return ClusterPKI{
		ServerCA:   PEMBlock("CERTIFICATE", serverCA),
		ClientCert: append(PEMBlock("CERTIFICATE", admin), PEMBlock("CERTIFICATE", clientCA)...),
		ClientKey:  PEMBlock(keyFormat, keyDER),
	}
}

// PEMBlock encodes one PEM block without headers.
func PEMBlock(blockType string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

// RKE2Kubeconfig renders pki the way the node agents push it: the layout of RKE2's rke2.yaml, with the
// cluster's name and API server address written in.
func RKE2Kubeconfig(pki ClusterPKI, name, server string) string {
	encode := base64.StdEncoding.EncodeToString
	return fmt.Sprintf(`apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: %s
    server: %s
  name: %s
contexts:
- context:
    cluster: %s
    user: %s
  name: %s
current-context: %s
kind: Config
preferences: {}
users:
- name: %s
  user:
    client-certificate-data: %s
    client-key-data: %s
`, encode(pki.ServerCA), server, name, name, name, name, name, name, encode(pki.ClientCert), encode(pki.ClientKey))
}

func newECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return key
}

func newSerial(t *testing.T) *big.Int {
	t.Helper()
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	require.NoError(t, err)
	return serial
}

func caTemplate(commonName string) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
}

// signCertificate returns the DER of template signed by parent's key; a nil parent self-signs.
func signCertificate(t *testing.T, template, parent *x509.Certificate, signer crypto.Signer, public crypto.PublicKey) []byte {
	t.Helper()
	if parent == nil {
		parent = template
	}
	if public == nil {
		public = signer.Public()
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, public, signer)
	require.NoError(t, err)
	return der
}
