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

// GenerateUserDataFromTemplate renders the init script of one new node. It takes three values and the
// template has a place for nothing else: where VKE is, which vke-agent release to download, and the
// node's bootstrap token. Nothing about the cluster or the node can end up in user data, and no join
// token, Keystone token or application credential either; the node gets all of that from VKE when it
// redeems the token. See issueNodeBootstrapToken.
func GenerateUserDataFromTemplate(vkeAPIEndpoint, vkeAgentVersion, bootstrapToken string) (string, error) {
	if bootstrapToken == "" {
		// Without it the node has no way to learn what it is or to get its join secrets.
		return "", errors.New("node user data needs a bootstrap token")
	}
	shFile := "scripts/rke2-init-sh.tpl"
	t, err := template.ParseFiles(shFile)
	if err != nil {
		return "", err
	}

	var tpl bytes.Buffer

	// Every value is shell-quoted before it reaches the script; see shellQuote.
	if err := t.Execute(&tpl, shellQuoteValues(map[string]string{
		"vkeAPIEndpoint":  vkeAPIEndpoint,
		"vkeAgentVersion": vkeAgentVersion,
		"bootstrapToken":  bootstrapToken,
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
