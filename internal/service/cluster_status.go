package service

import (
	"errors"
	"fmt"
	"strings"
)

// ErrClusterNotUpdatable means the cluster is being deleted, or is deleted, and takes no more updates.
var ErrClusterNotUpdatable = errors.New("cluster can no longer be updated")

// ErrClusterStatusNotAllowed means an update request asked for a status a client cannot set.
var ErrClusterStatusNotAllowed = errors.New("cluster status is not allowed")

// checkClientClusterStatusChange validates the cluster_status of an update request against the status
// the cluster has now.
//
// The status column drives the create and delete flows and decides what the API allows: nodes can be
// added only to an Active cluster, and a Deleted cluster disappears from its project's list while its
// servers keep running. It therefore cannot take whatever string a client sends:
//
//   - a cluster that is being deleted, or is deleted, cannot be updated at all;
//   - Deleting and Deleted cannot be requested, a cluster reaches them only through
//     DELETE /cluster/:cluster_id;
//   - any other value has to be one of the statuses VKE itself uses.
//
// An empty requested status leaves the stored one as it is.
func checkClientClusterStatusChange(current, requested string) error {
	if current == DeletingClusterStatus || current == DeletedClusterStatus {
		return fmt.Errorf("%w: it is %s", ErrClusterNotUpdatable, strings.ToLower(current))
	}
	switch requested {
	case "", ActiveClusterStatus, CreatingClusterStatus, UpdatingClusterStatus, ErrorClusterStatus:
		return nil
	case DeletingClusterStatus, DeletedClusterStatus:
		return fmt.Errorf("%w: %q is reached only by deleting the cluster", ErrClusterStatusNotAllowed, requested)
	default:
		// The value is the client's: keep what ends up in the log short.
		const maxEchoed = 32
		if len(requested) > maxEchoed {
			requested = strings.ToValidUTF8(requested[:maxEchoed], "") + "..."
		}
		return fmt.Errorf("%w: %q", ErrClusterStatusNotAllowed, requested)
	}
}
