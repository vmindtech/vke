package constants

import (
	"fmt"
	"strings"
)

// Cluster Error Messages
const (
	// Authentication Errors
	ErrAuthTokenCheckFailed = "Authentication token validation failed"
	ErrAuthTokenInvalid     = "Invalid authentication token provided"
	ErrAuthTokenExpired     = "Authentication token has expired"
	ErrAuthTokenMissing     = "Authentication token is missing"
	ErrAuthTokenRejected    = "auth token rejected for project"
	// Reasons a token is rejected; each is reported together with ErrAuthTokenRejected.
	ErrAuthTokenNotAccepted          = "auth token is not accepted by the identity service"
	ErrAuthTokenProjectMismatch      = "auth token is not scoped to the project"
	ErrAuthTokenNotProjectMember     = "auth token user is not a member of the project"
	ErrAuthTokenNotClusterCredential = "auth token was not issued from the cluster's own credential"
	ErrApplicationCredentialRejected = "application credential rejected"

	// Cluster Creation Errors
	ErrClusterCreateFailed   = "Cluster creation process failed"
	ErrClusterNameInvalid    = "Invalid cluster name provided"
	ErrClusterVersionInvalid = "Invalid Kubernetes version specified"
	ErrClusterProjectInvalid = "Invalid project ID provided"
	ErrClusterSubnetInvalid  = "Invalid subnet configuration"
	ErrClusterKeypairInvalid = "Invalid node keypair name"
	ErrClusterGetFailed      = "Failed to get cluster"
	ErrClusterDeleteFailed   = "Cluster deletion failed permanently"

	// Cluster Resource Errors
	ErrLoadBalancerCreateFailed          = "Failed to create load balancer for cluster"
	ErrLoadBalancerDeleteFailed          = "Failed to delete load balancer components"
	ErrDNSRecordCreateFailed             = "Failed to create DNS record for cluster"
	ErrDNSRecordDeleteFailed             = "Failed to delete DNS record"
	ErrFloatingIPCreateFailed            = "Failed to create floating IP for cluster"
	ErrFloatingIPDeleteFailed            = "Failed to delete floating IP"
	ErrSecurityGroupCreateFailed         = "Failed to create security groups"
	ErrSecurityGroupDeleteFailed         = "Failed to delete security groups"
	ErrApplicationCredentialCreateFailed = "Failed to create application credential"
	ErrApplicationCredentialDeleteFailed = "Failed to delete application credentials"

	// Node Group Errors
	ErrNodeGroupCreateFailed  = "Failed to create node groups"
	ErrNodeGroupDeleteFailed  = "Failed to delete node groups"
	ErrNodeGroupUpdateFailed  = "Failed to update node groups"
	ErrNodeGroupScalingFailed = "Failed to scale node groups"
	ErrNodeGroupNotFound      = "node group not found in cluster"
	ErrNodeNotFound           = "node not found in node group"

	// Compute Errors
	ErrComputeCreateFailed            = "Failed to create compute instance"
	ErrComputeDeleteFailed            = "Failed to delete compute instance"
	ErrComputeQuotaExceeded           = "Compute quota exceeded"
	ErrComputeServerGroupCreateFailed = "Failed to create server group"
	ErrComputeServerGroupDeleteFailed = "Failed to delete server group"

	// Network Errors
	ErrNetworkCreateFailed = "Failed to create network components"
	ErrNetworkDeleteFailed = "Failed to delete network components"
	ErrSubnetCreateFailed  = "Failed to create subnet"
	ErrSubnetDeleteFailed  = "Failed to delete subnet"

	// Database Errors
	ErrDatabaseConnectionFailed  = "Database connection failed"
	ErrDatabaseQueryFailed       = "Database query execution failed"
	ErrDatabaseTransactionFailed = "Database transaction failed"
	ErrResourceCreateFailed      = "Failed to create resource record"
	ErrResourceDeleteFailed      = "Failed to delete resource record"
	ErrAuditLogCreateFailed      = "Failed to create audit log entry"

	// Kubernetes Errors
	ErrKubeconfigCreateFailed = "Failed to create kubeconfig"
	ErrKubeconfigUpdateFailed = "Failed to update kubeconfig"
	ErrKubeconfigDeleteFailed = "Failed to delete kubeconfig"
	ErrKubeconfigInvalid      = "Invalid kubeconfig format"

	// Cloudflare Errors
	ErrCloudflareRecordCreateFailed = "Failed to create Cloudflare DNS record"
	ErrCloudflareRecordDeleteFailed = "Failed to delete Cloudflare DNS record"
	ErrCloudflareTokenInvalid       = "Invalid Cloudflare authentication token"

	// OpenStack API Errors
	ErrOpenStackAPIConnectionFailed = "Failed to connect to OpenStack API"
	ErrOpenStackAPIRequestFailed    = "OpenStack API request failed"
	ErrOpenStackAPIResponseInvalid  = "Invalid response from OpenStack API"

	// General System Errors
	ErrSystemResourceExhausted = "System resources exhausted"
	ErrSystemTimeout           = "Operation timed out"
	ErrSystemUnavailable       = "System temporarily unavailable"
	ErrSystemMaintenance       = "System under maintenance"

	// Validation Errors
	ErrValidationFailed   = "Input validation failed"
	ErrValidationRequired = "Required field missing"
	ErrValidationFormat   = "Invalid data format"
	ErrValidationRange    = "Value out of acceptable range"

	// Unknown Errors
	ErrUnknown = "An unknown error occurred"

	// ErrKubeconfigTimeout is returned when the agent never pushed kubeconfig within the max wait window.
	// CLUSTER_CREATE jobs must not retry on this (likely network/agent unreachable); retrying only spams logs.
	ErrKubeconfigTimeout = "kubeconfig not received within max wait"
	// ErrStaleCreateClusterJob is returned when a CLUSTER_CREATE job targets a cluster that is already deleted or deleting
	// (e.g. stale RabbitMQ message). Worker should ack without retry, not treat as success.
	ErrStaleCreateClusterJob = "create job obsolete: cluster deleted or deleting"

	// ErrClusterNameAlreadyExists is returned when a non-deleted cluster in the same project has the requested name.
	ErrClusterNameAlreadyExists = "cluster name already exists"
	// ErrDestroyClusterPermanent is a non-retryable CLUSTER_DELETE failure (missing credentials, bad config).
	ErrDestroyClusterPermanent = "cluster deletion cannot be retried"
	// ErrProvisionCredentialUnavailable is a non-retryable CLUSTER_CREATE failure (provision credential expired, revoked or scrubbed).
	ErrProvisionCredentialUnavailable = "cluster provision credential is no longer available"
)

// Error Categories for better organization
const (
	ErrorCategoryAuth       = "authentication"
	ErrorCategoryCluster    = "cluster_operation"
	ErrorCategoryResource   = "resource_management"
	ErrorCategoryNetwork    = "network"
	ErrorCategoryDatabase   = "database"
	ErrorCategoryKubernetes = "kubernetes"
	ErrorCategoryCloudflare = "cloudflare"
	ErrorCategoryOpenStack  = "openstack"
	ErrorCategorySystem     = "system"
	ErrorCategoryValidation = "validation"
	ErrorCategoryUnknown    = "unknown"
)

func GetErrorMessage(baseMessage, operation, clusterUUID string) string {
	if clusterUUID == "" {
		clusterUUID = "unknown"
	}

	if operation == "" {
		return baseMessage
	}

	return baseMessage + " during " + operation + " for cluster: " + clusterUUID
}

func GetDetailedErrorMessage(baseMessage, operation, clusterUUID, details string) string {
	msg := GetErrorMessage(baseMessage, operation, clusterUUID)

	if details != "" {
		msg += " - Details: " + details
	}

	return msg
}

func GetSafeErrorMessage(baseMessage, operation, clusterUUID string, err error) string {
	msg := GetErrorMessage(baseMessage, operation, clusterUUID)

	if err != nil {
		// Sadece error type'ını al, tam mesajı alma
		errorType := "unknown_error"
		if err != nil {
			errorType = fmt.Sprintf("%T", err)
		}
		msg += " - Error Type: " + errorType
	}

	return msg
}

func GetFilteredErrorMessage(baseMessage, operation, clusterUUID string, err error) string {
	msg := GetErrorMessage(baseMessage, operation, clusterUUID)

	if err != nil {
		errMsg := err.Error()
		if len(errMsg) > 100 {
			errMsg = errMsg[:100] + "..."
		}

		errMsg = filterSensitiveInfo(errMsg)

		msg += " - Details: " + errMsg
	}

	return msg
}

func filterSensitiveInfo(msg string) string {
	sensitivePatterns := []string{
		"password",
		"token",
		"key",
		"secret",
		"credential",
		"auth",
	}

	for _, pattern := range sensitivePatterns {
		msg = strings.ReplaceAll(msg, pattern, "[REDACTED]")
	}

	return msg
}
