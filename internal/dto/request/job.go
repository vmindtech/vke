package request

type JobMessage struct {
	JobUUID string `json:"job_uuid"`
}

type CreateClusterJobPayload struct {
	Request   CreateClusterRequest `json:"request"`
	ClusterUUID string             `json:"cluster_uuid"`
}

type DeleteClusterJobPayload struct {
	// AuthToken and AuthTokenEnc exist only in jobs enqueued by older builds. New jobs carry no token:
	// the worker uses the delete credential staged in cluster_secrets when the delete was requested.
	AuthToken    string `json:"auth_token,omitempty"`
	AuthTokenEnc string `json:"auth_token_enc,omitempty"`
	ClusterID    string `json:"cluster_id"`
}

