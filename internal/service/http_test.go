package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/vmindtech/vke/internal/testutil"
)

type serviceHTTPStep struct {
	method  string
	uri     string
	status  int
	body    string
	check   func(*http.Request)
	headers map[string]string
}

// Requests are checked in order, including their token and total count. Keep
// these tests serial: SetConfig changes the process-wide endpoint configuration.
func serviceHTTPServer(t *testing.T, steps ...serviceHTTPStep) string {
	t.Helper()
	var calls atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Where the services are is read from the catalog, once per token: the token validates itself
		// and asks for the catalog with it (no "nocatalog"). It is not a step of the call under test,
		// so it is answered here and not counted.
		if r.Method == http.MethodGet && r.URL.Path == "/v3/auth/tokens" && r.URL.RawQuery == "" {
			_, _ = io.WriteString(w, testCatalogBody(allServicesAt(server.URL)))
			return
		}
		index := int(calls.Add(1)) - 1
		if !assert.Less(t, index, len(steps), "unexpected request: %s %s", r.Method, r.URL) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		step := steps[index]
		assert.Equal(t, step.method, r.Method)
		assert.Equal(t, step.uri, r.URL.RequestURI())
		// Application-credential authentication creates a token rather than sending one.
		if r.Method != http.MethodPost || r.URL.Path != "/v3/auth/tokens" {
			assert.Equal(t, "tok", r.Header.Get("X-Auth-Token"))
		}
		if step.check != nil {
			step.check(r)
		}
		for key, value := range step.headers {
			w.Header().Set(key, value)
		}
		w.WriteHeader(step.status)
		_, _ = io.WriteString(w, step.body)
	}))
	t.Cleanup(func() {
		server.Close()
		assert.Equal(t, len(steps), int(calls.Load()), "HTTP request count")
	})
	testutil.SetConfig(t, map[string]any{
		"IDENTITY_ENDPOINT": server.URL, "NOVA_MICRO_VERSION": "2.15",
		"OPENSTACK_LOADBALANCER_ADMIN_ROLE": "load-balancer_admin",
		"OPENSTACK_USER_OR_MEMBER_ROLE":     "member",
	})
	return server.URL
}

// testCatalogBody is Keystone's answer to a token validating itself, for a cloud that lists each given service
// type at the given URL, on the public interface of one region.
func testCatalogBody(urls map[string]string) string {
	type endpoint struct {
		Interface string `json:"interface"`
		Region    string `json:"region"`
		RegionID  string `json:"region_id"`
		URL       string `json:"url"`
	}
	type service struct {
		Type      string     `json:"type"`
		Endpoints []endpoint `json:"endpoints"`
	}
	types := make([]string, 0, len(urls))
	for serviceType := range urls {
		types = append(types, serviceType)
	}
	sort.Strings(types)
	catalog := make([]service, 0, len(types))
	for _, serviceType := range types {
		catalog = append(catalog, service{Type: serviceType, Endpoints: []endpoint{
			{Interface: "public", Region: "RegionOne", RegionID: "RegionOne", URL: urls[serviceType]},
		}})
	}
	body, err := json.Marshal(map[string]any{"token": map[string]any{"catalog": catalog}})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// allServicesAt lists every service VKE uses at one address, the way a cloud lists them: Nova, Neutron and
// Octavia at their root, Cinder with its version.
func allServicesAt(base string) map[string]string {
	return map[string]string{"compute": base, "network": base, "load-balancer": base, "volumev3": base + "/v3"}
}

// useTestCatalog makes the endpoint lookup answer from urls with no Keystone to ask: the catalog request of
// the resolver it puts in place never leaves the process.
func useTestCatalog(t *testing.T, urls map[string]string) {
	t.Helper()
	resolver := newEndpointResolver()
	resolver.client = http.Client{Transport: serviceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(testCatalogBody(urls))),
			Request:    r,
		}, nil
	})}
	testutil.SwapVar(t, &openStackEndpoints, resolver)
	testutil.SetConfig(t, map[string]any{"IDENTITY_ENDPOINT": "http://keystone.test"})
}

type serviceRoundTripFunc func(*http.Request) (*http.Response, error)

func (f serviceRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
