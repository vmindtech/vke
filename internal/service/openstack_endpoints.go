package service

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/pkg/constants"
)

// Where VKE finds Nova, Neutron, Octavia and Cinder.
//
// The configuration names Keystone (IDENTITY_ENDPOINT) and the endpoint interface to use
// (OPENSTACK_ENDPOINT_INTERFACE), and no other service. Those are looked up by type in Keystone's service
// catalog; there is no setting that puts a fixed address in their place. The catalog is the one Keystone
// returns when the token a call is made with validates itself: VKE has no identity of its own, and that
// is the Keystone request it already makes for every caller, so no other Keystone route has to be reachable.
//
// The first master of a cluster authenticates at the same Keystone address, so IDENTITY_ENDPOINT has to be
// reachable from cluster nodes as well as from VKE. The other services are reached by VKE only.

// ErrOpenStackEndpointUnresolved wraps every reason VKE could not tell where a service is.
var ErrOpenStackEndpointUnresolved = errors.New("openstack endpoint could not be resolved")

type openStackService int

const (
	openStackCompute openStackService = iota
	openStackNetwork
	openStackLoadBalancer
	openStackBlockStorage
)

type openStackServiceSpec struct {
	// name is what the service is called in error messages.
	name string
	// types are the catalog service types that name this service, most preferred first.
	types []string
	// keepsVersion is true where VKE's request paths start below the API version, so the catalog URL is
	// used whole: Cinder's ".../v3/<project>" followed by "volumes/<id>". For the other services the
	// request paths carry the version themselves ("v2.1/servers"), and the catalog URL is cut back to the
	// root of the service.
	keepsVersion bool
}

// The types follow the OpenStack service types authority. Block storage is the only one with aliases
// still in use: most clouds register Cinder v3 as "volumev3".
var openStackServices = map[openStackService]openStackServiceSpec{
	openStackCompute:      {name: "compute", types: []string{"compute"}},
	openStackNetwork:      {name: "network", types: []string{"network"}},
	openStackLoadBalancer: {name: "load balancer", types: []string{"load-balancer"}},
	openStackBlockStorage: {
		name:         "block storage",
		types:        []string{"block-storage", "volumev3", "block-store", "volumev2", "volume"},
		keepsVersion: true,
	},
}

const (
	// catalogFreshFor is how long a catalog answer is used before Keystone is asked again.
	catalogFreshFor = 5 * time.Minute
	// catalogUsableFor is how long the last good answer keeps being used while Keystone cannot be reached,
	// so that an identity outage does not also stop work that only needs the other services.
	catalogUsableFor = time.Hour
	// catalogCacheSize bounds how many tokens have their catalog remembered.
	catalogCacheSize = 1024
	// catalogBodyMax bounds how much of a catalog answer is read.
	catalogBodyMax = 4 << 20

	defaultCatalogInterface    = "public"
	blockStorageDefaultVersion = "v3"
)

var catalogInterfaces = map[string]bool{"public": true, "internal": true, "admin": true}

// apiVersionSegment matches the path segment an OpenStack API version is published under ("v3", "v2.1").
var apiVersionSegment = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)?$`)

type catalogEndpoint struct {
	Interface string `json:"interface"`
	Region    string `json:"region"`
	RegionID  string `json:"region_id"`
	URL       string `json:"url"`
}

type catalogService struct {
	Type      string            `json:"type"`
	Endpoints []catalogEndpoint `json:"endpoints"`
}

type catalogEntry struct {
	services []catalogService
	readAt   time.Time
}

// catalogRefusedError means Keystone no longer accepts the token, as opposed to not answering.
type catalogRefusedError struct{ error }

// catalogKey is a hash of the Keystone address and the token, so the cache never holds a token.
type catalogKey [sha256.Size]byte

type endpointResolver struct {
	client http.Client
	now    func() time.Time

	mu      sync.Mutex
	entries map[catalogKey]catalogEntry
}

var openStackEndpoints = newEndpointResolver()

func newEndpointResolver() *endpointResolver {
	return &endpointResolver{
		client: http.Client{
			Timeout: openStackRequestTimeout,
			// The request carries the caller's token. Go repeats custom headers on a redirect, to another
			// host too, so a redirect is taken as the answer instead of being followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:     time.Now,
		entries: map[catalogKey]catalogEntry{},
	}
}

// newOpenStackRequest builds a request for path below the service's endpoint. When the endpoint cannot be
// resolved the error comes back where http.NewRequest's did, so callers handle both in the same branch.
func newOpenStackRequest(authToken string, service openStackService, method, path string, body io.Reader) (*http.Request, error) {
	target, err := openStackURL(authToken, service, path)
	if err != nil {
		return nil, err
	}
	return http.NewRequest(method, target, body)
}

// openStackURL is the service's endpoint followed by path.
func openStackURL(authToken string, service openStackService, path string) (string, error) {
	base, err := openStackEndpoints.endpoint(authToken, service)
	if err != nil {
		return "", err
	}
	return base + "/" + path, nil
}

// endpoint returns the address request paths of the service are appended to, without a trailing slash.
func (r *endpointResolver) endpoint(authToken string, service openStackService) (string, error) {
	spec, ok := openStackServices[service]
	if !ok {
		return "", fmt.Errorf("%w: unknown service %d", ErrOpenStackEndpointUnresolved, service)
	}
	resolved, err := r.fromCatalog(authToken, spec, config.GlobalConfig.GetEndpointsConfig())
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrOpenStackEndpointUnresolved, spec.name, err)
	}
	return resolved, nil
}

func (r *endpointResolver) fromCatalog(authToken string, spec openStackServiceSpec, cfg config.APIEndpointsConfig) (string, error) {
	endpointInterface := strings.ToLower(strings.TrimSpace(cfg.CatalogInterface))
	if endpointInterface == "" {
		endpointInterface = defaultCatalogInterface
	}
	if !catalogInterfaces[endpointInterface] {
		return "", fmt.Errorf("OPENSTACK_ENDPOINT_INTERFACE must be public, internal or admin, not %q", cfg.CatalogInterface)
	}

	services, err := r.catalog(authToken, cfg.IdentityEndpoint)
	if err != nil {
		return "", err
	}
	listed, err := pickCatalogEndpoint(services, spec, endpointInterface, strings.TrimSpace(cfg.CatalogRegion))
	if err != nil {
		return "", err
	}
	// Following the catalog must not be what takes a token off TLS: when Keystone is reached over https,
	// so is everything it lists.
	return normalizeCatalogEndpoint(listed, spec, isHTTPSURL(cfg.IdentityEndpoint))
}

// catalog returns the token's service catalog, from memory while the last answer is fresh.
func (r *endpointResolver) catalog(authToken, identityEndpoint string) ([]catalogService, error) {
	if strings.TrimSpace(authToken) == "" {
		return nil, errors.New("there is no token to read the service catalog with")
	}
	identityEndpoint = strings.TrimRight(strings.TrimSpace(identityEndpoint), "/")
	if identityEndpoint == "" {
		return nil, errors.New("IDENTITY_ENDPOINT is not set, so the service catalog cannot be read")
	}
	key := catalogKey(sha256.Sum256([]byte(identityEndpoint + "\x00" + authToken)))
	now := r.now()

	r.mu.Lock()
	entry, known := r.entries[key]
	r.mu.Unlock()
	if known && now.Sub(entry.readAt) < catalogFreshFor {
		return entry.services, nil
	}

	services, err := r.readCatalog(authToken, identityEndpoint)
	if err != nil {
		var refused *catalogRefusedError
		if errors.As(err, &refused) {
			r.forget(key)
			return nil, err
		}
		if known && now.Sub(entry.readAt) < catalogUsableFor {
			return entry.services, nil
		}
		return nil, err
	}
	r.remember(key, catalogEntry{services: services, readAt: now})
	return services, nil
}

// readCatalog has the token validate itself at Keystone and returns the catalog that comes with the answer.
func (r *endpointResolver) readCatalog(authToken, identityEndpoint string) ([]catalogService, error) {
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/%s", identityEndpoint, constants.TokenPath), nil)
	if err != nil {
		return nil, fmt.Errorf("build the service catalog request: %w", err)
	}
	req.Header = make(http.Header)
	req.Header.Add("X-Auth-Token", authToken)
	req.Header.Add("X-Subject-Token", authToken)
	req.Header.Add("Accept", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read the service catalog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, identityLogBodyMax))
		err := fmt.Errorf("read the service catalog: status code %d", resp.StatusCode)
		switch resp.StatusCode {
		// 404 is how Keystone answers for a subject token it does not know.
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return nil, &catalogRefusedError{err}
		}
		return nil, err
	}

	var answer struct {
		Token struct {
			Catalog []catalogService `json:"catalog"`
		} `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, catalogBodyMax)).Decode(&answer); err != nil {
		return nil, fmt.Errorf("decode the service catalog: %w", err)
	}
	if answer.Token.Catalog == nil {
		// A token that is not scoped to a project has none, and neither has an answer that is not Keystone's.
		return nil, errors.New("the token's validation answer carries no service catalog")
	}
	return knownCatalogServices(answer.Token.Catalog), nil
}

// knownCatalogServices keeps the services VKE can ask for, so an entry stays small whatever else the cloud
// has registered.
func knownCatalogServices(all []catalogService) []catalogService {
	wanted := map[string]bool{}
	for _, spec := range openStackServices {
		for _, serviceType := range spec.types {
			wanted[serviceType] = true
		}
	}
	var kept []catalogService
	for _, service := range all {
		if wanted[service.Type] {
			kept = append(kept, service)
		}
	}
	return kept
}

func (r *endpointResolver) remember(key catalogKey, entry catalogEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := r.entries[key]; !known && len(r.entries) >= catalogCacheSize {
		// Make room: first what can no longer be used at all, then what would be read again anyway, and
		// if every entry is fresh, all of it rather than growing without bound.
		for _, limit := range []time.Duration{catalogUsableFor, catalogFreshFor, 0} {
			for k, e := range r.entries {
				if entry.readAt.Sub(e.readAt) >= limit {
					delete(r.entries, k)
				}
			}
			if len(r.entries) < catalogCacheSize {
				break
			}
		}
	}
	r.entries[key] = entry
}

func (r *endpointResolver) forget(key catalogKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, key)
}

// pickCatalogEndpoint returns the URL the catalog lists for the service on the wanted interface. Types are
// tried in order of preference and the first one with a matching endpoint decides. Without a region the
// catalog has to offer the service in exactly one: picking one of several would be a guess.
func pickCatalogEndpoint(services []catalogService, spec openStackServiceSpec, endpointInterface, region string) (string, error) {
	for _, serviceType := range spec.types {
		var listed []string
		regions := map[string]bool{}
		for _, service := range services {
			if service.Type != serviceType {
				continue
			}
			for _, endpoint := range service.Endpoints {
				if !strings.EqualFold(strings.TrimSpace(endpoint.Interface), endpointInterface) {
					continue
				}
				if region != "" && endpoint.RegionID != region && endpoint.Region != region {
					continue
				}
				endpointRegion := endpoint.RegionID
				if endpointRegion == "" {
					endpointRegion = endpoint.Region
				}
				regions[endpointRegion] = true
				listed = append(listed, endpoint.URL)
			}
		}
		if len(listed) == 0 {
			continue
		}
		if region == "" && len(regions) > 1 {
			names := make([]string, 0, len(regions))
			for name := range regions {
				names = append(names, name)
			}
			sort.Strings(names)
			return "", fmt.Errorf("the service catalog lists %s endpoints of type %q in more than one region (%s); set OPENSTACK_REGION",
				endpointInterface, serviceType, strings.Join(names, ", "))
		}
		return listed[0], nil
	}

	where := ""
	if region != "" {
		where = fmt.Sprintf(" in region %q", region)
	}
	return "", fmt.Errorf("the service catalog lists no %s endpoint of type %s%s",
		endpointInterface, strings.Join(spec.types, ", "), where)
}

// normalizeCatalogEndpoint turns a catalog URL into the base VKE's request paths are appended to. The
// caller's token is sent there, so only a plain http(s) URL is taken, and with requireHTTPS only https.
func normalizeCatalogEndpoint(listed string, spec openStackServiceSpec, requireHTTPS bool) (string, error) {
	listed = strings.TrimSpace(listed)
	u, err := url.Parse(listed)
	// "$(" and "%(" are what a URL template looks like when Keystone did not fill it in.
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") || strings.Contains(listed, "$(") || strings.Contains(listed, "%(") {
		return "", fmt.Errorf("the service catalog lists a malformed %s endpoint", spec.name)
	}
	if requireHTTPS && u.Scheme != "https" {
		return "", fmt.Errorf("the service catalog lists a %s endpoint that is not https (%s://%s)", spec.name, u.Scheme, u.Host)
	}

	var segments []string
	versionAt := -1
	for _, segment := range strings.Split(u.EscapedPath(), "/") {
		if segment == "" {
			continue
		}
		if versionAt < 0 && apiVersionSegment.MatchString(segment) {
			versionAt = len(segments)
		}
		segments = append(segments, segment)
	}
	switch {
	case spec.keepsVersion && versionAt < 0:
		segments = append(segments, blockStorageDefaultVersion)
	case !spec.keepsVersion && versionAt >= 0:
		segments = segments[:versionAt]
	}

	base := u.Scheme + "://" + u.Host
	if len(segments) > 0 {
		base += "/" + strings.Join(segments, "/")
	}
	return base, nil
}
