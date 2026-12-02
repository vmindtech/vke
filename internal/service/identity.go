package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/pkg/constants"
)

// ErrAuthTokenRejected means the token may not do what was asked: Keystone does not accept it, it is scoped
// to another project (or to none), its user is not a member of the project, or the work is reserved for the
// cluster's own credential and the token is not that. Retrying with the same token cannot succeed, unlike
// transport or 5xx failures. One of the reasons below is always wrapped next to it.
var ErrAuthTokenRejected = errors.New(constants.ErrAuthTokenRejected)

var (
	// ErrAuthTokenNotAccepted: Keystone answered 401/403/404 for the token (invalid, expired or revoked).
	ErrAuthTokenNotAccepted = errors.New(constants.ErrAuthTokenNotAccepted)
	// ErrAuthTokenProjectMismatch: the token is valid but scoped to another project, or to no project at all.
	ErrAuthTokenProjectMismatch = errors.New(constants.ErrAuthTokenProjectMismatch)
	// ErrAuthTokenNotProjectMember: the token is scoped to the project but its user has no member role there.
	ErrAuthTokenNotProjectMember = errors.New(constants.ErrAuthTokenNotProjectMember)
	// ErrAuthTokenNotClusterCredential: the token belongs to a project member, but it was not issued from
	// the application credential of the cluster it tries to act for. See CheckClusterCredentialToken.
	ErrAuthTokenNotClusterCredential = errors.New(constants.ErrAuthTokenNotClusterCredential)
)

func rejectToken(reason error, detail string) error {
	return fmt.Errorf("%w: %w: %s", ErrAuthTokenRejected, reason, detail)
}

// ErrApplicationCredentialRejected means Keystone refused an application credential (401/404): it has
// expired, was revoked, or never existed. Retrying with the same credential cannot succeed.
var ErrApplicationCredentialRejected = errors.New(constants.ErrApplicationCredentialRejected)

type IIdentityService interface {
	CheckAuthToken(ctx context.Context, authToken, projectID string) error
	// CheckClusterCredentialToken is CheckAuthToken plus one more condition: the token was issued from
	// applicationCredentialID, the in-cluster credential of the cluster the caller acts for.
	CheckClusterCredentialToken(ctx context.Context, authToken, projectID, applicationCredentialID string) error
	CreateApplicationCredential(ctx context.Context, clusterUUID, authToken string) (resource.CreateApplicationCredentialResponse, error)
	CreateExpiringApplicationCredential(ctx context.Context, authToken, name, description string, expiresAt time.Time) (resource.CreateApplicationCredentialResponse, error)
	DeleteApplicationCredential(ctx context.Context, authToken, projectID string) error
	AuthenticateWithApplicationCredential(ctx context.Context, applicationCredentialID, applicationCredentialSecret string) (string, error)
}

type identityService struct {
	logger *logrus.Logger
	client http.Client
}

func NewIdentityService(logger *logrus.Logger) IIdentityService {
	return &identityService{
		logger: logger,
		client: CreateHTTPClient(),
	}
}

const identityLogBodyMax = 2048

// redactIdentityResponseBody prepares a Keystone/OpenStack response body for structured logs:
// truncates to identityLogBodyMax, redacts sensitive JSON fields, and omits unparseable bodies.
func redactIdentityResponseBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	limited := body
	if len(limited) > identityLogBodyMax {
		limited = limited[:identityLogBodyMax]
	}
	var v any
	if err := json.Unmarshal(limited, &v); err != nil {
		return "[unparseable body omitted]"
	}
	redactSensitiveJSON(v)
	out, err := json.Marshal(v)
	if err != nil {
		return "[unparseable body omitted]"
	}
	return string(out)
}

func isSensitiveJSONKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	switch k {
	case "secret", "password", "token", "auth_token", "private_key", "application_credential":
		return true
	}
	for _, part := range []string{"secret", "password", "token", "credential", "private_key"} {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

func redactSensitiveJSON(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if isSensitiveJSONKey(k) {
				t[k] = "[REDACTED]"
				continue
			}
			redactSensitiveJSON(val)
		}
	case []any:
		for _, item := range t {
			redactSensitiveJSON(item)
		}
	}
}

// CheckAuthToken authorizes authToken for projectUUID: the token must be scoped to exactly that project and
// its user must hold the project member role (OPENSTACK_USER_OR_MEMBER_ROLE) there.
//
// Being able to read the project is not enough: cloud admins, domain or system readers and tokens scoped to
// another project can all GET /v3/projects/{id} without belonging to it, and a token scoped elsewhere would
// make every later OpenStack call (application credential, servers, ports) land in that other project.
func (i *identityService) CheckAuthToken(ctx context.Context, authToken, projectUUID string) error {
	_, err := i.authorizeToken(ctx, authToken, projectUUID)
	return err
}

// CheckClusterCredentialToken authorizes authToken for work that only a cluster itself may do: storing the
// kubeconfig people later download for it. Everything CheckAuthToken requires is required here as well. On
// top of that the token must have been issued from applicationCredentialID, the cluster's own in-cluster
// credential.
//
// Project membership cannot carry this on its own: every user of the project is a member, and so is the
// credential of every other cluster in it. Keystone names the application credential a token came from in
// each validation answer and does not let such a token be exchanged for one without that mark, so the
// comparison cannot be satisfied by any other credential of the project.
func (i *identityService) CheckClusterCredentialToken(ctx context.Context, authToken, projectUUID, applicationCredentialID string) error {
	token, err := i.authorizeToken(ctx, authToken, projectUUID)
	if err != nil {
		return err
	}

	logFields := logrus.Fields{
		"projectUUID":                  projectUUID,
		"tokenUserID":                  token.User.ID,
		"tokenApplicationCredentialID": token.ApplicationCredential.ID,
	}
	if strings.TrimSpace(applicationCredentialID) == "" {
		// Fails closed: without a credential on record nothing can prove to be this cluster.
		i.logger.WithFields(logFields).Error("auth token rejected: the cluster has no application credential on record")
		return rejectToken(ErrAuthTokenNotClusterCredential, "the cluster has no application credential on record")
	}
	if token.ApplicationCredential.ID != applicationCredentialID {
		i.logger.WithFields(logFields).Warn("auth token rejected: not issued from the cluster's own credential")
		return rejectToken(ErrAuthTokenNotClusterCredential, "token was not issued from the cluster's application credential")
	}
	return nil
}

// authorizeToken is the membership check behind every token-driven operation, and returns what Keystone
// said about the token for callers that have to look at more than membership.
func (i *identityService) authorizeToken(ctx context.Context, authToken, projectUUID string) (resource.Token, error) {
	if strings.TrimSpace(authToken) == "" {
		return resource.Token{}, rejectToken(ErrAuthTokenNotAccepted, "empty token")
	}
	if strings.TrimSpace(projectUUID) == "" {
		// Nothing owns a resource without a project, so no token can be a member of it.
		return resource.Token{}, rejectToken(ErrAuthTokenProjectMismatch, "no project to authorize against")
	}
	memberRole := strings.TrimSpace(config.GlobalConfig.GetOpenstackRolesConfig().OpenstackMemberOrUserRole)
	if memberRole == "" {
		// Not a rejection: the token may be fine, VKE just cannot tell. Fails closed until configured.
		i.logger.Error("OPENSTACK_USER_OR_MEMBER_ROLE is not set; no token can be authorized")
		return resource.Token{}, errors.New("OPENSTACK_USER_OR_MEMBER_ROLE must be set to authorize tokens")
	}

	token, err := i.validateToken(ctx, authToken)
	if err != nil {
		return resource.Token{}, err
	}

	logFields := logrus.Fields{
		"projectUUID":      projectUUID,
		"tokenProjectUUID": token.Project.ID,
		"tokenUserID":      token.User.ID,
	}
	if token.Project.ID != projectUUID {
		i.logger.WithFields(logFields).Warn("auth token rejected: not scoped to the project")
		return resource.Token{}, rejectToken(ErrAuthTokenProjectMismatch, "token scope does not match the project")
	}
	if !tokenHasRole(token, memberRole) {
		i.logger.WithFields(logFields).WithField("requiredRole", memberRole).Warn("auth token rejected: user is not a project member")
		return resource.Token{}, rejectToken(ErrAuthTokenNotProjectMember, fmt.Sprintf("role %q is required", memberRole))
	}

	return token, nil
}

// tokenHasRole compares role names the way oslo.policy does (case-insensitively). Keystone lists implied
// roles too, so a project admin whose admin role implies member passes as well.
func tokenHasRole(token resource.Token, role string) bool {
	for _, tokenRole := range token.Roles {
		if strings.EqualFold(strings.TrimSpace(tokenRole.Name), role) {
			return true
		}
	}
	return false
}

// validateToken is the single Keystone introspection entry point: it asks Keystone for the token's own
// user, scope and roles, and every caller-token check and user-id lookup goes through it. Every token may
// validate itself (Keystone's token_subject rule), so VKE needs no identity of its own to do this.
func (i *identityService) validateToken(ctx context.Context, authToken string) (resource.Token, error) {
	token := strings.Clone(authToken)
	// nocatalog: the service catalog is by far the largest part of the answer and nothing here reads it.
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/%s?nocatalog", config.GlobalConfig.GetEndpointsConfig().IdentityEndpoint, constants.TokenPath), nil)
	if err != nil {
		i.logger.WithError(err).Error("failed to create request")
		return resource.Token{}, err
	}
	r.Header = make(http.Header)
	r.Header.Add("X-Auth-Token", token)
	r.Header.Add("X-Subject-Token", token)

	resp, err := i.client.Do(r)
	if err != nil {
		i.logger.WithError(err).Error("failed to send request")
		return resource.Token{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, identityLogBodyMax))
		i.logger.WithFields(logrus.Fields{
			"statusCode": resp.StatusCode,
			"body":       redactIdentityResponseBody(body),
		}).Error("failed to fetch token details")
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return resource.Token{}, rejectToken(ErrAuthTokenNotAccepted, fmt.Sprintf("failed to check auth token, status code: %v, error msg: %v", resp.StatusCode, resp.Status))
		}
		return resource.Token{}, fmt.Errorf("failed to check auth token, status code: %v, error msg: %v", resp.StatusCode, resp.Status)
	}

	var respDecoder resource.GetTokenDetailsResponse
	if err := json.NewDecoder(resp.Body).Decode(&respDecoder); err != nil {
		i.logger.WithError(err).Error("failed to decode response")
		return resource.Token{}, err
	}
	if respDecoder.Token.User.ID == "" {
		// 200 without a user is not a token validation answer (wrong endpoint, proxy page); never trust it.
		return resource.Token{}, errors.New("failed to check auth token, identity service returned no token user")
	}
	return respDecoder.Token, nil
}

func (i *identityService) GetTokenDetail(ctx context.Context, authToken string) (string, error) {
	token, err := i.validateToken(ctx, authToken)
	if err != nil {
		return "", err
	}
	return token.User.ID, nil
}

func (i *identityService) CreateApplicationCredential(ctx context.Context, clusterUUID, authToken string) (resource.CreateApplicationCredentialResponse, error) {
	return i.createApplicationCredential(ctx, authToken, request.ApplicationCredential{
		Name:        fmt.Sprintf("credential-for-vke-%s-cluster", clusterUUID),
		Secret:      uuid.New().String(),
		Description: "Application Credential for VKE cluster",
		Roles:       applicationCredentialRoles(),
	})
}

// CreateExpiringApplicationCredential creates a credential that Keystone itself stops honouring at
// expiresAt. VKE uses these for its own work on a project (cluster provisioning, cluster deletion), so
// a copy that outlives VKE's cleanup — in a backup, a log, a stolen row — is dead on its own.
func (i *identityService) CreateExpiringApplicationCredential(ctx context.Context, authToken, name, description string, expiresAt time.Time) (resource.CreateApplicationCredentialResponse, error) {
	if !expiresAt.After(time.Now()) {
		return resource.CreateApplicationCredentialResponse{}, fmt.Errorf("application credential expiry must be in the future")
	}
	secret, err := randomCredentialSecret()
	if err != nil {
		return resource.CreateApplicationCredentialResponse{}, err
	}
	return i.createApplicationCredential(ctx, authToken, request.ApplicationCredential{
		Name:        name,
		Secret:      secret,
		Description: description,
		Roles:       applicationCredentialRoles(),
		ExpiresAt:   expiresAt.UTC().Format("2006-01-02T15:04:05Z"),
	})
}

func applicationCredentialRoles() []map[string]string {
	return []map[string]string{
		{"name": config.GlobalConfig.GetOpenstackRolesConfig().OpenstackLoadbalancerRole},
		{"name": config.GlobalConfig.GetOpenstackRolesConfig().OpenstackMemberOrUserRole},
	}
}

func randomCredentialSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate application credential secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func (i *identityService) createApplicationCredential(ctx context.Context, authToken string, credential request.ApplicationCredential) (resource.CreateApplicationCredentialResponse, error) {
	token := strings.Clone(authToken)
	data, err := json.Marshal(&request.CreateApplicationCredentialRequest{ApplicationCredential: credential})
	if err != nil {
		i.logger.WithError(err).Error("failed to marshal request")
		return resource.CreateApplicationCredentialResponse{}, err
	}
	getUserID, err := i.GetTokenDetail(ctx, authToken)
	if err != nil {
		i.logger.WithError(err).Error("failed to get user id")
		return resource.CreateApplicationCredentialResponse{}, err
	}

	applicationCredentialPath := fmt.Sprintf("v3/users/%s/application_credentials", getUserID)
	r, err := http.NewRequest("POST", fmt.Sprintf("%s/%s", config.GlobalConfig.GetEndpointsConfig().IdentityEndpoint, applicationCredentialPath), bytes.NewBuffer(data))
	if err != nil {
		i.logger.WithError(err).Error("failed to create request")
		return resource.CreateApplicationCredentialResponse{}, err
	}
	r.Header = make(http.Header)
	r.Header.Add("X-Auth-Token", token)
	r.Header.Add("Content-Type", "application/json")

	resp, err := i.client.Do(r)
	if err != nil {
		i.logger.WithError(err).Error("failed to send request")
		return resource.CreateApplicationCredentialResponse{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		i.logger.WithError(err).Error("failed to read response body")
		return resource.CreateApplicationCredentialResponse{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		i.logger.WithFields(logrus.Fields{
			"statusCode":     resp.StatusCode,
			"credentialName": credential.Name,
			"body":           redactIdentityResponseBody(body),
		}).Error("failed to create application credential")
		return resource.CreateApplicationCredentialResponse{}, fmt.Errorf("failed to create application credential, status code: %v, error msg: %v", resp.StatusCode, resp.Status)
	}
	var respDecoder resource.CreateApplicationCredentialResponse
	err = json.Unmarshal(body, &respDecoder)
	if err != nil {
		i.logger.WithError(err).Error("failed to decode response")
		return resource.CreateApplicationCredentialResponse{}, err
	}
	return respDecoder, nil

}

func (i *identityService) DeleteApplicationCredential(ctx context.Context, authToken, applicationCredentialID string) error {
	token := strings.Clone(authToken)
	getUserID, err := i.GetTokenDetail(ctx, token)
	if err != nil {
		logRetryableFailure(i.logger.WithField("applicationCredentialID", applicationCredentialID), err, "failed to get user id")
		return err
	}
	applicationCredentialPath := fmt.Sprintf("v3/users/%s/application_credentials/%v", getUserID, applicationCredentialID)
	r, err := http.NewRequest("DELETE", fmt.Sprintf("%s/%s", config.GlobalConfig.GetEndpointsConfig().IdentityEndpoint, applicationCredentialPath), nil)
	if err != nil {
		i.logger.WithError(err).Error("failed to create request")
		return err
	}
	r.Header = make(http.Header)
	r.Header.Add("X-Auth-Token", token)

	resp, err := i.client.Do(r)
	if err != nil {
		i.logger.WithError(err).Error("failed to send request")
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("failed to delete application credential, status code: %v, error msg: %v", resp.StatusCode, resp.Status)
	}
	return nil
}

func (i *identityService) AuthenticateWithApplicationCredential(ctx context.Context, applicationCredentialID, applicationCredentialSecret string) (string, error) {
	reqBody := &request.AuthenticateWithApplicationCredentialRequest{
		Auth: request.AuthWrapper{
			Identity: request.Identity{
				Methods: []string{"application_credential"},
				ApplicationCredential: request.ApplicationCredentialRef{
					ID:     applicationCredentialID,
					Secret: applicationCredentialSecret,
				},
			},
		},
	}
	data, err := json.Marshal(reqBody)
	if err != nil {
		i.logger.WithError(err).Error("failed to marshal auth request")
		return "", err
	}

	r, err := http.NewRequest("POST", fmt.Sprintf("%s/v3/auth/tokens", config.GlobalConfig.GetEndpointsConfig().IdentityEndpoint), bytes.NewBuffer(data))
	if err != nil {
		i.logger.WithError(err).Error("failed to create request")
		return "", err
	}
	r.Header = make(http.Header)
	r.Header.Add("Content-Type", "application/json")

	resp, err := i.client.Do(r)
	if err != nil {
		i.logger.WithError(err).Error("failed to send request")
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, identityLogBodyMax))
		i.logger.WithFields(logrus.Fields{
			"statusCode": resp.StatusCode,
			"body":       redactIdentityResponseBody(body),
		}).Error("failed to authenticate with application credential")
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusNotFound:
			return "", fmt.Errorf("%w: failed to authenticate with application credential, status code: %v, error msg: %v", ErrApplicationCredentialRejected, resp.StatusCode, resp.Status)
		}
		return "", fmt.Errorf("failed to authenticate with application credential, status code: %v, error msg: %v", resp.StatusCode, resp.Status)
	}

	token := resp.Header.Get("X-Subject-Token")
	if token == "" {
		return "", fmt.Errorf("missing X-Subject-Token in response")
	}
	return token, nil
}
