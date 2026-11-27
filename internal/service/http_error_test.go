package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/testutil"
)

func TestErrorResponseBody(t *testing.T) {
	response := func(body io.Reader) *http.Response {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     http.Header{"X-Openstack-Request-Id": {"req-header-value"}},
			Body:       io.NopCloser(body),
		}
	}

	t.Run("body only, without the response headers", func(t *testing.T) {
		got := errorResponseBody(response(strings.NewReader("  {\"forbidden\":{\"message\":\"quota exceeded\"}}\n")))
		assert.Equal(t, `{"forbidden":{"message":"quota exceeded"}}`, got)
	})

	t.Run("long body is cut", func(t *testing.T) {
		got := errorResponseBody(response(strings.NewReader(strings.Repeat("x", maxErrorBodyBytes*4))))
		assert.Equal(t, strings.Repeat("x", maxErrorBodyBytes)+" [truncated]", got)
	})

	t.Run("body of exactly the limit is not marked as cut", func(t *testing.T) {
		got := errorResponseBody(response(strings.NewReader(strings.Repeat("x", maxErrorBodyBytes))))
		assert.Equal(t, strings.Repeat("x", maxErrorBodyBytes), got)
	})

	t.Run("unreadable body is reported in the text", func(t *testing.T) {
		broken := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(errors.New("connection reset by peer")))
		got := errorResponseBody(response(broken))
		assert.Equal(t, "partial [response body could not be read: connection reset by peer]", got)
	})

	t.Run("no response", func(t *testing.T) {
		assert.Empty(t, errorResponseBody(nil))
		assert.Empty(t, errorResponseBody(&http.Response{}))
	})
}

// brokenBodyClient answers every request with status and a body that fails while it is being read,
// as happens when OpenStack drops the connection in the middle of an error response.
func brokenBodyClient(status int) http.Client {
	return http.Client{Transport: serviceRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
			Header:     http.Header{},
			Body:       io.NopCloser(io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(errors.New("connection reset by peer")))),
			Request:    r,
		}, nil
	})}
}

// These calls used to end the whole process (log.Fatalln) when the body of a failed response could not
// be read: one dropped connection took the API server, or the worker and every job it was running,
// down. Reaching the assertions at all is the point of the test; under the old code the test binary exits.
func TestOpenStackCreates_UnreadableErrorBodyIsAnErrorNotAProcessExit(t *testing.T) {
	testutil.SetConfig(t, map[string]any{
		"COMPUTE_ENDPOINT": "http://nova.invalid",
		"NETWORK_ENDPOINT": "http://neutron.invalid",
	})
	compute := &computeService{logger: testutil.NopLogger(), client: brokenBodyClient(http.StatusInternalServerError)}
	network := &networkService{logger: testutil.NopLogger(), client: brokenBodyClient(http.StatusInternalServerError)}

	for _, tt := range []struct {
		name string
		call func() error
	}{
		{"compute", func() error {
			_, err := compute.CreateCompute(context.Background(), "tok", request.CreateComputeRequest{})
			return err
		}},
		{"security group rule for a CIDR", func() error {
			return network.CreateSecurityGroupRuleForIP(context.Background(), "tok", request.CreateSecurityGroupRuleForIpRequest{})
		}},
		{"security group rule for a group", func() error {
			return network.CreateSecurityGroupRuleForSG(context.Background(), "tok", request.CreateSecurityGroupRuleForSgRequest{})
		}},
		{"floating IP", func() error {
			_, err := network.CreateFloatingIP(context.Background(), "tok", request.CreateFloatingIPRequest{})
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "status code: 500")
			assert.Contains(t, err.Error(), "response body could not be read")
		})
	}
}

// The error of a failed create ends up in the service log and in the cluster's error list, which the
// project's members read through the API. It carries the start of the response body and nothing else:
// no status line, no response headers, and not an unbounded amount of what OpenStack sent back.
func TestOpenStackCreates_ErrorCarriesABoundedBodyAndNoHeaders(t *testing.T) {
	longBody := `{"forbidden":{"message":"Quota exceeded for cores"}}` + strings.Repeat(" padding", maxErrorBodyBytes)

	for _, tt := range []struct {
		name, uri string
		call      func(*logrus.Logger) error
	}{
		{"compute", "/v2.1/servers", func(l *logrus.Logger) error {
			_, err := NewComputeService(l, nil, nil).CreateCompute(context.Background(), "tok", request.CreateComputeRequest{})
			return err
		}},
		{"security group rule for a CIDR", "/v2.0/security-group-rules", func(l *logrus.Logger) error {
			return NewNetworkService(l).CreateSecurityGroupRuleForIP(context.Background(), "tok", request.CreateSecurityGroupRuleForIpRequest{})
		}},
		{"security group rule for a group", "/v2.0/security-group-rules", func(l *logrus.Logger) error {
			return NewNetworkService(l).CreateSecurityGroupRuleForSG(context.Background(), "tok", request.CreateSecurityGroupRuleForSgRequest{})
		}},
		{"floating IP", "/v2.0/floatingips", func(l *logrus.Logger) error {
			_, err := NewNetworkService(l).CreateFloatingIP(context.Background(), "tok", request.CreateFloatingIPRequest{})
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{
				method: "POST", uri: tt.uri, status: http.StatusForbidden, body: longBody,
				headers: map[string]string{"X-Openstack-Request-Id": "req-header-value"},
			})
			logger, hook := logtest.NewNullLogger()

			err := tt.call(logger)
			require.Error(t, err)

			assert.Contains(t, err.Error(), "status code: 403")
			assert.Contains(t, err.Error(), "Quota exceeded for cores")
			assert.Contains(t, err.Error(), "[truncated]")
			assert.Less(t, len(err.Error()), maxErrorBodyBytes+200)

			logged := fmt.Sprint(err)
			for _, entry := range hook.AllEntries() {
				logged += fmt.Sprint(entry.Message, entry.Data)
			}
			for _, leaked := range []string{"req-header-value", "X-Openstack-Request-Id", "HTTP/1.1", "Content-Length"} {
				assert.NotContains(t, logged, leaked)
			}
		})
	}
}

func TestNewNetworkService_ClientHasTheSharedTimeout(t *testing.T) {
	svc, ok := NewNetworkService(testutil.NopLogger()).(*networkService)
	require.True(t, ok)
	assert.Equal(t, CreateHTTPClient().Timeout, svc.client.Timeout)
	assert.Positive(t, svc.client.Timeout)
}

// Every Neutron call goes through the service's client and so gives up when that client's timeout
// passes. Each used to build its own http.Client without one: an endpoint that accepted the connection
// and then went silent held the API request, or the worker job, open for good.
func TestNetworkService_EveryCallGivesUpOnAnEndpointThatDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})
	testutil.SetConfig(t, map[string]any{"NETWORK_ENDPOINT": server.URL, "COMPUTE_ENDPOINT": server.URL})

	svc := &networkService{logger: testutil.NopLogger(), client: http.Client{Timeout: 50 * time.Millisecond}}
	ctx := context.Background()

	for _, tt := range []struct {
		name string
		call func() error
	}{
		{"ListSubnetByName", func() error { _, err := svc.ListSubnetByName(ctx, "workers", "tok"); return err }},
		{"GetNetworkID", func() error { _, err := svc.GetNetworkID(ctx, "tok", "sub-1"); return err }},
		{"CreateSecurityGroup", func() error {
			_, err := svc.CreateSecurityGroup(ctx, "tok", request.CreateSecurityGroupRequest{})
			return err
		}},
		{"GetNetworkPort", func() error { _, err := svc.GetNetworkPort(ctx, "tok", "port-1"); return err }},
		{"CreateNetworkPort", func() error {
			_, err := svc.CreateNetworkPort(ctx, "tok", request.CreateNetworkPortRequest{})
			return err
		}},
		{"CreateSecurityGroupRuleForIP", func() error {
			return svc.CreateSecurityGroupRuleForIP(ctx, "tok", request.CreateSecurityGroupRuleForIpRequest{})
		}},
		{"CreateSecurityGroupRuleForSG", func() error {
			return svc.CreateSecurityGroupRuleForSG(ctx, "tok", request.CreateSecurityGroupRuleForSgRequest{})
		}},
		{"CreateFloatingIP", func() error {
			_, err := svc.CreateFloatingIP(ctx, "tok", request.CreateFloatingIPRequest{})
			return err
		}},
		{"GetFloatingIP", func() error { _, err := svc.GetFloatingIP(ctx, "tok", "fip-1"); return err }},
		{"DeleteSecurityGroup", func() error { return svc.DeleteSecurityGroup(ctx, "tok", "sg-1") }},
		{"DeleteFloatingIP", func() error { return svc.DeleteFloatingIP(ctx, "tok", "fip-1") }},
		{"GetSecurityGroupByID", func() error { _, err := svc.GetSecurityGroupByID(ctx, "tok", "sg-1"); return err }},
		{"ListSecurityGroupsByName", func() error { _, err := svc.ListSecurityGroupsByName(ctx, "tok", "sg"); return err }},
		{"GetSubnetByID", func() error { _, err := svc.GetSubnetByID(ctx, "tok", "sub-1"); return err }},
		{"GetComputeNetworkPorts", func() error { _, err := svc.GetComputeNetworkPorts(ctx, "tok", "server-1"); return err }},
		{"DeleteNetworkPort", func() error { return svc.DeleteNetworkPort(ctx, "tok", "port-1") }},
		{"GetSecurityGroupPorts", func() error { _, err := svc.GetSecurityGroupPorts(ctx, "tok", "sg-1"); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- tt.call() }()
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("the call is still waiting for an endpoint that does not answer")
			}
		})
	}
}
