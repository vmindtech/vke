package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/testutil"
)

// tokenValidationURI is the one Keystone call every authorization makes: the token validating itself.
const tokenValidationURI = "/v3/auth/tokens?nocatalog"

func tokenBody(scope string, roles ...string) string {
	quoted := make([]string, 0, len(roles))
	for _, role := range roles {
		quoted = append(quoted, `{"id":"role-`+role+`","name":"`+role+`"}`)
	}
	body := `{"token":{"user":{"id":"user-1"},"roles":[` + strings.Join(quoted, ",") + `]`
	if scope != "" {
		body += "," + scope
	}
	return body + "}}"
}

func projectScope(id string) string { return `"project":{"id":"` + id + `","name":"demo"}` }

// fromCredential is what Keystone adds to the validation answer of a token issued from an application
// credential.
func fromCredential(scope, id string) string {
	return scope + `,"application_credential":{"id":"` + id + `","name":"credential-for-vke-cid-1-cluster","restricted":true}`
}

// The token must be scoped to the cluster's project and its user must hold the member role there. Being
// able to read the project (the old check) let in everyone listed under "not a member" below.
func TestCheckAuthToken(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
		// reason is the cause wrapped next to ErrAuthTokenRejected; nil means the failure is not a
		// rejection (Keystone may be down), so a delete job may still retry with the same token.
		reason error
	}{
		{name: "member of the project", status: 200, body: tokenBody(projectScope("p1"), "member")},
		{name: "member among other roles", status: 200, body: tokenBody(projectScope("p1"), "reader", "load-balancer_admin", "member")},
		{name: "admin whose role implies member", status: 200, body: tokenBody(projectScope("p1"), "admin", "member", "reader")},
		{name: "role name in another case", status: 200, body: tokenBody(projectScope("p1"), "Member")},

		// not a member
		{name: "cloud admin scoped to the admin project", status: 200, body: tokenBody(projectScope("admin-project"), "admin", "member"),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "member of another project", status: 200, body: tokenBody(projectScope("p2"), "member"),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "unscoped token", status: 200, body: tokenBody(""),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "domain-scoped token", status: 200, body: tokenBody(`"domain":{"id":"p1"}`, "admin", "member"),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "system-scoped token", status: 200, body: tokenBody(`"system":{"all":true}`, "admin", "member", "reader"),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "project id differing only in case", status: 200, body: tokenBody(projectScope("P1"), "member"),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "reader of the project", status: 200, body: tokenBody(projectScope("p1"), "reader"),
			wantErr: `role "member" is required`, reason: ErrAuthTokenNotProjectMember},
		{name: "admin without the member role", status: 200, body: tokenBody(projectScope("p1"), "admin"),
			wantErr: `role "member" is required`, reason: ErrAuthTokenNotProjectMember},
		{name: "project scope without any role", status: 200, body: tokenBody(projectScope("p1")),
			wantErr: `role "member" is required`, reason: ErrAuthTokenNotProjectMember},
		{name: "role that only contains the name", status: 200, body: tokenBody(projectScope("p1"), "load-balancer_member", "_member_"),
			wantErr: `role "member" is required`, reason: ErrAuthTokenNotProjectMember},

		// token not accepted by Keystone
		{name: "unauthorized", status: 401, body: `{}`, wantErr: "401", reason: ErrAuthTokenNotAccepted},
		{name: "forbidden", status: 403, body: `{}`, wantErr: "403", reason: ErrAuthTokenNotAccepted},
		{name: "token not found", status: 404, body: `{}`, wantErr: "404", reason: ErrAuthTokenNotAccepted},

		// Keystone did not answer the question
		{name: "keystone unavailable", status: 503, body: `{}`, wantErr: "503"},
		{name: "invalid JSON", status: 200, body: `{`, wantErr: "unexpected EOF"},
		{name: "answer without a token user", status: 200, body: `{"project":{"id":"p1"},"roles":[{"name":"member"}]}`, wantErr: "no token user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{method: "GET", uri: tokenValidationURI, status: tt.status, body: tt.body,
				check: func(r *http.Request) { assert.Equal(t, "tok", r.Header.Get("X-Subject-Token")) },
			})
			svc := NewIdentityService(testutil.NopLogger())
			err := svc.CheckAuthToken(context.Background(), "tok", "p1")
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, tt.reason != nil, errors.Is(err, ErrAuthTokenRejected))
			for _, reason := range []error{ErrAuthTokenNotAccepted, ErrAuthTokenProjectMismatch, ErrAuthTokenNotProjectMember, ErrAuthTokenNotClusterCredential} {
				assert.Equal(t, reason == tt.reason, errors.Is(err, reason), "reason %v", reason)
			}
			assert.NotContains(t, err.Error(), "user-1", "the error is stored and shown to project users")
		})
	}
}

// Membership is the same for a user's own token and for a token of any application credential in the
// project, the in-cluster credentials of other clusters included: none of that is told apart here.
func TestCheckAuthToken_DoesNotLookAtTheCredential(t *testing.T) {
	for name, scope := range map[string]string{
		"user token":                   projectScope("p1"),
		"application credential token": fromCredential(projectScope("p1"), "ac-1"),
		"another cluster's credential": fromCredential(projectScope("p1"), "ac-2"),
	} {
		t.Run(name, func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{method: "GET", uri: tokenValidationURI, status: 200, body: tokenBody(scope, "member")})
			require.NoError(t, NewIdentityService(testutil.NopLogger()).CheckAuthToken(context.Background(), "tok", "p1"))
		})
	}
}

// Storing a cluster's kubeconfig is for that cluster alone: a member of the project is not enough, the
// token has to come from the application credential on the cluster's row.
func TestCheckClusterCredentialToken(t *testing.T) {
	blank := " "
	tests := []struct {
		name   string
		status int
		body   string
		// credential is the application credential on the cluster's row; nil stands for "ac-1".
		credential *string
		wantErr    string
		reason     error // as in TestCheckAuthToken: nil means the failure is not a rejection
	}{
		{name: "token of the cluster's own credential", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "ac-1"), "load-balancer_admin", "member")},

		// members of the project who are not this cluster
		{name: "project user's own token", status: 200, body: tokenBody(projectScope("p1"), "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "project admin's own token", status: 200, body: tokenBody(projectScope("p1"), "admin", "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "credential of another cluster in the project", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "ac-2"), "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "user's own application credential", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "0f3c"), "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "credential id differing only in case", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "AC-1"), "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "credential id that only contains the id", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "ac-10"), "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "credential object without an id", status: 200, body: tokenBody(projectScope("p1")+`,"application_credential":{"name":"ac-1"}`, "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},
		{name: "credential named like the cluster's id", status: 200, body: tokenBody(projectScope("p1")+`,"application_credential":{"id":"other","name":"ac-1"}`, "member"),
			wantErr: "not issued from the cluster's application credential", reason: ErrAuthTokenNotClusterCredential},

		// A cluster without a credential on record is nobody's. A token that was not issued from any
		// application credential carries an empty id too, and the two must never be taken for a match.
		{name: "no credential on record, user token", status: 200, body: tokenBody(projectScope("p1"), "member"), credential: new(string),
			wantErr: "no application credential on record", reason: ErrAuthTokenNotClusterCredential},
		{name: "no credential on record, credential object without an id", status: 200, body: tokenBody(projectScope("p1")+`,"application_credential":{"id":""}`, "member"), credential: new(string),
			wantErr: "no application credential on record", reason: ErrAuthTokenNotClusterCredential},
		{name: "blank credential on record, user token", status: 200, body: tokenBody(projectScope("p1"), "member"), credential: &blank,
			wantErr: "no application credential on record", reason: ErrAuthTokenNotClusterCredential},
		{name: "no credential on record, credential token", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "ac-1"), "member"), credential: new(string),
			wantErr: "no application credential on record", reason: ErrAuthTokenNotClusterCredential},

		// Everything CheckAuthToken refuses is refused here first, with its own reason.
		{name: "the credential, scoped to another project", status: 200, body: tokenBody(fromCredential(projectScope("p2"), "ac-1"), "member"),
			wantErr: "token scope does not match the project", reason: ErrAuthTokenProjectMismatch},
		{name: "the credential, without the member role", status: 200, body: tokenBody(fromCredential(projectScope("p1"), "ac-1"), "load-balancer_admin"),
			wantErr: `role "member" is required`, reason: ErrAuthTokenNotProjectMember},
		{name: "token keystone does not accept", status: 401, body: `{}`, wantErr: "401", reason: ErrAuthTokenNotAccepted},
		{name: "keystone unavailable", status: 503, body: `{}`, wantErr: "503"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{method: "GET", uri: tokenValidationURI, status: tt.status, body: tt.body,
				check: func(r *http.Request) { assert.Equal(t, "tok", r.Header.Get("X-Subject-Token")) },
			})
			credential := "ac-1"
			if tt.credential != nil {
				credential = *tt.credential
			}
			err := NewIdentityService(testutil.NopLogger()).CheckClusterCredentialToken(context.Background(), "tok", "p1", credential)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, tt.reason != nil, errors.Is(err, ErrAuthTokenRejected))
			for _, reason := range []error{ErrAuthTokenNotAccepted, ErrAuthTokenProjectMismatch, ErrAuthTokenNotProjectMember, ErrAuthTokenNotClusterCredential} {
				assert.Equal(t, reason == tt.reason, errors.Is(err, reason), "reason %v", reason)
			}
			assert.NotContains(t, err.Error(), "user-1", "the error is stored and shown to project users")
		})
	}
}

// The same refusals without a request to Keystone as CheckAuthToken, whatever credential is asked for.
func TestCheckClusterCredentialToken_RefusesWithoutAskingKeystone(t *testing.T) {
	for _, tt := range []struct {
		name    string
		token   string
		project string
		reason  error
	}{
		{"empty token", "", "p1", ErrAuthTokenNotAccepted},
		{"empty project", "tok", "", ErrAuthTokenProjectMismatch},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serviceHTTPServer(t) // no step: any request to Keystone fails the test
			err := NewIdentityService(testutil.NopLogger()).CheckClusterCredentialToken(context.Background(), tt.token, tt.project, "ac-1")
			require.ErrorIs(t, err, ErrAuthTokenRejected)
			require.ErrorIs(t, err, tt.reason)
		})
	}
}

// The role that makes a user a member is the deployment's choice (some clouds call it "user").
func TestCheckAuthToken_UsesConfiguredMemberRole(t *testing.T) {
	for _, tt := range []struct {
		role  string
		roles []string
		ok    bool
	}{
		{"user", []string{"user"}, true},
		{"user", []string{"member"}, false},
		{" member ", []string{"member"}, true},
	} {
		t.Run(tt.role+"/"+strings.Join(tt.roles, ","), func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{method: "GET", uri: tokenValidationURI, status: 200, body: tokenBody(projectScope("p1"), tt.roles...)})
			viper.Set("OPENSTACK_USER_OR_MEMBER_ROLE", tt.role)
			err := NewIdentityService(testutil.NopLogger()).CheckAuthToken(context.Background(), "tok", "p1")
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrAuthTokenNotProjectMember)
		})
	}
}

// Nothing to ask Keystone: these can never be a member, and "v3/projects/" with an empty project used to
// answer 200 to an admin token and pass.
func TestCheckAuthToken_RefusesWithoutAskingKeystone(t *testing.T) {
	for _, tt := range []struct {
		name    string
		token   string
		project string
		role    string
		reason  error
	}{
		{"empty token", "", "p1", "member", ErrAuthTokenNotAccepted},
		{"blank token", "  ", "p1", "member", ErrAuthTokenNotAccepted},
		{"empty project", "tok", "", "member", ErrAuthTokenProjectMismatch},
		{"blank project", "tok", " ", "member", ErrAuthTokenProjectMismatch},
		// No role configured: fails closed, but as a VKE fault and not as a verdict on the token.
		{"member role not configured", "tok", "p1", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serviceHTTPServer(t) // no step: any request to Keystone fails the test
			viper.Set("OPENSTACK_USER_OR_MEMBER_ROLE", tt.role)
			err := NewIdentityService(testutil.NopLogger()).CheckAuthToken(context.Background(), tt.token, tt.project)
			require.Error(t, err)
			if tt.reason == nil {
				require.ErrorContains(t, err, "OPENSTACK_USER_OR_MEMBER_ROLE must be set")
				assert.NotErrorIs(t, err, ErrAuthTokenRejected)
				return
			}
			require.ErrorIs(t, err, ErrAuthTokenRejected)
			require.ErrorIs(t, err, tt.reason)
		})
	}
}

func TestAuthenticateWithApplicationCredential(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		token   string
		wantErr string
	}{
		{"created", 201, "issued-token", ""},
		{"ok", 200, "issued-token", ""},
		{"missing token", 201, "", "missing X-Subject-Token"},
		{"unauthorized", 401, "", "401"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{
				method: "POST", uri: "/v3/auth/tokens", status: tt.status,
				headers: map[string]string{"X-Subject-Token": tt.token},
				check: func(r *http.Request) {
					assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
					var body request.AuthenticateWithApplicationCredentialRequest
					if assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
						assert.Equal(t, []string{"application_credential"}, body.Auth.Identity.Methods)
						assert.Equal(t, "ac-1", body.Auth.Identity.ApplicationCredential.ID)
						assert.Equal(t, "secret", body.Auth.Identity.ApplicationCredential.Secret)
					}
				},
			})
			svc := NewIdentityService(testutil.NopLogger())
			got, err := svc.AuthenticateWithApplicationCredential(context.Background(), "ac-1", "secret")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.token, got)
		})
	}
}

func identityTokenStep(t *testing.T) serviceHTTPStep {
	t.Helper()
	return serviceHTTPStep{method: "GET", uri: tokenValidationURI, status: 200,
		body:  `{"token":{"user":{"id":"user-1"}}}`,
		check: func(r *http.Request) { assert.Equal(t, "tok", r.Header.Get("X-Subject-Token")) },
	}
}

func TestCreateApplicationCredential_Success(t *testing.T) {
	serviceHTTPServer(t, identityTokenStep(t), serviceHTTPStep{
		method: "POST", uri: "/v3/users/user-1/application_credentials", status: 201,
		body: `{"application_credential":{"id":"ac-1","secret":"returned-secret"}}`,
		check: func(r *http.Request) {
			var body request.CreateApplicationCredentialRequest
			if assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
				assert.Equal(t, "credential-for-vke-cid-1-cluster", body.ApplicationCredential.Name)
				_, err := uuid.Parse(body.ApplicationCredential.Secret)
				assert.NoError(t, err)
				assert.Equal(t, []map[string]string{{"name": "load-balancer_admin"}, {"name": "member"}}, body.ApplicationCredential.Roles)
			}
		},
	})
	svc := NewIdentityService(testutil.NopLogger())
	got, err := svc.CreateApplicationCredential(context.Background(), "cid-1", "tok")
	require.NoError(t, err)
	assert.Equal(t, "ac-1", got.Credential.ID)
	assert.Equal(t, "returned-secret", got.Credential.Secret)
}

func TestApplicationCredential_TokenLookupFailureStopsMutation(t *testing.T) {
	for _, action := range []string{"create", "delete"} {
		t.Run(action, func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{method: "GET", uri: tokenValidationURI, status: 401})
			svc := NewIdentityService(testutil.NopLogger())
			var err error
			if action == "create" {
				_, err = svc.CreateApplicationCredential(context.Background(), "cid-1", "tok")
			} else {
				err = svc.DeleteApplicationCredential(context.Background(), "tok", "ac-1")
			}
			require.ErrorContains(t, err, "401")
		})
	}
}

func TestDeleteApplicationCredential(t *testing.T) {
	for _, status := range []int{204, 404, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			serviceHTTPServer(t, identityTokenStep(t), serviceHTTPStep{
				method: "DELETE", uri: "/v3/users/user-1/application_credentials/ac-1", status: status,
			})
			svc := NewIdentityService(testutil.NopLogger())
			err := svc.DeleteApplicationCredential(context.Background(), "tok", "ac-1")
			if status == 204 {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "failed to delete application credential")
			}
		})
	}
}

func TestIdentity_TransportFailure(t *testing.T) {
	testutil.SetConfig(t, map[string]any{"IDENTITY_ENDPOINT": "https://identity.example.test", "OPENSTACK_USER_OR_MEMBER_ROLE": "member"})
	svc := NewIdentityService(testutil.NopLogger()).(*identityService)
	boom := errors.New("connection reset")
	svc.client.Transport = serviceRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, boom })
	err := svc.CheckAuthToken(context.Background(), "tok", "p1")
	require.ErrorIs(t, err, boom)
	// Keystone never answered, so this is not a verdict on the token: a delete job must stay retryable.
	assert.NotErrorIs(t, err, ErrAuthTokenRejected)
}

func TestRedactIdentityResponseBody(t *testing.T) {
	t.Run("redacts nested secrets", func(t *testing.T) {
		in := []byte(`{"error":{"code":401,"message":"denied"},"application_credential":{"id":"ac-1","secret":"s3cr3t"},"token":"tok-value"}`)
		got := redactIdentityResponseBody(in)
		assert.NotContains(t, got, "s3cr3t")
		assert.NotContains(t, got, "tok-value")
		assert.Contains(t, got, "[REDACTED]")
		assert.Contains(t, got, "denied")
	})
	t.Run("omits unparseable body", func(t *testing.T) {
		assert.Equal(t, "[unparseable body omitted]", redactIdentityResponseBody([]byte(`{not-json`)))
	})
	t.Run("empty body", func(t *testing.T) {
		assert.Equal(t, "", redactIdentityResponseBody(nil))
		assert.Equal(t, "", redactIdentityResponseBody([]byte{}))
	})
	t.Run("truncates before parse", func(t *testing.T) {
		// Oversized non-JSON should still be omitted after truncation (truncated JSON is invalid).
		big := make([]byte, identityLogBodyMax+100)
		for i := range big {
			big[i] = 'a'
		}
		assert.Equal(t, "[unparseable body omitted]", redactIdentityResponseBody(big))
	})
}

func TestAuthenticateWithApplicationCredential_LogsStatusWithoutLeakingSecret(t *testing.T) {
	serviceHTTPServer(t, serviceHTTPStep{
		method: "POST", uri: "/v3/auth/tokens", status: 401,
		body: `{"error":{"message":"Unauthorized","secret":"should-not-matter"}}`,
	})
	svc := NewIdentityService(testutil.NopLogger())
	got, err := svc.AuthenticateWithApplicationCredential(context.Background(), "ac-1", "secret")
	require.ErrorContains(t, err, "401")
	assert.Empty(t, got)
	assert.NotContains(t, err.Error(), "should-not-matter")
	assert.NotContains(t, err.Error(), "secret")
}

func TestCreateExpiringApplicationCredential(t *testing.T) {
	expiresAt := time.Now().Add(6 * time.Hour)
	serviceHTTPServer(t, identityTokenStep(t), serviceHTTPStep{
		method: "POST", uri: "/v3/users/user-1/application_credentials", status: 201,
		body: `{"application_credential":{"id":"pc-1","secret":"returned-secret"}}`,
		check: func(r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if !assert.NoError(t, err) {
				return
			}
			// left at Keystone's default (restricted): the credential cannot mint or delete other credentials
			assert.NotContains(t, string(raw), "unrestricted")
			var body request.CreateApplicationCredentialRequest
			if assert.NoError(t, json.Unmarshal(raw, &body)) {
				assert.Equal(t, "vke-provision-cid-1", body.ApplicationCredential.Name)
				assert.Equal(t, expiresAt.UTC().Format("2006-01-02T15:04:05Z"), body.ApplicationCredential.ExpiresAt,
					"Keystone, not VKE, must be what ends the credential")
				assert.Len(t, body.ApplicationCredential.Secret, 64, "256 random bits, hex encoded")
				assert.Equal(t, []map[string]string{{"name": "load-balancer_admin"}, {"name": "member"}}, body.ApplicationCredential.Roles)
			}
		},
	})
	svc := NewIdentityService(testutil.NopLogger())
	got, err := svc.CreateExpiringApplicationCredential(context.Background(), "tok", "vke-provision-cid-1", "desc", expiresAt)
	require.NoError(t, err)
	assert.Equal(t, "pc-1", got.Credential.ID)
	assert.Equal(t, "returned-secret", got.Credential.Secret)
}

func TestCreateExpiringApplicationCredential_RejectsPastExpiry(t *testing.T) {
	serviceHTTPServer(t) // no request may be sent
	svc := NewIdentityService(testutil.NopLogger())
	_, err := svc.CreateExpiringApplicationCredential(context.Background(), "tok", "vke-provision-cid-1", "desc", time.Now().Add(-time.Minute))
	require.ErrorContains(t, err, "must be in the future")
}

// The in-cluster credential keeps no expiry: the cluster needs it for as long as it lives.
func TestCreateApplicationCredential_HasNoExpiry(t *testing.T) {
	serviceHTTPServer(t, identityTokenStep(t), serviceHTTPStep{
		method: "POST", uri: "/v3/users/user-1/application_credentials", status: 201,
		body: `{"application_credential":{"id":"ac-1","secret":"returned-secret"}}`,
		check: func(r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if assert.NoError(t, err) {
				assert.NotContains(t, string(raw), "expires_at")
			}
		},
	})
	svc := NewIdentityService(testutil.NopLogger())
	_, err := svc.CreateApplicationCredential(context.Background(), "cid-1", "tok")
	require.NoError(t, err)
}

func TestAuthenticateWithApplicationCredential_RejectedCredential(t *testing.T) {
	for _, tc := range []struct {
		status   int
		rejected bool
	}{
		{401, true},  // wrong secret, expired or revoked
		{404, true},  // credential no longer exists
		{403, false}, // policy problem, not a dead credential
		{503, false}, // Keystone unavailable: retry
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			serviceHTTPServer(t, serviceHTTPStep{method: "POST", uri: "/v3/auth/tokens", status: tc.status, body: `{}`})
			svc := NewIdentityService(testutil.NopLogger())
			_, err := svc.AuthenticateWithApplicationCredential(context.Background(), "ac-1", "secret")
			require.Error(t, err)
			assert.Equal(t, tc.rejected, errors.Is(err, ErrApplicationCredentialRejected))
		})
	}
}
