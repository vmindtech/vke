package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmindtech/vke/internal/testutil"
)

// A Keystone reached over https, as every deployment's is: what its catalog lists has to be https too.
const testKeystone = "https://keystone.example.test:5000"

type listedEndpoint struct {
	serviceType       string
	endpointInterface string
	region            string
	url               string
}

func publicEndpoint(serviceType, url string) listedEndpoint {
	return listedEndpoint{serviceType: serviceType, endpointInterface: "public", region: "RegionOne", url: url}
}

// catalogOf is Keystone's answer to a token validating itself (GET /v3/auth/tokens), with a catalog that
// lists the given endpoints in the given order.
func catalogOf(endpoints ...listedEndpoint) string {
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
	var catalog []*service
	byType := map[string]*service{}
	for _, listed := range endpoints {
		entry, ok := byType[listed.serviceType]
		if !ok {
			entry = &service{Type: listed.serviceType}
			byType[listed.serviceType] = entry
			catalog = append(catalog, entry)
		}
		entry.Endpoints = append(entry.Endpoints, endpoint{
			Interface: listed.endpointInterface, Region: listed.region, RegionID: listed.region, URL: listed.url,
		})
	}
	body, err := json.Marshal(map[string]any{"token": map[string]any{"catalog": catalog}})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// answerCatalogWith puts a resolver in place whose catalog request is answered with body, as a Keystone at
// identityEndpoint would answer it, and returns how often the catalog was asked for.
func answerCatalogWith(t *testing.T, identityEndpoint, body string) *atomic.Int32 {
	t.Helper()
	asked := &atomic.Int32{}
	resolver := newEndpointResolver()
	resolver.client = http.Client{Transport: serviceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
	testutil.SwapVar(t, &openStackEndpoints, resolver)
	testutil.SetConfig(t, map[string]any{"IDENTITY_ENDPOINT": identityEndpoint})
	return asked
}

func TestOpenStackEndpoint_IsReadFromTheCatalogByServiceType(t *testing.T) {
	for _, tt := range []struct {
		name    string
		listed  []listedEndpoint
		service openStackService
		want    string
	}{
		{
			name:    "compute, listed with its version",
			listed:  []listedEndpoint{publicEndpoint("compute", "https://nova.example.test:8774/v2.1")},
			service: openStackCompute,
			want:    "https://nova.example.test:8774",
		},
		{
			name:    "compute, listed the old way with the project in the path",
			listed:  []listedEndpoint{publicEndpoint("compute", "https://nova.example.test:8774/v2.1/3f1a9c0e5d2b4f6a8c7e1d0b9a8f7e6d")},
			service: openStackCompute,
			want:    "https://nova.example.test:8774",
		},
		{
			name:    "compute, behind a path on a shared host",
			listed:  []listedEndpoint{publicEndpoint("compute", "https://api.example.test/compute/v2.1/")},
			service: openStackCompute,
			want:    "https://api.example.test/compute",
		},
		{
			name: "compute is the type compute and nothing that only resembles it",
			listed: []listedEndpoint{
				publicEndpoint("compute_legacy", "https://legacy.example.test:8774/v2/p1"),
				publicEndpoint("placement", "https://placement.example.test:8778"),
				publicEndpoint("compute", "https://nova.example.test:8774/v2.1"),
			},
			service: openStackCompute,
			want:    "https://nova.example.test:8774",
		},
		{
			name:    "network, listed without a version",
			listed:  []listedEndpoint{publicEndpoint("network", "https://neutron.example.test:9696/")},
			service: openStackNetwork,
			want:    "https://neutron.example.test:9696",
		},
		{
			name:    "network, listed with a version",
			listed:  []listedEndpoint{publicEndpoint("network", "https://neutron.example.test:9696/v2.0")},
			service: openStackNetwork,
			want:    "https://neutron.example.test:9696",
		},
		{
			name:    "load balancer",
			listed:  []listedEndpoint{publicEndpoint("load-balancer", "https://octavia.example.test:9876")},
			service: openStackLoadBalancer,
			want:    "https://octavia.example.test:9876",
		},
		{
			name:    "load balancer, behind a path and listed with a version",
			listed:  []listedEndpoint{publicEndpoint("load-balancer", "https://api.example.test/load-balancer/v2.0")},
			service: openStackLoadBalancer,
			want:    "https://api.example.test/load-balancer",
		},
		{
			name:    "block storage keeps its version and the project that follows it",
			listed:  []listedEndpoint{publicEndpoint("volumev3", "https://cinder.example.test:8776/v3/3f1a9c0e5d2b4f6a8c7e1d0b9a8f7e6d")},
			service: openStackBlockStorage,
			want:    "https://cinder.example.test:8776/v3/3f1a9c0e5d2b4f6a8c7e1d0b9a8f7e6d",
		},
		{
			name:    "block storage listed without a project",
			listed:  []listedEndpoint{publicEndpoint("volumev3", "https://cinder.example.test:8776/v3/")},
			service: openStackBlockStorage,
			want:    "https://cinder.example.test:8776/v3",
		},
		{
			name:    "block storage listed without a version is asked for v3",
			listed:  []listedEndpoint{publicEndpoint("block-storage", "https://api.example.test/volume")},
			service: openStackBlockStorage,
			want:    "https://api.example.test/volume/v3",
		},
		{
			name: "block storage prefers the current type name over its aliases",
			listed: []listedEndpoint{
				publicEndpoint("volume", "https://cinder.example.test:8776/v1/p1"),
				publicEndpoint("volumev2", "https://cinder.example.test:8776/v2/p1"),
				publicEndpoint("volumev3", "https://cinder.example.test:8776/v3/p1"),
				publicEndpoint("block-storage", "https://cinder.example.test:8776/v3"),
			},
			service: openStackBlockStorage,
			want:    "https://cinder.example.test:8776/v3",
		},
		{
			name: "block storage prefers v3 among the aliases",
			listed: []listedEndpoint{
				publicEndpoint("volumev2", "https://cinder.example.test:8776/v2/p1"),
				publicEndpoint("volumev3", "https://cinder.example.test:8776/v3/p1"),
			},
			service: openStackBlockStorage,
			want:    "https://cinder.example.test:8776/v3/p1",
		},
		{
			name:    "block storage falls back to an older alias when nothing newer is listed",
			listed:  []listedEndpoint{publicEndpoint("volumev2", "https://cinder.example.test:8776/v2/p1")},
			service: openStackBlockStorage,
			want:    "https://cinder.example.test:8776/v2/p1",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			answerCatalogWith(t, testKeystone, catalogOf(tt.listed...))

			got, err := openStackEndpoints.endpoint("tok", tt.service)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// The addresses used to be configuration keys. They are gone: nothing an operator sets takes the place of
// what the catalog lists.
func TestOpenStackEndpoint_NoSettingTakesThePlaceOfTheCatalog(t *testing.T) {
	answerCatalogWith(t, testKeystone, catalogOf(
		publicEndpoint("compute", "https://nova.example.test:8774/v2.1"),
		publicEndpoint("network", "https://neutron.example.test:9696"),
		publicEndpoint("load-balancer", "https://octavia.example.test:9876"),
		publicEndpoint("volumev3", "https://cinder.example.test:8776/v3"),
	))
	testutil.SetConfig(t, map[string]any{
		"COMPUTE_ENDPOINT":       "https://elsewhere.example.test:8774",
		"NETWORK_ENDPOINT":       "https://elsewhere.example.test:9696",
		"LOAD_BALANCER_ENDPOINT": "https://elsewhere.example.test:9876",
		"BLOCK_STORAGE_ENDPOINT": "https://elsewhere.example.test:8776/v3",
	})

	for service, want := range map[openStackService]string{
		openStackCompute:      "https://nova.example.test:8774",
		openStackNetwork:      "https://neutron.example.test:9696",
		openStackLoadBalancer: "https://octavia.example.test:9876",
		openStackBlockStorage: "https://cinder.example.test:8776/v3",
	} {
		got, err := openStackEndpoints.endpoint("tok", service)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
}

func TestOpenStackEndpoint_UsesTheConfiguredInterface(t *testing.T) {
	catalog := catalogOf(
		listedEndpoint{"compute", "admin", "RegionOne", "https://nova-admin.example.test:8774/v2.1"},
		listedEndpoint{"compute", "internal", "RegionOne", "https://nova-internal.example.test:8774/v2.1"},
		listedEndpoint{"compute", "public", "RegionOne", "https://nova.example.test:8774/v2.1"},
		listedEndpoint{"network", "public", "RegionOne", "https://neutron.example.test:9696"},
	)

	for _, tt := range []struct {
		name      string
		setting   any
		want      string
		wantError string
	}{
		{name: "public when nothing is set", setting: nil, want: "https://nova.example.test:8774"},
		{name: "public", setting: "public", want: "https://nova.example.test:8774"},
		{name: "internal", setting: "internal", want: "https://nova-internal.example.test:8774"},
		{name: "admin", setting: "admin", want: "https://nova-admin.example.test:8774"},
		{name: "case and surrounding spaces do not matter", setting: " Internal ", want: "https://nova-internal.example.test:8774"},
		{name: "anything else is refused", setting: "private", wantError: "OPENSTACK_ENDPOINT_INTERFACE must be public, internal or admin"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			asked := answerCatalogWith(t, testKeystone, catalog)
			if tt.setting != nil {
				testutil.SetConfig(t, map[string]any{"OPENSTACK_ENDPOINT_INTERFACE": tt.setting})
			}

			got, err := openStackEndpoints.endpoint("tok", openStackCompute)

			if tt.wantError != "" {
				require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
				assert.Contains(t, err.Error(), tt.wantError)
				assert.Zero(t, asked.Load(), "the catalog must not be read for an interface that does not exist")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("a service the catalog does not list on that interface is an error, not another interface", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, catalog)
		testutil.SetConfig(t, map[string]any{"OPENSTACK_ENDPOINT_INTERFACE": "internal"})

		_, err := openStackEndpoints.endpoint("tok", openStackNetwork)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), "lists no internal endpoint of type network")
	})
}

func TestOpenStackEndpoint_Region(t *testing.T) {
	twoRegions := catalogOf(
		listedEndpoint{"compute", "public", "RegionOne", "https://nova-one.example.test:8774/v2.1"},
		listedEndpoint{"compute", "public", "RegionTwo", "https://nova-two.example.test:8774/v2.1"},
		listedEndpoint{"network", "public", "RegionTwo", "https://neutron-two.example.test:9696"},
	)

	t.Run("a service listed in one region needs no setting", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, twoRegions)

		got, err := openStackEndpoints.endpoint("tok", openStackNetwork)

		require.NoError(t, err)
		assert.Equal(t, "https://neutron-two.example.test:9696", got)
	})

	t.Run("a service listed in several regions is not guessed", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, twoRegions)

		_, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), "more than one region (RegionOne, RegionTwo)")
		assert.Contains(t, err.Error(), "OPENSTACK_REGION")
	})

	t.Run("OPENSTACK_REGION picks the region", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, twoRegions)
		testutil.SetConfig(t, map[string]any{"OPENSTACK_REGION": "RegionTwo"})

		got, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.NoError(t, err)
		assert.Equal(t, "https://nova-two.example.test:8774", got)
	})

	t.Run("a region the service is not listed in is an error", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, twoRegions)
		testutil.SetConfig(t, map[string]any{"OPENSTACK_REGION": "RegionOne"})

		_, err := openStackEndpoints.endpoint("tok", openStackNetwork)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), `lists no public endpoint of type network in region "RegionOne"`)
	})

	t.Run("a catalog that names regions only by the older field", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, `{"token":{"catalog":[{"type":"compute","endpoints":[
			{"interface":"public","region":"RegionTwo","url":"https://nova-two.example.test:8774/v2.1"},
			{"interface":"public","region":"RegionOne","url":"https://nova-one.example.test:8774/v2.1"}]}]}}`)
		testutil.SetConfig(t, map[string]any{"OPENSTACK_REGION": "RegionOne"})

		got, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.NoError(t, err)
		assert.Equal(t, "https://nova-one.example.test:8774", got)
	})
}

// The caller's token is sent to whatever address comes out of here.
func TestOpenStackEndpoint_RefusesAnAddressATokenShouldNotBeSentTo(t *testing.T) {
	for _, tt := range []struct {
		name      string
		listed    string
		wantError string
	}{
		{"plain http behind an https Keystone", "http://nova.example.test:8774/v2.1", "not https (http://nova.example.test:8774)"},
		{"credentials in the address", "https://operator:hunter2@nova.example.test:8774/v2.1", "malformed compute endpoint"},
		{"a query", "https://nova.example.test:8774/v2.1?next=https://elsewhere.example.test", "malformed compute endpoint"},
		{"a fragment", "https://nova.example.test:8774/v2.1#servers", "malformed compute endpoint"},
		{"no host", "https:///v2.1", "malformed compute endpoint"},
		{"another scheme", "ftp://nova.example.test/v2.1", "malformed compute endpoint"},
		{"no scheme", "nova.example.test:8774/v2.1", "malformed compute endpoint"},
		{"a template Keystone did not fill in", "https://nova.example.test:8774/v2.1/$(project_id)s", "malformed compute endpoint"},
		{"an older template Keystone did not fill in", "https://nova.example.test:8774/v2.1/%(tenant_id)s", "malformed compute endpoint"},
		{"nothing", "", "malformed compute endpoint"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			answerCatalogWith(t, testKeystone, catalogOf(publicEndpoint("compute", tt.listed)))

			got, err := openStackEndpoints.endpoint("tok", openStackCompute)

			require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
			assert.Empty(t, got)
			assert.Contains(t, err.Error(), tt.wantError)
			assert.NotContains(t, err.Error(), "hunter2")
		})
	}

	// A Keystone that is itself reached over plain http has nothing left to protect, which is what the
	// fake clouds of the other tests are.
	t.Run("plain http is taken only when Keystone is plain http too", func(t *testing.T) {
		answerCatalogWith(t, "http://keystone.lab.test:5000", catalogOf(
			publicEndpoint("compute", "http://nova.lab.test:8774/v2.1"),
			publicEndpoint("network", "https://neutron.lab.test:9696"),
		))

		compute, err := openStackEndpoints.endpoint("tok", openStackCompute)
		require.NoError(t, err)
		assert.Equal(t, "http://nova.lab.test:8774", compute)

		network, err := openStackEndpoints.endpoint("tok", openStackNetwork)
		require.NoError(t, err)
		assert.Equal(t, "https://neutron.lab.test:9696", network)
	})
}

func TestOpenStackEndpoint_CatalogIsReadWithTheCallersTokenAndRemembered(t *testing.T) {
	var mu sync.Mutex
	var tokens []string
	status := http.StatusOK
	keystone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		// The token validates itself, and asks for the catalog by not asking to leave it out.
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/v3/auth/tokens", r.URL.RequestURI())
		assert.Equal(t, r.Header.Get("X-Auth-Token"), r.Header.Get("X-Subject-Token"))
		tokens = append(tokens, r.Header.Get("X-Auth-Token"))
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = io.WriteString(w, testCatalogBody(map[string]string{
			"compute": "http://nova.lab.test:8774/v2.1", "network": "http://neutron.lab.test:9696",
		}))
	}))
	t.Cleanup(keystone.Close)
	answer := func(code int) {
		mu.Lock()
		defer mu.Unlock()
		status = code
	}
	asked := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tokens...)
	}

	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	resolver := newEndpointResolver()
	resolver.now = func() time.Time { return now }
	testutil.SwapVar(t, &openStackEndpoints, resolver)
	testutil.SetConfig(t, map[string]any{"IDENTITY_ENDPOINT": keystone.URL + "/"})

	compute := func(token string) (string, error) { return openStackEndpoints.endpoint(token, openStackCompute) }

	// One answer serves every service the token asks about.
	got, err := compute("tok-a")
	require.NoError(t, err)
	assert.Equal(t, "http://nova.lab.test:8774", got)
	got, err = openStackEndpoints.endpoint("tok-a", openStackNetwork)
	require.NoError(t, err)
	assert.Equal(t, "http://neutron.lab.test:9696", got)
	assert.Equal(t, []string{"tok-a"}, asked())

	// Another token reads its own catalog: Keystone fills project IDs into the addresses per token.
	_, err = compute("tok-b")
	require.NoError(t, err)
	assert.Equal(t, []string{"tok-a", "tok-b"}, asked())

	// An answer is used for catalogFreshFor and then read again.
	now = now.Add(catalogFreshFor - time.Second)
	_, err = compute("tok-a")
	require.NoError(t, err)
	assert.Len(t, asked(), 2)
	now = now.Add(time.Second)
	_, err = compute("tok-a")
	require.NoError(t, err)
	assert.Equal(t, []string{"tok-a", "tok-b", "tok-a"}, asked())
	lastGoodAnswer := now

	// Keystone failing does not stop calls to the other services while the last answer is recent.
	answer(http.StatusInternalServerError)
	now = now.Add(catalogFreshFor)
	got, err = compute("tok-a")
	require.NoError(t, err)
	assert.Equal(t, "http://nova.lab.test:8774", got)
	assert.Len(t, asked(), 4)

	// It does once that answer is catalogUsableFor old.
	now = lastGoodAnswer.Add(catalogUsableFor)
	_, err = compute("tok-a")
	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
	assert.Contains(t, err.Error(), "status code 500")
	assert.Len(t, asked(), 5)

	answer(http.StatusOK)
	_, err = compute("tok-a")
	require.NoError(t, err)
	assert.Len(t, asked(), 6)

	// A token Keystone no longer accepts is forgotten at once: the remembered answer is not used for it,
	// neither now nor while Keystone is failing afterwards.
	answer(http.StatusUnauthorized)
	now = now.Add(catalogFreshFor)
	_, err = compute("tok-a")
	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
	assert.Contains(t, err.Error(), "status code 401")
	answer(http.StatusInternalServerError)
	_, err = compute("tok-a")
	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
	assert.Len(t, asked(), 8)
}

func TestOpenStackEndpoint_NothingIsAskedWithoutATokenOrAKeystoneAddress(t *testing.T) {
	t.Run("no token", func(t *testing.T) {
		asked := answerCatalogWith(t, testKeystone, catalogOf(publicEndpoint("compute", "https://nova.example.test:8774/v2.1")))

		for _, token := range []string{"", "   "} {
			_, err := openStackEndpoints.endpoint(token, openStackCompute)
			require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
			assert.Contains(t, err.Error(), "no token")
		}
		assert.Zero(t, asked.Load())
	})

	t.Run("no Keystone address", func(t *testing.T) {
		asked := answerCatalogWith(t, "", catalogOf(publicEndpoint("compute", "https://nova.example.test:8774/v2.1")))

		_, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), "IDENTITY_ENDPOINT is not set")
		assert.Zero(t, asked.Load())
	})
}

// Go repeats custom headers on a redirect, also to another host. The catalog request carries the token.
func TestOpenStackEndpoint_ARedirectIsNotFollowedWithTheToken(t *testing.T) {
	var elsewhereReached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhereReached.Add(1)
		_, _ = io.WriteString(w, testCatalogBody(map[string]string{"compute": "http://nova.lab.test:8774/v2.1"}))
	}))
	t.Cleanup(elsewhere.Close)
	keystone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/v3/auth/tokens", http.StatusFound)
	}))
	t.Cleanup(keystone.Close)
	testutil.SwapVar(t, &openStackEndpoints, newEndpointResolver())
	testutil.SetConfig(t, map[string]any{"IDENTITY_ENDPOINT": keystone.URL})

	_, err := openStackEndpoints.endpoint("tok", openStackCompute)

	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
	assert.Contains(t, err.Error(), "status code 302")
	assert.Zero(t, elsewhereReached.Load(), "the token was sent on to the redirect target")
}

func TestOpenStackEndpoint_AnAnswerThatIsNotACatalogIsAnError(t *testing.T) {
	t.Run("not JSON", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, "<html>gateway timeout</html>")

		_, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), "decode the service catalog")
	})

	// A token that is not scoped to a project validates without a catalog.
	t.Run("no catalog in the answer", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, `{"token":{"user":{"id":"user-1"},"roles":[]}}`)

		_, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), "carries no service catalog")
	})

	t.Run("an empty catalog", func(t *testing.T) {
		answerCatalogWith(t, testKeystone, `{"token":{"catalog":[]}}`)

		_, err := openStackEndpoints.endpoint("tok", openStackCompute)

		require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
		assert.Contains(t, err.Error(), "lists no public endpoint of type compute")
	})
}

func TestEndpointResolver_RemembersABoundedNumberOfTokens(t *testing.T) {
	resolver := newEndpointResolver()
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	key := func(i int) catalogKey { return catalogKey(sha256.Sum256([]byte(fmt.Sprint(i)))) }

	// Full, with one entry too old to be used for anything.
	resolver.remember(key(0), catalogEntry{readAt: start.Add(-2 * catalogUsableFor)})
	for i := 1; i < catalogCacheSize; i++ {
		resolver.remember(key(i), catalogEntry{readAt: start})
	}
	require.Len(t, resolver.entries, catalogCacheSize)

	// Room is made by dropping what is of no use.
	resolver.remember(key(catalogCacheSize), catalogEntry{readAt: start})
	assert.Len(t, resolver.entries, catalogCacheSize)
	assert.NotContains(t, resolver.entries, key(0))
	assert.Contains(t, resolver.entries, key(1))

	// An entry that is already there is replaced without dropping anything.
	resolver.remember(key(1), catalogEntry{readAt: start.Add(time.Minute)})
	assert.Len(t, resolver.entries, catalogCacheSize)

	// Full of fresh entries: it starts over rather than grow.
	resolver.remember(key(catalogCacheSize+1), catalogEntry{readAt: start})
	assert.LessOrEqual(t, len(resolver.entries), catalogCacheSize)
	assert.Contains(t, resolver.entries, key(catalogCacheSize+1))
}

// fakeCloud is one https server standing in for Nova, Neutron, Octavia and Cinder behind a path each. It
// records what it is asked and fails the test if a request comes without the token.
func fakeCloud(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	cloud := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		assert.Equal(t, "tok", r.Header.Get("X-Auth-Token"))
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/networking/v2.0/subnets/"):
			_, _ = io.WriteString(w, `{"subnet":{"id":"subnet-1"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/networking/v2.0/security-groups":
			_, _ = io.WriteString(w, `{"security_groups":[]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/load-balancer/v2/lbaas/loadbalancers":
			_, _ = io.WriteString(w, `{"loadbalancers":[]}`)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/volume/"):
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/compute/"):
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(cloud.Close)
	return cloud, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// fakeKeystone is an https Keystone that answers the catalog request with catalog and counts the requests.
func fakeKeystone(t *testing.T, catalog func() string) *atomic.Int32 {
	t.Helper()
	asked := &atomic.Int32{}
	keystone := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		assert.Equal(t, "/v3/auth/tokens", r.URL.Path)
		assert.Equal(t, "tok", r.Header.Get("X-Auth-Token"))
		assert.Equal(t, "tok", r.Header.Get("X-Subject-Token"))
		_, _ = io.WriteString(w, catalog())
	}))
	t.Cleanup(keystone.Close)
	resolver := newEndpointResolver()
	resolver.client.Transport = keystone.Client().Transport
	testutil.SwapVar(t, &openStackEndpoints, resolver)
	testutil.SetConfig(t, map[string]any{"IDENTITY_ENDPOINT": keystone.URL})
	return asked
}

// The calls of every service end up at the address the catalog lists for its type, with the paths VKE has
// always used below it.
func TestOpenStackCalls_GoWhereTheCatalogSays(t *testing.T) {
	cloud, seen := fakeCloud(t)
	asked := fakeKeystone(t, func() string {
		return catalogOf(
			publicEndpoint("compute", cloud.URL+"/compute/v2.1"),
			publicEndpoint("network", cloud.URL+"/networking"),
			publicEndpoint("load-balancer", cloud.URL+"/load-balancer"),
			publicEndpoint("volumev3", cloud.URL+"/volume/v3/project-1"),
		)
	})
	ctx := context.Background()
	network := &networkService{logger: testutil.NopLogger(), client: *cloud.Client()}
	compute := &computeService{logger: testutil.NopLogger(), client: *cloud.Client()}
	loadBalancer := &loadbalancerService{logger: testutil.NopLogger(), client: *cloud.Client()}

	subnet, err := network.GetSubnetByID(ctx, "tok", "subnet-1")
	require.NoError(t, err)
	assert.Equal(t, "subnet-1", subnet.Subnet.ID)
	_, err = network.ListSecurityGroupsByName(ctx, "tok", "demo cluster")
	require.NoError(t, err)
	require.NoError(t, compute.DeleteServerGroup(ctx, "tok", "group-1"))
	require.NoError(t, compute.DeleteVolume(ctx, "tok", "vol-1"))
	absent, err := loadBalancer.LoadBalancerAbsent(ctx, "tok", "lb-1")
	require.NoError(t, err)
	assert.True(t, absent)
	id, err := loadBalancer.FindLoadBalancerIDByName(ctx, "tok", "demo lb")
	require.NoError(t, err)
	assert.Empty(t, id)

	assert.Equal(t, []string{
		"GET /networking/v2.0/subnets/subnet-1",
		"GET /networking/v2.0/security-groups?name=demo+cluster",
		"DELETE /compute/v2.1/os-server-groups/group-1",
		"DELETE /volume/v3/project-1/volumes/vol-1",
		"GET /load-balancer/v2/lbaas/loadbalancers/lb-1",
		"GET /load-balancer/v2/lbaas/loadbalancers?name=demo+lb",
	}, seen())
	assert.EqualValues(t, 1, asked.Load(), "the catalog is read once for the token, not once per call")
}

func TestOpenStackCalls_FailWithoutReachingAnythingWhenTheServiceIsNotListed(t *testing.T) {
	cloud, seen := fakeCloud(t)
	fakeKeystone(t, func() string {
		return catalogOf(publicEndpoint("compute", cloud.URL+"/compute/v2.1"))
	})
	loadBalancer := &loadbalancerService{logger: testutil.NopLogger(), client: *cloud.Client()}
	network := &networkService{logger: testutil.NopLogger(), client: *cloud.Client()}

	_, err := loadBalancer.LoadBalancerAbsent(context.Background(), "tok", "lb-1")
	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
	assert.Contains(t, err.Error(), "load balancer")

	_, err = network.ListSecurityGroupsByName(context.Background(), "tok", "demo")
	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)

	assert.Empty(t, seen())
}

// With Keystone on https, a catalog entry on plain http stops the call before the token goes anywhere.
func TestOpenStackCalls_NeverLeaveTLSBecauseOfACatalogEntry(t *testing.T) {
	var reached atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(plain.Close)
	fakeKeystone(t, func() string {
		return catalogOf(publicEndpoint("compute", plain.URL+"/v2.1"))
	})
	compute := &computeService{logger: testutil.NopLogger(), client: http.Client{}}

	err := compute.DeleteServerGroup(context.Background(), "tok", "group-1")

	require.ErrorIs(t, err, ErrOpenStackEndpointUnresolved)
	assert.Contains(t, err.Error(), "not https")
	assert.Zero(t, reached.Load())
}
