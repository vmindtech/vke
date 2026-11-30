package service

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vmindtech/vke/internal/model"
)

// How a pushed kubeconfig is stored.
//
// A kubeconfig is not inert data. Its user entry can name a program for kubectl to run (exec,
// auth-provider), and its cluster entry can send the client to any server or proxy and switch certificate
// checks off. What VKE stores is downloaded and used later by people and by CI, so nothing is stored the
// way it arrived. VKE takes exactly three values out of a push: the cluster's CA bundle, the client
// certificate and its private key. It checks that they are what they claim to be and writes the kubeconfig
// around them itself. The API server address comes from VKE's own record of the cluster, never from the push.
//
// A push that holds any other field is refused, not trimmed. The node agents send no other field, so an
// extra one means the sender is not one of them. Inside the three values the rule is the opposite: what a
// TLS client would skip there (text around the PEM blocks, blocks of another type) is dropped quietly,
// because an operator's own CA bundle may carry such text, and none of it is written out either way.

const (
	// kubeconfigMaxBytes bounds a pushed kubeconfig before it is parsed. An RKE2 admin kubeconfig is about
	// 3 KB, and the kubeconfigs column cannot hold much more than this once the value is sealed.
	kubeconfigMaxBytes = 32 << 10
	// kubeAPIServerPort is where RKE2 serves the Kubernetes API. The node agents write the same port.
	kubeAPIServerPort = "6443"

	pemTypeCertificate = "CERTIFICATE"
)

// ErrKubeconfigRejected means a pushed kubeconfig is not one VKE stores. The reason next to it never quotes
// the pushed content, because it ends up in the cluster's error list and in logs.
var ErrKubeconfigRejected = errors.New("kubeconfig rejected")

func rejectKubeconfig(reason string) error {
	return fmt.Errorf("%w: %s", ErrKubeconfigRejected, reason)
}

// kubeconfigFile is the only shape of kubeconfig VKE reads and writes: what RKE2 generates for its admin
// user, and what the node agents push. It is decoded strictly, so a field that is not listed here (exec,
// auth-provider, token, proxy-url, insecure-skip-tls-verify, a path to a file, ...) fails the push.
type kubeconfigFile struct {
	APIVersion     string              `yaml:"apiVersion"`
	Clusters       []kubeconfigCluster `yaml:"clusters"`
	Contexts       []kubeconfigContext `yaml:"contexts"`
	CurrentContext string              `yaml:"current-context"`
	Kind           string              `yaml:"kind"`
	Preferences    struct{}            `yaml:"preferences"`
	Users          []kubeconfigUser    `yaml:"users"`
}

type kubeconfigCluster struct {
	Cluster kubeconfigClusterData `yaml:"cluster"`
	Name    string                `yaml:"name"`
}

type kubeconfigClusterData struct {
	CertificateAuthorityData string `yaml:"certificate-authority-data"`
	Server                   string `yaml:"server"`
}

type kubeconfigContext struct {
	Context kubeconfigContextData `yaml:"context"`
	Name    string                `yaml:"name"`
}

type kubeconfigContextData struct {
	Cluster string `yaml:"cluster"`
	User    string `yaml:"user"`
}

type kubeconfigUser struct {
	Name string             `yaml:"name"`
	User kubeconfigUserData `yaml:"user"`
}

type kubeconfigUserData struct {
	ClientCertificateData string `yaml:"client-certificate-data"`
	ClientKeyData         string `yaml:"client-key-data"`
}

// rebuildKubeconfig turns the base64 kubeconfig a cluster pushed into the base64 kubeconfig VKE stores for
// it. Names and the server address in the push are read and discarded; see the comment at the top.
func rebuildKubeconfig(cluster *model.Cluster, pushedBase64 string, now time.Time) (string, error) {
	if len(pushedBase64) > base64.StdEncoding.EncodedLen(kubeconfigMaxBytes) {
		return "", rejectKubeconfig("larger than a kubeconfig can be")
	}
	raw, err := base64.StdEncoding.DecodeString(pushedBase64)
	if err != nil {
		return "", rejectKubeconfig("not base64")
	}
	pushed, err := parsePushedKubeconfig(raw)
	if err != nil {
		return "", err
	}

	caBundle, _, err := canonicalCertificates(pushed.Clusters[0].Cluster.CertificateAuthorityData)
	if err != nil {
		return "", rejectKubeconfig("certificate-authority-data " + err.Error())
	}
	clientCertificate, chain, err := canonicalCertificates(pushed.Users[0].User.ClientCertificateData)
	if err != nil {
		return "", rejectKubeconfig("client-certificate-data " + err.Error())
	}
	if now.After(chain[0].NotAfter) {
		return "", rejectKubeconfig("the client certificate has expired")
	}
	clientKey, err := canonicalPrivateKey(pushed.Users[0].User.ClientKeyData)
	if err != nil {
		return "", rejectKubeconfig("client-key-data " + err.Error())
	}
	if _, err := tls.X509KeyPair(clientCertificate, clientKey); err != nil {
		return "", rejectKubeconfig("client-key-data is not the key of the client certificate")
	}

	// Not the pusher's fault, so not a rejection: VKE has nothing to point the kubeconfig at.
	server, err := clusterAPIServerURL(cluster)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(cluster.ClusterName)
	if name == "" {
		name = cluster.ClusterUUID
	}

	encode := base64.StdEncoding.EncodeToString
	file := kubeconfigFile{
		APIVersion: "v1",
		Clusters: []kubeconfigCluster{{
			Cluster: kubeconfigClusterData{CertificateAuthorityData: encode(caBundle), Server: server},
			Name:    name,
		}},
		Contexts: []kubeconfigContext{{
			Context: kubeconfigContextData{Cluster: name, User: name},
			Name:    name,
		}},
		CurrentContext: name,
		Kind:           "Config",
		Users: []kubeconfigUser{{
			Name: name,
			User: kubeconfigUserData{ClientCertificateData: encode(clientCertificate), ClientKeyData: encode(clientKey)},
		}},
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(file); err != nil {
		return "", fmt.Errorf("write kubeconfig: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("write kubeconfig: %w", err)
	}
	return encode(out.Bytes()), nil
}

// parsePushedKubeconfig reads one YAML document of exactly the kubeconfigFile shape.
func parsePushedKubeconfig(raw []byte) (pushed kubeconfigFile, err error) {
	// The parser runs on bytes the caller chose. If it ever panics on them, that costs the caller a
	// rejection and nothing else.
	defer func() {
		if recover() != nil {
			pushed, err = kubeconfigFile{}, rejectKubeconfig("not a kubeconfig")
		}
	}()

	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	// The parser's own message can quote a few characters of the value it stumbled on, so it is not passed on.
	if err := dec.Decode(&pushed); err != nil {
		return kubeconfigFile{}, rejectKubeconfig("not a kubeconfig, or it holds fields VKE does not store")
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return kubeconfigFile{}, rejectKubeconfig("more than one YAML document")
	}
	if (pushed.APIVersion != "" && pushed.APIVersion != "v1") || (pushed.Kind != "" && pushed.Kind != "Config") {
		return kubeconfigFile{}, rejectKubeconfig("not a v1 Config")
	}
	if len(pushed.Clusters) != 1 || len(pushed.Users) != 1 || len(pushed.Contexts) != 1 {
		return kubeconfigFile{}, rejectKubeconfig("it must hold exactly one cluster, one user and one context")
	}
	return pushed, nil
}

// canonicalCertificates reads a kubeconfig *-data field (base64 of a PEM certificate bundle) and returns
// the certificates in it, encoded again from what was parsed. It keeps what a TLS client would load from
// the field and nothing else: text around the PEM blocks, blocks of another type and certificates that do
// not parse are left out, so none of that is carried into what VKE stores. The errors continue a sentence
// that starts with the field's name.
func canonicalCertificates(data string) ([]byte, []*x509.Certificate, error) {
	rest, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	if err != nil {
		return nil, nil, errors.New("is not base64")
	}
	var out bytes.Buffer
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != pemTypeCertificate || len(block.Headers) != 0 {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		if err := pem.Encode(&out, &pem.Block{Type: pemTypeCertificate, Bytes: cert.Raw}); err != nil {
			return nil, nil, errors.New("holds a certificate that cannot be written")
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return nil, nil, errors.New("holds no PEM certificate")
	}
	return out.Bytes(), certs, nil
}

// canonicalPrivateKey reads client-key-data (base64 of a PEM private key) and returns the key encoded
// again from what was parsed, in the format it came in. Like a TLS client it takes the first private key
// block and skips what comes before it (OpenSSL writes an "EC PARAMETERS" block there).
func canonicalPrivateKey(data string) ([]byte, error) {
	rest, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	if err != nil {
		return nil, errors.New("is not base64")
	}
	var block *pem.Block
	for {
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, errors.New("holds no PEM private key")
		}
		if block.Type == "PRIVATE KEY" || strings.HasSuffix(block.Type, " PRIVATE KEY") {
			break
		}
	}
	if len(block.Headers) != 0 {
		return nil, errors.New("holds an encrypted private key")
	}

	var der []byte
	switch block.Type {
	case "EC PRIVATE KEY":
		key, parseErr := x509.ParseECPrivateKey(block.Bytes)
		if parseErr != nil {
			return nil, errors.New("holds a private key that does not parse")
		}
		der, err = x509.MarshalECPrivateKey(key)
	case "RSA PRIVATE KEY":
		key, parseErr := x509.ParsePKCS1PrivateKey(block.Bytes)
		if parseErr != nil {
			return nil, errors.New("holds a private key that does not parse")
		}
		der = x509.MarshalPKCS1PrivateKey(key)
	case "PRIVATE KEY":
		key, parseErr := x509.ParsePKCS8PrivateKey(block.Bytes)
		if parseErr != nil {
			return nil, errors.New("holds a private key that does not parse")
		}
		der, err = x509.MarshalPKCS8PrivateKey(key)
	default:
		return nil, errors.New("holds a private key of a kind VKE does not store")
	}
	if err != nil {
		return nil, errors.New("holds a private key that does not parse")
	}
	return pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: der}), nil
}

// clusterAPIServerURL is the address the node agents write as well: the cluster's DNS name and RKE2's API port.
func clusterAPIServerURL(cluster *model.Cluster) (string, error) {
	host := strings.TrimSpace(cluster.ClusterEndpoint)
	if !isHostName(host) && net.ParseIP(host) == nil {
		return "", errors.New("the cluster has no usable API endpoint on record to write into its kubeconfig")
	}
	return "https://" + net.JoinHostPort(host, kubeAPIServerPort), nil
}

// isHostName accepts a plain DNS name. The endpoint is VKE's own record, but it becomes part of a URL in a
// file people feed to kubectl, so a value with a path, a port, credentials or spaces is not written out.
func isHostName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, r := range label {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			default:
				return false
			}
		}
	}
	return true
}
