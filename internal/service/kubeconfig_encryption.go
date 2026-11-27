package service

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"

	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/model"
)

// KubeconfigEncryptionAge marks a kubeconfig stored as an armored age file, encrypted to the cluster's
// kubeconfig public key. VKE holds only that public key, so it can encrypt every kubeconfig the cluster
// pushes (at create, and again on each certificate renewal) but can never decrypt one.
const KubeconfigEncryptionAge = "age"

const (
	ageArmorHeader = "-----BEGIN AGE ENCRYPTED FILE-----"
	// Hybrid (post-quantum) age recipients are about 2 KB; anything longer is not a single public key.
	maxKubeconfigPublicKeyLen = 4096
)

// ErrInvalidKubeconfigPublicKey means the create request's kubeconfigPublicKey is not one age recipient.
var ErrInvalidKubeconfigPublicKey = errors.New("kubeconfigPublicKey must be a single age public key (age1...)")

// ErrKubeconfigPublicKeyRequired means this deployment only creates clusters whose kubeconfig it cannot read.
var ErrKubeconfigPublicKeyRequired = errors.New("kubeconfigPublicKey is required")

// normalizeKubeconfigPublicKey trims and validates the caller's key. An empty key is valid unless the
// deployment requires one.
func normalizeKubeconfigPublicKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		if config.GlobalConfig.GetCredentialConfig().RequireKubeconfigPublicKey {
			return "", ErrKubeconfigPublicKeyRequired
		}
		return "", nil
	}
	if _, err := parseKubeconfigRecipient(key); err != nil {
		return "", err
	}
	return key, nil
}

// parseKubeconfigRecipient accepts exactly one native age recipient. The secret half ("AGE-SECRET-KEY-...")
// is rejected like any other invalid value, and never echoed back in the error.
func parseKubeconfigRecipient(key string) (age.Recipient, error) {
	if len(key) > maxKubeconfigPublicKeyLen || strings.ContainsAny(key, "\r\n \t") || strings.HasPrefix(key, "#") {
		return nil, ErrInvalidKubeconfigPublicKey
	}
	recipients, err := age.ParseRecipients(strings.NewReader(key))
	if err != nil || len(recipients) != 1 {
		return nil, ErrInvalidKubeconfigPublicKey
	}
	return recipients[0], nil
}

// encryptKubeconfigForUser turns the agent's base64 kubeconfig into an armored age file for publicKey.
// The plain kubeconfig exists in this process only for the duration of the call.
func encryptKubeconfigForUser(publicKey, kubeconfigBase64 string) (string, error) {
	recipient, err := parseKubeconfigRecipient(publicKey)
	if err != nil {
		return "", err
	}
	plain, err := base64.StdEncoding.DecodeString(kubeconfigBase64)
	if err != nil {
		return "", fmt.Errorf("decode kubeconfig: %w", err)
	}

	var out bytes.Buffer
	armored := armor.NewWriter(&out)
	w, err := age.Encrypt(armored, recipient)
	if err != nil {
		return "", fmt.Errorf("encrypt kubeconfig: %w", err)
	}
	if _, err := w.Write(plain); err != nil {
		return "", fmt.Errorf("encrypt kubeconfig: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("encrypt kubeconfig: %w", err)
	}
	if err := armored.Close(); err != nil {
		return "", fmt.Errorf("encrypt kubeconfig: %w", err)
	}
	return out.String(), nil
}

// isUserEncryptedKubeconfig reports whether a stored kubeconfig is an age file only its owner can open.
func isUserEncryptedKubeconfig(stored string) bool {
	return strings.HasPrefix(stored, ageArmorHeader)
}

// protectKubeconfig prepares a pushed kubeconfig for storage. With a kubeconfig public key on the cluster
// it is encrypted to that key, which VKE cannot undo. Without one it is sealed with VKE's own key.
//
// A cluster that has a key never falls back to the second form: an encryption failure is an error.
func protectKubeconfig(cluster *model.Cluster, kubeconfigBase64 string) (string, error) {
	if publicKey := strings.TrimSpace(cluster.KubeconfigPublicKey); publicKey != "" {
		return encryptKubeconfigForUser(publicKey, kubeconfigBase64)
	}
	return sealKubeconfig(cluster.ClusterUUID, kubeconfigBase64)
}
