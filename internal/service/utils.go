package service

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/rand"
	"net/http"
	"text/template"
	"time"

	"gorm.io/datatypes"
)

// sleepFn is swapped out in unit tests to avoid real waits.
var sleepFn = time.Sleep

// GenerateUserDataFromTemplate renders the init script of one new node. The bootstrap token is the only
// sensitive value it takes: join tokens, Keystone tokens and application credentials have no parameter
// here and no place in the template, so they cannot end up in user data. See issueNodeBootstrapToken.
func GenerateUserDataFromTemplate(
	initiliazeFlag,
	rke2AgentType,
	serverAddress,
	kubeVersion,
	clusterName,
	clusterUUID,
	projectUUID,
	vkeAPIEndpoint,
	vkeAgentVersion,
	rke2NodeLabel,
	rke2NodeTaints,
	vkeCloudAuthURL,
	clusterAutoscalerVersion,
	cloudProviderVkeVersion,
	clusterAgentVersion,
	loadBalancerFloatingNetworkID,
	bootstrapToken string,
) (string, error) {
	if bootstrapToken == "" {
		// Without it the node has no way to get its join secrets.
		return "", errors.New("node user data needs a bootstrap token")
	}
	// The last point before the values leave VKE: whatever the request checks let through, and whatever
	// an older build stored, a node is never started with a value its agent could misread. See node_values.go.
	if !safeKubernetesVersion(kubeVersion) {
		return "", ErrInvalidKubernetesVersion
	}
	if !safeNodeValues(rke2NodeLabel, rke2NodeTaints) {
		return "", ErrInvalidNodeValue
	}
	shFile := "scripts/rke2-init-sh.tpl"
	t, err := template.ParseFiles(shFile)
	if err != nil {
		return "", err
	}

	var tpl bytes.Buffer

	// Every value is shell-quoted before it reaches the script; see shellQuote.
	if err := t.Execute(&tpl, shellQuoteValues(map[string]string{
		"initiliazeFlag":                initiliazeFlag,
		"rke2AgentType":                 rke2AgentType,
		"serverAddress":                 serverAddress,
		"kubeVersion":                   kubeVersion,
		"clusterName":                   clusterName,
		"clusterUUID":                   clusterUUID,
		"projectUUID":                   projectUUID,
		"vkeAPIEndpoint":                vkeAPIEndpoint,
		"vkeAgentVersion":               vkeAgentVersion,
		"rke2NodeLabel":                 rke2NodeLabel,
		"vkeCloudAuthURL":               vkeCloudAuthURL,
		"clusterAutoscalerVersion":      clusterAutoscalerVersion,
		"cloudProviderVkeVersion":       cloudProviderVkeVersion,
		"clusterAgentVersion":           clusterAgentVersion,
		"loadBalancerFloatingNetworkID": loadBalancerFloatingNetworkID,
		"rke2NodeTaints":                rke2NodeTaints,
		"bootstrapToken":                bootstrapToken,
	})); err != nil {
		return "", err
	}

	return tpl.String(), nil
}

func Base64Encoder(data string) string {
	return base64.StdEncoding.EncodeToString([]byte(data))
}

func GetRandomStringFromArray(a []string) string {
	rand.Seed(time.Now().UnixNano())
	i := rand.Intn(len(a))
	return a[i]
}

func IsValidBase64(s string) bool {
	_, err := base64.StdEncoding.DecodeString(s)
	return err == nil
}

func ConvertDataJSONtoStringArray(jsonData datatypes.JSON) []string {
	result := []string{}
	_ = json.Unmarshal([]byte(jsonData), &result)

	return result
}

func DeleteItemFromArray(a []string, item string) []string {
	for i, v := range a {
		if v == item {
			return append(a[:i], a[i+1:]...)
		}
	}
	return a
}

func CreateHTTPClient() http.Client {
	t := &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		WriteBufferSize:       64 * 1024,
		ReadBufferSize:        64 * 1024,
	}

	return http.Client{
		Transport: t,
		Timeout:   openStackRequestTimeout,
	}
}

// openStackRequestTimeout bounds every request VKE makes to OpenStack and Cloudflare.
const openStackRequestTimeout = 30 * time.Second
