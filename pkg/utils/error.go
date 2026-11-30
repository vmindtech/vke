package utils

const (
	NotFoundErrCode     = "404"
	ValidationErrCode   = "509"
	UnexpectedErrCode   = "500"
	UnauthorizedErrCode = "401"
	ForbiddenErrCode    = "403"
	BodyParserErrCode   = "400"
	ConflictErrCode     = "409"

	NotFoundMsg           = "Not found!"
	UnexpectedMsg         = "An unexpected error has occurred."
	ValidationMsg         = "The given data was invalid."
	UnauthorizedMsg       = "Authentication failed."
	ForbiddenMsg          = "The token is not authorized for this project."
	// ClusterCredentialRequiredMsg answers a project member whose token is not the cluster's own credential.
	ClusterCredentialRequiredMsg = "Only the cluster's own credential may do this."
	BodyParserMsg         = "The given values could not be parsed."
	ClusterNameConflictMsg = "A cluster with this name already exists in the project."

	// App Errors
	FailedToGetAppMsg            = "failed to get app information."
	FailedToGetClusterDetailsMsg = "failed to get cluster details."
	FailedToGetClusterMsg        = "failed to get cluster information."
	FailedToUpdateClusterMsg     = "failed to update cluster information."
	FailedToGetClusterListMsg    = "failed to get cluster list."
	FailedToCreateClusterMsg     = "failed to create cluster."
	FailedToDeleteClusterMsg     = "failed to delete cluster."
	FailedToGetKubeconfigMsg     = "failed to get kubeconfig."
	FailedToDecodeKubeconfigMsg  = "failed to decode kubeconfig."
	FailedToUpdateKubeconfigMsg  = "failed to update kubeconfig."
	FailedToAddNodeMsg           = "failed to add node."
	FailedToGetInstancesMsg      = "failed to get instances."
	FailedToGetNodeGroupsMsg     = "failed to get node groups."
	FailedToGetClusterFlavorMsg  = "failed to get cluster flavor."
	FailedToDeleteNodeGroupMsg   = "failed to delete node group."
	FailedToCreateNodeGroupMsg   = "failed to create node group."
	FailedToUpdateNodeGroupMsg   = "failed to update node group."
	FailedToDeleteNodeMsg        = "failed to delete node."
	FailedToGetClusterErrorsMsg  = "failed to get cluster errors."
	FailedToBootstrapNodeMsg     = "failed to bootstrap node."
)

type ErrorBag struct {
	Message string `json:"message"`
	Code    string `json:"code"`
	Cause   error  `json:"cause"`
}

func (e ErrorBag) Error() string {
	return e.Cause.Error()
}

func (e ErrorBag) GetCode() string {
	return e.Code
}
