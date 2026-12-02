package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"

	"github.com/vmindtech/vke/pkg/response"

	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/repository"
	"github.com/vmindtech/vke/internal/service"
	"github.com/vmindtech/vke/pkg/constants"
	"github.com/vmindtech/vke/pkg/queue"
	"github.com/vmindtech/vke/pkg/utils"
)

func getAuthTokenFromHeaders(c *fiber.Ctx) string {
	if t := c.Get("X-Auth-Token"); t != "" {
		return t
	}
	if a := strings.TrimSpace(c.Get("Authorization")); a != "" {
		if strings.HasPrefix(strings.ToLower(a), "bearer ") {
			return strings.TrimSpace(a[7:])
		}
		return a
	}
	return ""
}

var errIdempotencyKeyInUse = errors.New("idempotency key is already used by another job")

// failure writes the answer for a failed service call. A rejected token always decides the status, whatever
// the handler would otherwise answer: 401 when Keystone does not accept the token, 403 when it is valid but
// its user is not a member of the resource's project, or is a member asking for something only the cluster's
// own credential may do. Clients read 2xx as "done" and 404 as "the resource is gone", so neither may ever be
// the answer to an unauthorized call.
func failure(c *fiber.Ctx, err error, status int, msg, clusterUUID, nodeGroupUUID, projectUUID string) error {
	switch {
	case errors.Is(err, service.ErrAuthTokenNotAccepted):
		return c.Status(fiber.StatusUnauthorized).JSON(response.NewErrorResponseWithDetails(
			utils.ErrorBag{Code: utils.UnauthorizedErrCode, Cause: err}, utils.UnauthorizedMsg, clusterUUID, nodeGroupUUID, projectUUID))
	case errors.Is(err, service.ErrAuthTokenNotClusterCredential):
		// A project member, so not the project message: the token is fine, the work is not theirs to do.
		return c.Status(fiber.StatusForbidden).JSON(response.NewErrorResponseWithDetails(
			utils.ErrorBag{Code: utils.ForbiddenErrCode, Cause: err}, utils.ClusterCredentialRequiredMsg, clusterUUID, nodeGroupUUID, projectUUID))
	case errors.Is(err, service.ErrAuthTokenRejected):
		return c.Status(fiber.StatusForbidden).JSON(response.NewErrorResponseWithDetails(
			utils.ErrorBag{Code: utils.ForbiddenErrCode, Cause: err}, utils.ForbiddenMsg, clusterUUID, nodeGroupUUID, projectUUID))
	}
	return c.Status(status).JSON(response.NewErrorResponseWithDetails(err, msg, clusterUUID, nodeGroupUUID, projectUUID))
}

type IAppHandler interface {
	App(c *fiber.Ctx) error
	ClusterInfo(c *fiber.Ctx) error
	CreateCluster(c *fiber.Ctx) error
	GetCluster(c *fiber.Ctx) error
	UpdateCluster(c *fiber.Ctx) error
	GetClustersByProjectId(c *fiber.Ctx) error
	DestroyCluster(c *fiber.Ctx) error
	GetKubeConfig(c *fiber.Ctx) error
	CreateKubeconfig(c *fiber.Ctx) error
	UpdateKubeconfig(c *fiber.Ctx) error
	AddNode(c *fiber.Ctx) error
	GetNodes(c *fiber.Ctx) error
	GetNodeGroups(c *fiber.Ctx) error
	CreateNodeGroup(c *fiber.Ctx) error
	GetClusterFlavor(c *fiber.Ctx) error
	GetClusterErrors(c *fiber.Ctx) error
	NodeBootstrap(c *fiber.Ctx) error
	UpdateNodeGroups(c *fiber.Ctx) error
	DeleteNode(c *fiber.Ctx) error
	DeleteNodeGroup(c *fiber.Ctx) error
}

type appHandler struct {
	appService service.IAppService
}

func NewAppHandler(as service.IAppService) IAppHandler {
	return &appHandler{
		appService: as,
	}
}

func (a *appHandler) App(c *fiber.Ctx) error {
	return c.SendString("vke")
}

func (a *appHandler) ClusterInfo(c *fiber.Ctx) error {
	return c.SendString("vke")
}

func (a *appHandler) CreateCluster(c *fiber.Ctx) error {
	req, err := request.ParseCreateClusterRequestJSON(c.Body())
	if err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(response.NewBodyParserErrorResponse())
	}

	ctx := context.Background()

	authToken := getAuthTokenFromHeaders(c)
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, "", "", req.ProjectID))
	}

	// Authorize before the first job or cluster row is read or written: the idempotency lookup below can retire
	// a job's key, and the name check answers whether a cluster name exists in the project.
	if err := a.appService.Cluster().AuthorizeProject(ctx, authToken, req.ProjectID); err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToCreateClusterMsg, "", "", req.ProjectID)
	}

	// Idempotency: client may send Idempotency-Key header for safe retries. Default is unique per request (cluster UUID–centric),
	// not cluster name — same name after delete must not reuse the old jobs row / RabbitMQ job id.
	idemKey := strings.TrimSpace(c.Get("Idempotency-Key"))
	if idemKey == "" {
		idemKey = "create_cluster:" + uuid.New().String()
	}

	// If this key still maps to a create job whose cluster is gone or terminal, free the unique idempotency_key for a new create.
	if keyJob, keyJobErr := a.appService.Repository().Jobs().GetJobByIdempotencyKey(ctx, idemKey); keyJobErr == nil && keyJob != nil {
		// A create request must never retire or reuse a job it does not own through a client-supplied key:
		// neither another job type (e.g. a running delete) nor another project's create.
		if !ownCreateJob(keyJob, req.ProjectID) {
			return c.Status(fiber.StatusUnprocessableEntity).JSON(
				response.NewErrorResponseWithDetails(errIdempotencyKeyInUse, utils.FailedToCreateClusterMsg, "", "", req.ProjectID))
		}
		keyJobCluster, clusterErr := a.appService.Repository().Cluster().GetClusterByUUID(ctx, keyJob.ClusterUUID)
		if clusterErr != nil || keyJobCluster == nil ||
			keyJobCluster.ClusterStatus == service.DeletedClusterStatus ||
			keyJobCluster.ClusterStatus == service.DeletingClusterStatus ||
			keyJobCluster.ClusterStatus == service.ErrorClusterStatus {
			if retireErr := a.appService.Repository().Jobs().RetireIdempotencyKey(ctx, keyJob.JobUUID); retireErr != nil {
				return c.Status(fiber.StatusUnprocessableEntity).JSON(
					response.NewErrorResponseWithDetails(fmt.Errorf("stale idempotency key could not be cleared: %w", retireErr), utils.FailedToCreateClusterMsg, "", "", req.ProjectID))
			}
		}
	}

	jobUUID := uuid.New().String()
	clusterUUID := uuid.New().String()

	// init cluster record + application credential (token is NOT stored); mutates req (normalize api access, etc.)
	if err := a.appService.Cluster().InitCreateCluster(ctx, authToken, &req, clusterUUID); err != nil {
		if errors.Is(err, service.ErrClusterNameAlreadyExists) {
			errBag := utils.ErrorBag{
				Code:  utils.ConflictErrCode,
				Cause: err,
			}
			return c.Status(fiber.StatusConflict).JSON(
				response.NewErrorResponseWithDetails(errBag, utils.ClusterNameConflictMsg, "", "", req.ProjectID))
		}
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToCreateClusterMsg, clusterUUID, "", req.ProjectID)
	}

	payload, marshalErr := json.Marshal(&request.CreateClusterJobPayload{Request: req, ClusterUUID: clusterUUID})
	if marshalErr != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(
			response.NewErrorResponseWithDetails(marshalErr, utils.FailedToCreateClusterMsg, clusterUUID, "", req.ProjectID))
	}

	job := &model.Job{
		JobUUID:        jobUUID,
		JobType:        constants.CreateClusterJobType,
		Status:         "QUEUED",
		IdempotencyKey: idemKey,
		ClusterUUID:    clusterUUID,
		ProjectUUID:    req.ProjectID,
		Payload:        payload,
		Attempts:       0,
		MaxAttempts:    10,
		NextRunAt:      func() *time.Time { t := time.Now(); return &t }(),
	}

	if err := a.appService.Repository().Jobs().CreateJob(ctx, job); err != nil {
		existing, getErr := a.appService.Repository().Jobs().GetJobByIdempotencyKey(ctx, idemKey)
		if getErr != nil {
			return c.Status(fiber.StatusUnprocessableEntity).JSON(
				response.NewErrorResponseWithDetails(err, utils.FailedToCreateClusterMsg, "", "", req.ProjectID))
		}
		if !ownCreateJob(existing, req.ProjectID) {
			return c.Status(fiber.StatusUnprocessableEntity).JSON(
				response.NewErrorResponseWithDetails(errIdempotencyKeyInUse, utils.FailedToCreateClusterMsg, "", "", req.ProjectID))
		}
		existingCluster, clusterErr := a.appService.Repository().Cluster().GetClusterByUUID(ctx, existing.ClusterUUID)
		// Same idempotency key but old cluster is gone/failed: retire old job row and insert this new job (do not republish stale job UUID).
		if clusterErr != nil || existingCluster == nil ||
			existingCluster.ClusterStatus == service.DeletedClusterStatus ||
			existingCluster.ClusterStatus == service.DeletingClusterStatus ||
			existingCluster.ClusterStatus == service.ErrorClusterStatus {
			if retireErr := a.appService.Repository().Jobs().RetireIdempotencyKey(ctx, existing.JobUUID); retireErr != nil {
				return c.Status(fiber.StatusUnprocessableEntity).JSON(
					response.NewErrorResponseWithDetails(fmt.Errorf("could not retire stale job for idempotency key: %w", retireErr), utils.FailedToCreateClusterMsg, "", "", req.ProjectID))
			}
			if recreateErr := a.appService.Repository().Jobs().CreateJob(ctx, job); recreateErr != nil {
				return c.Status(fiber.StatusUnprocessableEntity).JSON(
					response.NewErrorResponseWithDetails(recreateErr, utils.FailedToCreateClusterMsg, "", "", req.ProjectID))
			}
		} else {
			// True in-flight duplicate: same logical create, reuse job + cluster
			clusterUUID = existing.ClusterUUID
			jobUUID = existing.JobUUID
			if err := a.appService.Cluster().InitCreateCluster(ctx, authToken, &req, clusterUUID); err != nil {
				return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToCreateClusterMsg, clusterUUID, "", req.ProjectID)
			}
		}
	}

	// The worker only consumes from RabbitMQ; a job that is not published would stay QUEUED forever.
	rmqCfg := config.GlobalConfig.GetRabbitMQConfig()
	if rmqCfg.URL == "" || rmqCfg.QueueName == "" {
		return c.Status(fiber.StatusServiceUnavailable).JSON(
			response.NewErrorResponseWithDetails(fmt.Errorf("RABBITMQ_URL and RABBITMQ_QUEUE must be set"), utils.FailedToCreateClusterMsg, clusterUUID, "", req.ProjectID))
	}
	if pubErr := queue.NewRabbitMQ(rmqCfg.URL, rmqCfg.QueueName).PublishJSON(ctx, &request.JobMessage{JobUUID: jobUUID}); pubErr != nil {
		return c.Status(fiber.StatusServiceUnavailable).JSON(
			response.NewErrorResponseWithDetails(pubErr, utils.FailedToCreateClusterMsg, clusterUUID, "", req.ProjectID))
	}

	resp := &resource.CreateClusterResponse{
		ClusterUUID:    clusterUUID,
		ClusterName:    req.ClusterName,
		ClusterStatus:  "CREATING",
		JobUUID:        jobUUID,
		IdempotencyKey: idemKey,
		// Read back from the cluster's row; see storedKubeconfigPublicKey.
		KubeconfigPublicKey: a.storedKubeconfigPublicKey(ctx, clusterUUID),
	}

	return c.JSON(response.NewSuccessResponse(resp))
}

// storedKubeconfigPublicKey returns the age public key the cluster's kubeconfig will be encrypted to, as
// it is stored on the cluster's row. The create answer reports what was stored rather than what was
// sent, so a caller that asked for an encrypted kubeconfig can tell whether it got one. Without this, a
// build that does not know the field, or anything between the caller and this API that drops it, creates
// a cluster whose kubeconfig VKE can read, and nobody notices until the first download.
//
// Empty when the cluster has no key or the row cannot be read: an answer never claims a key it has not
// seen stored.
func (a *appHandler) storedKubeconfigPublicKey(ctx context.Context, clusterUUID string) string {
	cluster, err := a.appService.Repository().Cluster().GetClusterByUUID(ctx, clusterUUID)
	if err != nil || cluster == nil {
		return ""
	}
	return cluster.KubeconfigPublicKey
}

// ownCreateJob reports whether job is a create job of the project the caller was authorized for. The
// idempotency key is unique across all projects, so a key match alone says nothing about ownership.
func ownCreateJob(job *model.Job, projectID string) bool {
	return job.JobType == constants.CreateClusterJobType && job.ProjectUUID != "" && job.ProjectUUID == projectID
}

func (a *appHandler) GetCluster(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	details := c.Query("details")

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}

	if strings.ToLower(details) == "true" {
		resp, err := a.appService.Cluster().GetClusterDetails(ctx, authToken, clusterID)
		if err != nil {
			return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetClusterDetailsMsg, clusterID, "", "")
		}

		return c.JSON(response.NewSuccessResponse(resp))
	}

	resp, err := a.appService.Cluster().GetCluster(ctx, authToken, clusterID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetClusterMsg, clusterID, "", "")
	}

	clusterModel := &model.Cluster{
		ClusterUUID:                resp.ClusterID,
		ClusterName:                resp.ClusterName,
		ClusterProjectUUID:         resp.ProjectID,
		ClusterVersion:             resp.KubernetesVersion,
		ClusterAPIAccess:           resp.ClusterAPIAccess,
		ClusterStatus:              resp.ClusterStatus,
		ClusterSharedSecurityGroup: resp.ClusterSharedSecurityGroup,
	}

	return c.JSON(response.NewSuccessResponse(clusterModel))
}

func (a *appHandler) GetClustersByProjectId(c *fiber.Ctx) error {
	projectID := c.Params("project_id")

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, "", "", projectID))
	}

	resp, err := a.appService.Cluster().GetClustersByProjectId(ctx, authToken, projectID)
	if err != nil {
		return failure(c, err, fiber.StatusNotFound, utils.FailedToGetClusterListMsg, "", "", projectID)
	}

	return c.JSON(response.NewSuccessResponse(resp))
}

func (a *appHandler) DestroyCluster(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	ctx := context.Background()
	authToken := getAuthTokenFromHeaders(c)
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}

	clusterView, authErr := a.appService.Cluster().GetCluster(ctx, authToken, clusterID)
	if authErr != nil || clusterView.ProjectID == "" {
		if authErr == nil {
			authErr = fiber.ErrUnauthorized
		}
		return failure(c, authErr, fiber.StatusUnauthorized, utils.UnauthorizedMsg, clusterID, "", clusterView.ProjectID)
	}
	projectUUID := clusterView.ProjectID
	// The DB lookup may be case-insensitive; key, job row and payload must use the stored ID.
	if clusterView.ClusterID != "" {
		clusterID = clusterView.ClusterID
	}

	// Scoped to the cluster so a client-supplied key cannot collide with another cluster's job.
	idemKey := "delete_cluster:" + clusterID
	if clientKey := strings.TrimSpace(c.Get("Idempotency-Key")); clientKey != "" {
		idemKey += ":" + clientKey
	}
	jobUUID := uuid.New().String()

	// The worker never sees the caller's token. It deletes the cluster with a short-lived credential that
	// is minted from this request's token, staged sealed, and expires in Keystone on its own.
	if err := a.appService.Cluster().IssueDeleteCredential(ctx, authToken, clusterID); err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.FailedToDeleteClusterMsg, clusterID, "", projectUUID))
	}
	payload, marshalErr := json.Marshal(&request.DeleteClusterJobPayload{ClusterID: clusterID})
	if marshalErr != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(
			response.NewErrorResponseWithDetails(marshalErr, utils.FailedToDeleteClusterMsg, clusterID, "", ""))
	}

	job := &model.Job{
		JobUUID:        jobUUID,
		JobType:        constants.DeleteClusterJobType,
		Status:         "QUEUED",
		IdempotencyKey: idemKey,
		ClusterUUID:    clusterID,
		ProjectUUID:    projectUUID,
		Payload:        payload,
		Attempts:       0,
		MaxAttempts:    10,
		NextRunAt:      func() *time.Time { t := time.Now(); return &t }(),
	}
	jobUUID, err := enqueueDeleteJob(ctx, a.appService.Repository().Jobs(), job)
	if err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.FailedToDeleteClusterMsg, clusterID, "", ""))
	}
	// The worker only consumes from RabbitMQ; a job that is not published would stay QUEUED forever.
	rmqCfg := config.GlobalConfig.GetRabbitMQConfig()
	if rmqCfg.URL == "" || rmqCfg.QueueName == "" {
		return c.Status(fiber.StatusServiceUnavailable).JSON(
			response.NewErrorResponseWithDetails(fmt.Errorf("RABBITMQ_URL and RABBITMQ_QUEUE must be set"), utils.FailedToDeleteClusterMsg, clusterID, "", ""))
	}
	if pubErr := queue.NewRabbitMQ(rmqCfg.URL, rmqCfg.QueueName).PublishJSON(ctx, &request.JobMessage{JobUUID: jobUUID}); pubErr != nil {
		return c.Status(fiber.StatusServiceUnavailable).JSON(
			response.NewErrorResponseWithDetails(pubErr, utils.FailedToDeleteClusterMsg, clusterID, "", ""))
	}

	// Only once the delete is queued: cut the cluster's own cloud access and drop VKE's staged copies.
	// Best effort: the delete proceeds either way, and the service logs what could not be revoked.
	_ = a.appService.Cluster().RevokeClusterCredentials(ctx, authToken, clusterID)

	resp := &resource.DestroyCluster{
		ClusterID:         clusterID,
		ClusterDeleteDate: time.Now(),
		ClusterStatus:     service.DeletingClusterStatus,
	}
	return c.JSON(response.NewSuccessResponse(resp))
}

// enqueueDeleteJob stores job and returns the job UUID to publish. A delete job of the same cluster under the
// same key is reused (keeping the worker lock) with this request's payload; refreshing it also requeues a
// job that had failed, e.g. because its delete credential expired. Any other job under the key has its key retired.
func enqueueDeleteJob(ctx context.Context, jobs repository.IJobsRepository, job *model.Job) (string, error) {
	const maxCreateAttempts = 2
	var createErr error
	for attempt := 0; attempt < maxCreateAttempts; attempt++ {
		if createErr = jobs.CreateJob(ctx, job); createErr == nil {
			return job.JobUUID, nil
		}
		existing, err := jobs.GetJobByIdempotencyKey(ctx, job.IdempotencyKey)
		if err != nil {
			return "", createErr
		}
		if existing.JobType == job.JobType && existing.ClusterUUID == job.ClusterUUID {
			if err := jobs.RefreshJobPayload(ctx, existing.JobUUID, job.Payload); err != nil {
				return "", fmt.Errorf("refresh delete job payload: %w", err)
			}
			return existing.JobUUID, nil
		}
		if err := jobs.RetireIdempotencyKey(ctx, existing.JobUUID); err != nil {
			return "", fmt.Errorf("retire foreign job for idempotency key: %w", err)
		}
	}
	return "", fmt.Errorf("create delete job: %w", createErr)
}

func (a *appHandler) GetKubeConfig(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(response.NewErrorResponse(ctx, fiber.ErrUnauthorized))
	}

	resp, err := a.appService.Cluster().GetKubeConfig(ctx, authToken, clusterID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetKubeconfigMsg, clusterID, "", "")
	}

	// A kubeconfig is a credential: keep it out of shared and browser caches.
	c.Set("Cache-Control", "no-store")

	if resp.Encryption == service.KubeconfigEncryptionAge {
		// An armored age file for the cluster's kubeconfig public key; only the client can decrypt it,
		// with the matching age identity.
		c.Set("X-Kubeconfig-Encryption", service.KubeconfigEncryptionAge)
		c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.age", resp.ClusterUUID))
		c.Set("Content-Type", "application/octet-stream")
		return c.SendString(resp.KubeConfig)
	}

	decodedKubeConfig, err := base64.StdEncoding.DecodeString(resp.KubeConfig)
	if err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.FailedToDecodeKubeconfigMsg, clusterID, "", ""))
	}

	c.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", resp.ClusterUUID))
	c.Set("Content-Type", "application/x-yaml")

	return c.SendStream(strings.NewReader(string(decodedKubeConfig)), len(decodedKubeConfig))
}

func (a *appHandler) CreateKubeconfig(c *fiber.Ctx) error {
	var req request.CreateKubeconfigRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.BodyParserMsg, "", "", ""))
	}

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, "", "", req.ClusterID))
	}

	resp, err := a.appService.Cluster().CreateKubeConfig(ctx, authToken, req)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetKubeconfigMsg, req.ClusterID, "", "")
	}

	return c.JSON(response.NewSuccessResponse(resp))
}

func (a *appHandler) AddNode(c *fiber.Ctx) error {
	cluster_id := c.Params("cluster_id")
	nodegroup_id := c.Params("nodegroup_id")

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, cluster_id, nodegroup_id, ""))
	}

	resp, err := a.appService.NodeGroups().AddNode(ctx, authToken, cluster_id, nodegroup_id)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToAddNodeMsg, cluster_id, nodegroup_id, "")
	}

	return c.JSON(response.NewSuccessResponse(resp))
}

func (a *appHandler) GetNodes(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	nodeGroupUUID := c.Params("nodegroup_id")

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, nodeGroupUUID, ""))
	}

	// Through the node group service, so the cluster in the URL is the one that is authorized and the node
	// group has to belong to it, as on every other node group route.
	resp, err := a.appService.NodeGroups().GetNodes(ctx, authToken, clusterID, nodeGroupUUID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetInstancesMsg, clusterID, nodeGroupUUID, "")
	}

	return c.JSON(resp)
}

func (a *appHandler) GetNodeGroups(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	nodeGroupID := c.Params("nodegroup_id")

	ctx := context.Background()

	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, nodeGroupID, ""))
	}

	resp, err := a.appService.NodeGroups().GetNodeGroups(ctx, authToken, clusterID, nodeGroupID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetNodeGroupsMsg, clusterID, nodeGroupID, "")
	}

	return c.JSON(resp)
}
func (a *appHandler) GetClusterFlavor(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}
	resp, err := a.appService.Compute().GetClusterFlavor(ctx, authToken, clusterID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetClusterFlavorMsg, clusterID, "", "")
	}
	return c.JSON(resp)
}
func (a *appHandler) UpdateNodeGroups(c *fiber.Ctx) error {
	nodeGroupID := c.Params("nodegroup_id")
	clusterID := c.Params("cluster_id")
	var req request.UpdateNodeGroupRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(response.NewBodyParserErrorResponse())
	}
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, nodeGroupID, ""))
	}
	resp, err := a.appService.NodeGroups().UpdateNodeGroups(ctx, authToken, clusterID, nodeGroupID, req)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToUpdateNodeGroupMsg, clusterID, nodeGroupID, "")
	}
	return c.JSON(resp)
}
func (a *appHandler) DeleteNode(c *fiber.Ctx) error {
	nodeGroupID := c.Params("nodegroup_id")
	clusterID := c.Params("cluster_id")
	id := c.Params("id")
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, nodeGroupID, id))
	}
	resp, err := a.appService.NodeGroups().DeleteNode(ctx, authToken, clusterID, nodeGroupID, id)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToDeleteNodeMsg, clusterID, nodeGroupID, "")
	}
	return c.JSON(resp)
}
func (a *appHandler) CreateNodeGroup(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	var req request.CreateNodeGroupRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.BodyParserMsg, clusterID, "", ""))
	}
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}
	resp, err := a.appService.NodeGroups().CreateNodeGroup(ctx, authToken, clusterID, req)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToCreateNodeGroupMsg, clusterID, "", "")
	}
	return c.JSON(resp)
}

func (a *appHandler) DeleteNodeGroup(c *fiber.Ctx) error {
	nodeGroupID := c.Params("nodegroup_id")
	clusterID := c.Params("cluster_id")
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, nodeGroupID, ""))
	}
	err := a.appService.NodeGroups().DeleteNodeGroup(ctx, authToken, clusterID, nodeGroupID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToDeleteNodeGroupMsg, clusterID, nodeGroupID, "")
	}
	return c.JSON(err)
}

func (a *appHandler) UpdateKubeconfig(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	var req request.UpdateKubeconfigRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.BodyParserMsg, clusterID, "", ""))
	}
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}
	resp, err := a.appService.Cluster().UpdateKubeConfig(ctx, authToken, clusterID, req)
	if err != nil {
		// The pusher (vke-cluster-agent after a certificate renewal) has to learn that nothing was
		// stored; a 200 here would leave the cluster without a downloadable kubeconfig unnoticed.
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToUpdateKubeconfigMsg, clusterID, "", "")
	}
	return c.JSON(response.NewSuccessResponse(resp))
}

func (a *appHandler) UpdateCluster(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	var req request.UpdateClusterRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(
			response.NewErrorResponseWithDetails(err, utils.BodyParserMsg, clusterID, "", ""))
	}
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}
	resp, err := a.appService.Cluster().UpdateCluster(ctx, authToken, clusterID, req)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToUpdateClusterMsg, clusterID, "", "")
	}
	return c.JSON(response.NewSuccessResponse(resp))
}

func (a *appHandler) GetClusterErrors(c *fiber.Ctx) error {
	clusterID := c.Params("cluster_id")
	ctx := context.Background()
	authToken := c.Get("X-Auth-Token")
	if authToken == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, clusterID, "", ""))
	}
	resp, err := a.appService.Cluster().GetClusterErrors(ctx, authToken, clusterID)
	if err != nil {
		return failure(c, err, fiber.StatusUnprocessableEntity, utils.FailedToGetClusterErrorsMsg, clusterID, "", "")
	}
	return c.JSON(response.NewSuccessResponse(resp))
}

// NodeBootstrap is called by vke-agent on a node that is starting. It is authenticated by the single-use
// token from the node's user data, not by a Keystone token: the node has no other credential yet. The
// request names no cluster. The token is the node's whole claim, and VKE knows which cluster it was
// issued for; nothing about the cluster is said back unless the token is good.
func (a *appHandler) NodeBootstrap(c *fiber.Ctx) error {
	ctx := context.Background()

	// The response carries the cluster's join token and, for the first master, an application credential.
	c.Set("Cache-Control", "no-store")

	token := strings.TrimSpace(c.Get("X-Bootstrap-Token"))
	if token == "" {
		return c.Status(fiber.StatusUnauthorized).JSON(
			response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, "", "", ""))
	}

	resp, err := a.appService.Cluster().RedeemNodeBootstrapToken(ctx, token)
	if err != nil {
		if errors.Is(err, service.ErrNodeBootstrapRejected) {
			// Unknown, expired and already-used tokens are not told apart.
			return c.Status(fiber.StatusUnauthorized).JSON(
				response.NewErrorResponseWithDetails(fiber.ErrUnauthorized, utils.UnauthorizedMsg, "", "", ""))
		}
		// The token was not consumed; the node may try again.
		return c.Status(fiber.StatusInternalServerError).JSON(
			response.NewErrorResponseWithDetails(err, utils.FailedToBootstrapNodeMsg, "", "", ""))
	}
	return c.JSON(response.NewSuccessResponse(resp))
}
