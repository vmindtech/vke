package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/dto/request"
	"github.com/vmindtech/vke/internal/dto/resource"
	"github.com/vmindtech/vke/internal/model"
	"github.com/vmindtech/vke/internal/repository"
	"github.com/vmindtech/vke/pkg/constants"
	"gorm.io/datatypes"
)

// ErrNodeGroupNotFound is returned when the node group is missing or belongs to another cluster. The two
// cases are deliberately indistinguishable so the endpoint cannot be used to probe other clusters.
var ErrNodeGroupNotFound = errors.New(constants.ErrNodeGroupNotFound)

// ensureNodeGroupInCluster must run after the caller was authorized for the cluster's project: the token
// proves access to clusterUUID only, not to whatever node group ID the request names.
func ensureNodeGroupInCluster(ng *model.NodeGroups, clusterUUID string) error {
	if ng == nil || ng.NodeGroupUUID == "" || ng.ClusterUUID != clusterUUID {
		return ErrNodeGroupNotFound
	}
	return nil
}

// ErrNodeNotFound is returned when the instance is not a member of the node group, whether it does not exist
// or lives elsewhere in the project. Like ErrNodeGroupNotFound, the cases are indistinguishable on purpose.
var ErrNodeNotFound = errors.New(constants.ErrNodeNotFound)

// nodeGroupMember returns the server group's own spelling of instanceID when it is one of its members.
// The token proves membership of the project, and a project holds more than this node group: the other
// groups of the cluster (masters included), other clusters, and servers VKE never created.
func nodeGroupMember(members []string, instanceID string) (string, bool) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return "", false
	}
	for _, member := range members {
		if strings.EqualFold(member, instanceID) {
			return member, true
		}
	}
	return "", false
}

func labelsTaintsFromNodeGroupModel(ng model.NodeGroups) (labels []string, taints []string) {
	if len(ng.NodeGroupLabels) > 0 {
		_ = json.Unmarshal(ng.NodeGroupLabels, &labels)
	}
	if len(ng.NodeGroupTaints) > 0 {
		_ = json.Unmarshal(ng.NodeGroupTaints, &taints)
	}
	return labels, taints
}

type INodeGroupsService interface {
	GetNodeGroups(ctx context.Context, authToken, clusterID, nodeGroupID string) ([]resource.NodeGroup, error)
	GetNodeGroupsByClusterUUID(ctx context.Context, clusterUUID string) ([]resource.NodeGroup, error)
	// GetNodes lists the instances of a node group after authorizing the caller for clusterID and checking
	// that the node group belongs to that cluster.
	GetNodes(ctx context.Context, authToken, clusterID, nodeGroupID string) ([]resource.Servers, error)
	UpdateNodeGroups(ctx context.Context, authToken, clusterID, nodeGroupID string, req request.UpdateNodeGroupRequest) (resource.UpdateNodeGroupResponse, error)
	AddNode(ctx context.Context, authToken string, clusterUUID, nodeGroupUUID string) (resource.AddNodeResponse, error)
	DeleteNode(ctx context.Context, authToken, clusterID, nodeGroupID, id string) (resource.DeleteNodeResponse, error)
	CreateNodeGroup(ctx context.Context, authToken, clusterID string, req request.CreateNodeGroupRequest) (resource.CreateNodeGroupResponse, error)
	DeleteNodeGroup(ctx context.Context, authToken, clusterID, nodeGroupID string) error
}

type nodeGroupsService struct {
	repository      repository.IRepository
	logger          *logrus.Logger
	identityService IIdentityService
	computeService  IComputeService
	networkService  INetworkService
}

func NewNodeGroupsService(logger *logrus.Logger, repository repository.IRepository, i IIdentityService, c IComputeService, n INetworkService) INodeGroupsService {
	return &nodeGroupsService{
		repository:      repository,
		logger:          logger,
		identityService: i,
		computeService:  c,
		networkService:  n,
	}
}

func (nodg *nodeGroupsService) GetNodeGroups(ctx context.Context, authToken, clusterID, nodeGroupID string) ([]resource.NodeGroup, error) {
	token := strings.Clone(authToken)
	clusterProjectUUID, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).WithError(err).Error("failed to get cluster by uuid")
		return nil, err
	}
	err = nodg.identityService.CheckAuthToken(ctx, token, clusterProjectUUID.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to check auth token")
		return nil, err
	}

	if nodeGroupID != "" {
		nodeGroup, err := nodg.repository.NodeGroups().GetNodeGroupByUUID(ctx, nodeGroupID)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"nodeGroupID": nodeGroupID,
			}).WithError(err).Error("failed to get node group by uuid")
			return nil, err
		}
		if err := ensureNodeGroupInCluster(nodeGroup, clusterProjectUUID.ClusterUUID); err != nil {
			return nil, err
		}
		count, err := nodg.computeService.GetCountOfServerFromServerGroup(ctx, token, nodeGroup.NodeGroupUUID, clusterProjectUUID.ClusterProjectUUID)
		if err != nil {
			nodg.logger.WithError(err).Error("failed to check current node size")
			return nil, err
		}

		lab, tnt := labelsTaintsFromNodeGroupModel(*nodeGroup)
		var resp []resource.NodeGroup
		resp = append(resp, resource.NodeGroup{
			ClusterUUID:      nodeGroup.ClusterUUID,
			NodeGroupUUID:    nodeGroup.NodeGroupUUID,
			NodeGroupName:    nodeGroup.NodeGroupName,
			NodeGroupMinSize: nodeGroup.NodeGroupMinSize,
			NodeGroupMaxSize: nodeGroup.NodeGroupMaxSize,
			NodeDiskSize:     nodeGroup.NodeDiskSize,
			NodeFlavorUUID:   nodeGroup.NodeFlavorUUID,
			NodeGroupsType:   nodeGroup.NodeGroupsType,
			CurrentNodes:     count,
			NodeGroupsStatus: nodeGroup.NodeGroupsStatus,
			NodeGroupLabels:  lab,
			NodeGroupTaints:  tnt,
		})
		return resp, nil
	} else {
		nodeGroups, err := nodg.repository.NodeGroups().GetNodeGroupsByClusterUUID(ctx, clusterID, "", constants.ActiveNodeGroupStatus)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"clusterID": clusterID,
			}).WithError(err).Error("failed to get node groups by cluster uuid")
			return nil, err
		}
		var resp []resource.NodeGroup
		for _, nodeGroup := range nodeGroups {
			count, err := nodg.computeService.GetCountOfServerFromServerGroup(ctx, token, nodeGroup.NodeGroupUUID, clusterProjectUUID.ClusterProjectUUID)
			if err != nil {
				nodg.logger.WithError(err).Error("failed to check current node size")
				return nil, err
			}

			lab, tnt := labelsTaintsFromNodeGroupModel(nodeGroup)
			resp = append(resp, resource.NodeGroup{
				ClusterUUID:      nodeGroup.ClusterUUID,
				NodeGroupUUID:    nodeGroup.NodeGroupUUID,
				NodeGroupName:    nodeGroup.NodeGroupName,
				NodeGroupMinSize: nodeGroup.NodeGroupMinSize,
				NodeGroupMaxSize: nodeGroup.NodeGroupMaxSize,
				NodeDiskSize:     nodeGroup.NodeDiskSize,
				NodeFlavorUUID:   nodeGroup.NodeFlavorUUID,
				NodeGroupsType:   nodeGroup.NodeGroupsType,
				CurrentNodes:     count,
				NodeGroupsStatus: nodeGroup.NodeGroupsStatus,
				NodeGroupLabels:  lab,
				NodeGroupTaints:  tnt,
			})
		}
		return resp, nil
	}
}

func (nodg *nodeGroupsService) GetNodeGroupsByClusterUUID(ctx context.Context, clusterUUID string) ([]resource.NodeGroup, error) {
	nodeGroups, err := nodg.repository.NodeGroups().GetNodeGroupsByClusterUUID(ctx, clusterUUID, "", constants.ActiveNodeGroupStatus)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterUUID": clusterUUID,
		}).WithError(err).Error("failed to get node groups by cluster uuid")
		return nil, err
	}

	var resp []resource.NodeGroup

	for _, nodeGroup := range nodeGroups {
		lab, tnt := labelsTaintsFromNodeGroupModel(nodeGroup)
		resp = append(resp, resource.NodeGroup{
			ClusterUUID:      nodeGroup.ClusterUUID,
			NodeGroupUUID:    nodeGroup.NodeGroupUUID,
			NodeGroupName:    nodeGroup.NodeGroupName,
			NodeGroupMinSize: nodeGroup.NodeGroupMinSize,
			NodeGroupMaxSize: nodeGroup.NodeGroupMaxSize,
			NodeDiskSize:     nodeGroup.NodeDiskSize,
			NodeFlavorUUID:   nodeGroup.NodeFlavorUUID,
			NodeGroupsType:   nodeGroup.NodeGroupsType,
			CurrentNodes:     0, //ToDo: Keep current node count in db
			NodeGroupsStatus: nodeGroup.NodeGroupsStatus,
			NodeGroupLabels:  lab,
			NodeGroupTaints:  tnt,
		})

	}

	return resp, nil
}

func (nodg *nodeGroupsService) GetNodes(ctx context.Context, authToken, clusterID, nodeGroupID string) ([]resource.Servers, error) {
	token := strings.Clone(authToken)

	cluster, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).WithError(err).Error("failed to get cluster by uuid")
		return nil, err
	}
	if cluster == nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).Error("failed to get cluster")
		return nil, fmt.Errorf("failed to get cluster")
	}

	err = nodg.identityService.CheckAuthToken(ctx, token, cluster.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to check auth token")
		return nil, err
	}

	nodeGroup, err := nodg.repository.NodeGroups().GetNodeGroupByUUID(ctx, nodeGroupID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupID": nodeGroupID,
		}).WithError(err).Error("failed to get node group by uuid")
		return nil, err
	}
	if err := ensureNodeGroupInCluster(nodeGroup, cluster.ClusterUUID); err != nil {
		return nil, err
	}

	return nodg.computeService.GetInstances(ctx, token, nodeGroup.NodeGroupUUID)
}

func (nodg *nodeGroupsService) AddNode(ctx context.Context, authToken string, clusterUUID, nodeGroupUUD string) (resource.AddNodeResponse, error) {
	token := strings.Clone(authToken)
	if token == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterUUID,
		}).Error("failed to get cluster")
		return resource.AddNodeResponse{}, fmt.Errorf("failed to get cluster")
	}

	cluster, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get cluster")
		return resource.AddNodeResponse{}, err
	}

	if cluster == nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterUUID,
		}).Error("failed to get cluster")
		return resource.AddNodeResponse{}, fmt.Errorf("failed to get cluster")
	}

	if cluster.ClusterProjectUUID == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterUUID,
		}).Error("failed to get cluster")
		return resource.AddNodeResponse{}, fmt.Errorf("failed to get cluster")
	}

	err = nodg.identityService.CheckAuthToken(ctx, token, cluster.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to check auth token")
		return resource.AddNodeResponse{}, err
	}
	if cluster.ClusterStatus != constants.ActiveClusterStatus {
		nodg.logger.WithFields(logrus.Fields{
			"clusterUUID": cluster.ClusterUUID,
		}).Error("failed to add node, cluster is not active")
		return resource.AddNodeResponse{}, fmt.Errorf("failed to add node, cluster is not active")
	}
	nodeGroup, err := nodg.repository.NodeGroups().GetNodeGroupByUUID(ctx, nodeGroupUUD)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get node group by uuid")
		return resource.AddNodeResponse{}, err
	}
	if err := ensureNodeGroupInCluster(nodeGroup, cluster.ClusterUUID); err != nil {
		return resource.AddNodeResponse{}, err
	}

	if nodeGroup.NodeGroupsStatus != NodeGroupActiveStatus {
		nodg.logger.Error("failed to get node groups")
		return resource.AddNodeResponse{}, fmt.Errorf("failed to get node groups")
	}

	currentCount, err := nodg.computeService.GetCountOfServerFromServerGroup(ctx, token, nodeGroup.NodeGroupUUID, cluster.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get count of server from server group")
		return resource.AddNodeResponse{}, err
	}

	if currentCount >= nodeGroup.NodeGroupMaxSize {
		nodg.logger.Error("failed to add node, node group max size reached")
		return resource.AddNodeResponse{}, fmt.Errorf("failed to add node, node group max size reached")
	}

	subnetIDs := []string{}
	err = json.Unmarshal(cluster.ClusterSubnets, &subnetIDs)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to unmarshal cluster subnets")
		return resource.AddNodeResponse{}, err
	}

	networkIDResp, err := nodg.networkService.GetNetworkID(ctx, token, subnetIDs[0])
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get networkId")
		return resource.AddNodeResponse{}, err
	}

	randSubnetId := GetRandomStringFromArray(subnetIDs)

	createPortRequest := request.CreateNetworkPortRequest{
		Port: request.Port{
			Name:         fmt.Sprintf("%s-%s", cluster.ClusterName, nodeGroup.NodeGroupName),
			NetworkID:    networkIDResp.Subnet.NetworkID,
			AdminStateUp: true,
			FixedIps: []request.FixedIp{
				{
					SubnetID: randSubnetId,
				},
			},
			SecurityGroups: []string{cluster.ClusterSharedSecurityGroup, nodeGroup.NodeGroupSecurityGroup},
		},
	}

	portResp, err := nodg.networkService.CreateNetworkPort(ctx, token, createPortRequest)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to create network port")
		return resource.AddNodeResponse{}, err
	}

	nodeGroupLabelsArr := []string{}
	if nodeGroup.NodeGroupLabels != nil {
		err = json.Unmarshal(nodeGroup.NodeGroupLabels, &nodeGroupLabelsArr)
		if err != nil {
			nodg.logger.WithError(err).Error("failed to unmarshal node group labels")
			return resource.AddNodeResponse{}, err
		}
	}

	nodeGroupTaintsArr := []string{}
	if nodeGroup.NodeGroupTaints != nil {
		err = json.Unmarshal(nodeGroup.NodeGroupTaints, &nodeGroupTaintsArr)
		if err != nil {
			nodg.logger.WithError(err).Error("failed to unmarshal node group taints")
			return resource.AddNodeResponse{}, err
		}
	}

	// The node gets the join token from VKE when it redeems its bootstrap token. It is opened here only
	// so the request fails before a server is created that could never join.
	if _, err := openClusterToken(cluster.ClusterUUID, sealPurposeRegisterToken, cluster.ClusterRegisterToken); err != nil {
		nodg.logger.WithError(err).WithField("clusterUUID", cluster.ClusterUUID).Error("failed to open cluster register token")
		return resource.AddNodeResponse{}, err
	}

	// The only sensitive value in the node's user data: no join token, and never the caller's token.
	bootstrapToken, err := issueNodeBootstrapToken(ctx, nodg.repository, cluster.ClusterUUID, nodeBootstrapRoleJoin)
	if err != nil {
		nodg.logger.WithError(err).WithField("clusterUUID", cluster.ClusterUUID).Error("failed to issue node bootstrap token")
		return resource.AddNodeResponse{}, err
	}

	rke2InitScript, err := GenerateUserDataFromTemplate("false",
		WorkerServerType,
		cluster.ClusterEndpoint,
		cluster.ClusterVersion,
		cluster.ClusterName,
		cluster.ClusterUUID,
		"",
		config.GlobalConfig.GetWebConfig().Endpoint,
		config.GlobalConfig.GetVkeAgentConfig().VkeAgentVersion,
		strings.Join(nodeGroupLabelsArr, ","),
		strings.Join(nodeGroupTaintsArr, ","),
		"",
		"",
		"",
		"",
		config.GlobalConfig.GetPublicNetworkIDConfig().PublicNetworkID,
		bootstrapToken,
	)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to generate user data from template")
		return resource.AddNodeResponse{}, err
	}

	sharedSecurityGroup, err := nodg.networkService.GetSecurityGroupByID(ctx, token, cluster.ClusterSharedSecurityGroup)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get sharedSecurityGroup")
		return resource.AddNodeResponse{}, err
	}
	nodeSecurityGroup, err := nodg.networkService.GetSecurityGroupByID(ctx, token, nodeGroup.NodeGroupSecurityGroup)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get nodeSecurityGroup")
		return resource.AddNodeResponse{}, err
	}

	createServerRequest := request.CreateComputeRequest{
		Server: request.Server{
			Name:             nodeGroup.NodeGroupName + "-" + uuid.New().String()[:8],
			ImageRef:         config.GlobalConfig.GetImageRefConfig().ImageRef,
			FlavorRef:        nodeGroup.NodeFlavorUUID,
			KeyName:          cluster.ClusterNodeKeypairName,
			AvailabilityZone: "nova",
			BlockDeviceMappingV2: []request.BlockDeviceMappingV2{
				{
					BootIndex:           0,
					DestinationType:     "volume",
					DeleteOnTermination: true,
					SourceType:          "image",
					UUID:                config.GlobalConfig.GetImageRefConfig().ImageRef,
					VolumeSize:          nodeGroup.NodeDiskSize,
				},
			},
			Networks: []request.Networks{
				{Port: portResp.Port.ID},
			},
			SecurityGroups: []request.SecurityGroups{
				{Name: sharedSecurityGroup.SecurityGroup.ID},
				{Name: nodeSecurityGroup.SecurityGroup.ID},
			},
			UserData: Base64Encoder(rke2InitScript),
		},
		SchedulerHints: request.SchedulerHints{
			Group: nodeGroup.NodeGroupUUID,
		},
	}

	serverResp, err := nodg.computeService.CreateCompute(ctx, token, createServerRequest)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to create compute")
		return resource.AddNodeResponse{}, err
	}

	err = nodg.repository.AuditLog().CreateAuditLog(ctx, &model.AuditLog{
		ClusterUUID: cluster.ClusterUUID,
		ProjectUUID: cluster.ClusterProjectUUID,
		Event:       fmt.Sprintf("Node %s added to cluster", nodeGroup.NodeGroupName),
		CreateDate:  time.Now(),
	})
	if err != nil {
		nodg.logger.WithError(err).Error("failed to create audit log")
		return resource.AddNodeResponse{}, err
	}
	err = nodg.repository.NodeGroups().UpdateNodeGroups(ctx, &model.NodeGroups{
		NodeGroupUpdateDate: time.Now(),
		NodeGroupUUID:       nodeGroup.NodeGroupUUID,
	})
	if err != nil {
		nodg.logger.WithError(err).Error("failed to update node group")
		return resource.AddNodeResponse{}, err
	}

	return resource.AddNodeResponse{
		NodeGroupID: nodeGroup.NodeGroupUUID,
		ComputeID:   serverResp.Server.ID,
		ClusterID:   cluster.ClusterUUID,
		MinSize:     nodeGroup.NodeGroupMinSize,
		MaxSize:     nodeGroup.NodeGroupMaxSize,
	}, nil
}

func (nodg *nodeGroupsService) DeleteNode(ctx context.Context, authToken string, clusterUUID string, nodeGroupID string, id string) (resource.DeleteNodeResponse, error) {
	token := strings.Clone(authToken)
	if token == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterUUID,
		}).Error("failed to get cluster")
		return resource.DeleteNodeResponse{}, fmt.Errorf("failed to get cluster")
	}

	cluster, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get cluster")
		return resource.DeleteNodeResponse{}, err
	}
	if cluster == nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterUUID,
		}).Error("failed to get cluster")
		return resource.DeleteNodeResponse{}, fmt.Errorf("failed to get cluster")
	}
	if cluster.ClusterProjectUUID == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterUUID,
		}).Error("failed to get cluster")
		return resource.DeleteNodeResponse{}, fmt.Errorf("failed to get cluster")
	}

	err = nodg.identityService.CheckAuthToken(ctx, token, cluster.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to check auth token")
		return resource.DeleteNodeResponse{}, err
	}

	ng, err := nodg.repository.NodeGroups().GetNodeGroupByUUID(ctx, nodeGroupID)
	if err != nil {
		nodg.logger.WithError(err).Error("failed to get node group")
		return resource.DeleteNodeResponse{}, err
	}
	if err := ensureNodeGroupInCluster(ng, cluster.ClusterUUID); err != nil {
		nodg.logger.Error("failed to get node group")
		return resource.DeleteNodeResponse{}, err
	}

	serverGroup, err := nodg.computeService.GetServerGroup(ctx, token, ng.NodeGroupUUID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupUUID": ng.NodeGroupUUID,
		}).WithError(err).Error("failed to get server group of node group")
		return resource.DeleteNodeResponse{}, err
	}
	// The instance ID comes straight from the URL. Without this the call would delete any server the token
	// can reach in the project, and the min-size guard below would count a group the server is not in.
	memberID, isMember := nodeGroupMember(serverGroup.ServerGroup.Members, id)
	if !isMember {
		nodg.logger.WithFields(logrus.Fields{
			"clusterUUID":   cluster.ClusterUUID,
			"nodeGroupUUID": ng.NodeGroupUUID,
			"instanceUUID":  id,
		}).Warn("refusing to delete an instance that is not a member of the node group")
		return resource.DeleteNodeResponse{}, ErrNodeNotFound
	}
	id = memberID

	computeCount := len(serverGroup.ServerGroup.Members)
	if computeCount <= ng.NodeGroupMinSize {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupUUID": ng.NodeGroupUUID,
		}).WithError(err).Error("failed to delete node, node group min size reached")
		return resource.DeleteNodeResponse{}, fmt.Errorf("failed to delete node, node group min size reached")
	}
	getPortIDs, err := nodg.networkService.GetComputeNetworkPorts(ctx, token, id)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"instanceUUID": id,
		}).WithError(err).Error("failed to get compute network ports")
		return resource.DeleteNodeResponse{}, err
	}
	err = nodg.computeService.DeleteCompute(ctx, token, id)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"instanceUUID": id,
		}).WithError(err).Error("failed to delete compute")
		return resource.DeleteNodeResponse{}, err
	}
	for _, portID := range getPortIDs.Ports {
		err = nodg.networkService.DeleteNetworkPort(ctx, token, portID)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"portID": portID,
			}).WithError(err).Error("failed to delete network port")
			return resource.DeleteNodeResponse{}, err
		}
	}

	err = nodg.repository.AuditLog().CreateAuditLog(ctx, &model.AuditLog{
		ClusterUUID: cluster.ClusterUUID,
		ProjectUUID: cluster.ClusterProjectUUID,
		Event:       fmt.Sprintf("Node %s deleted from cluster", ng.NodeGroupName),
		CreateDate:  time.Now(),
	})
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterUUID": cluster.ClusterUUID,
		}).WithError(err).Error("failed to create audit log")
		return resource.DeleteNodeResponse{}, err
	}
	return resource.DeleteNodeResponse{
		NodeGroupID: ng.NodeGroupUUID,
		ClusterID:   cluster.ClusterUUID,
	}, nil
}

func (nodg *nodeGroupsService) UpdateNodeGroups(ctx context.Context, authToken, clusterID, nodeGroupID string, req request.UpdateNodeGroupRequest) (resource.UpdateNodeGroupResponse, error) {
	token := strings.Clone(authToken)
	clusterProjectUUID, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).WithError(err).Error("failed to get cluster by uuid")
		return resource.UpdateNodeGroupResponse{}, err
	}
	err = nodg.identityService.CheckAuthToken(ctx, token, clusterProjectUUID.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterProjectUUID": clusterProjectUUID.ClusterProjectUUID,
		}).WithError(err).Error("failed to check auth token")
		return resource.UpdateNodeGroupResponse{}, err
	}
	getCurrentStateOfNodeGroup, err := nodg.repository.NodeGroups().GetNodeGroupByUUID(ctx, nodeGroupID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupID": nodeGroupID,
		}).WithError(err).Error("failed to get node group by uuid")
		return resource.UpdateNodeGroupResponse{}, err
	}
	if err := ensureNodeGroupInCluster(getCurrentStateOfNodeGroup, clusterProjectUUID.ClusterUUID); err != nil {
		return resource.UpdateNodeGroupResponse{}, err
	}
	// Both are dereferenced below. Checked only after authorization, so a rejected token gets the same
	// answer whatever it sends.
	if req.MinNodes == nil || req.MaxNodes == nil {
		return resource.UpdateNodeGroupResponse{}, fmt.Errorf("minNodes and maxNodes are required")
	}

	err = nodg.repository.NodeGroups().UpdateNodeGroups(ctx, &model.NodeGroups{
		NodeGroupUUID:    nodeGroupID,
		NodeGroupMinSize: int(*req.MinNodes),
		NodeGroupMaxSize: int(*req.MaxNodes),
	})
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupID": nodeGroupID,
		}).WithError(err).Error("failed to update node group")
		return resource.UpdateNodeGroupResponse{}, err
	}
	response := resource.UpdateNodeGroupResponse{
		ClusterID:   clusterID,
		NodeGroupID: nodeGroupID,
		MinSize:     int(*req.MinNodes),
		MaxSize:     int(*req.MaxNodes),
		Status:      getCurrentStateOfNodeGroup.NodeGroupsStatus,
	}
	return response, nil
}

func (nodg *nodeGroupsService) CreateNodeGroup(ctx context.Context, authToken, clusterID string, req request.CreateNodeGroupRequest) (resource.CreateNodeGroupResponse, error) {
	token := strings.Clone(authToken)

	var nodeGroupTaintsJSON datatypes.JSON

	if len(req.NodeGroupName) > 20 {
		return resource.CreateNodeGroupResponse{}, fmt.Errorf("node group name is too long")
	}
	cluster, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).WithError(err).Error("failed to get cluster by uuid")
		return resource.CreateNodeGroupResponse{}, err
	}

	if cluster == nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).Error("failed to get cluster")
		return resource.CreateNodeGroupResponse{}, fmt.Errorf("failed to get cluster")
	}

	if cluster.ClusterProjectUUID == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).Error("failed to get cluster")
		return resource.CreateNodeGroupResponse{}, fmt.Errorf("failed to get cluster")
	}

	err = nodg.identityService.CheckAuthToken(ctx, token, cluster.ClusterProjectUUID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterProjectUUID": cluster.ClusterProjectUUID,
		}).WithError(err).Error("failed to check auth token")
		return resource.CreateNodeGroupResponse{}, err
	}

	// Labels and taints are written into RKE2's config file on every node of the group, one per line;
	// see node_values.go. Refused before anything is created for the group.
	if !safeNodeValues(req.NodeGroupLabels...) || !safeNodeValues(req.NodeGroupTaints...) {
		return resource.CreateNodeGroupResponse{}, ErrInvalidNodeValue
	}

	if req.NodeGroupTaints != nil {
		for _, taint := range req.NodeGroupTaints {
			if !strings.Contains(taint, "=") {
				return resource.CreateNodeGroupResponse{}, fmt.Errorf("invalid taint format")
			}
		}

		nodeGroupTaintsJSON, err = json.Marshal(req.NodeGroupTaints)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"nodeGroupTaints": req.NodeGroupTaints,
			}).WithError(err).Error("failed to marshal node group taints")
			return resource.CreateNodeGroupResponse{}, err
		}
	}

	if len(req.NodeGroupLabels) == 0 {
		req.NodeGroupLabels = []string{"nodegroup-name=" + req.NodeGroupName}
	}
	nodeGroupLabelsJSON, err := json.Marshal(req.NodeGroupLabels)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupLabels": req.NodeGroupLabels,
		}).WithError(err).Error("failed to marshal node group labels")
		return resource.CreateNodeGroupResponse{}, err
	}

	createServerGroupReq := request.CreateServerGroupRequest{
		ServerGroup: request.ServerGroup{
			Name:   fmt.Sprintf("%v-%v-worker-server-group", cluster.ClusterName, req.NodeGroupName),
			Policy: "soft-anti-affinity",
		},
	}

	serverGroupResp, err := nodg.computeService.CreateServerGroup(ctx, token, createServerGroupReq)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName":   cluster.ClusterName,
			"nodeGroupName": req.NodeGroupName,
		}).WithError(err).Error("failed to create server group")
		return resource.CreateNodeGroupResponse{}, err
	}

	addServerGroupResourceReq := &model.Resource{
		ClusterUUID:  cluster.ClusterUUID,
		ResourceType: "server_group",
		ResourceUUID: serverGroupResp.ServerGroup.ID,
	}
	err = nodg.repository.Resources().CreateResource(ctx, addServerGroupResourceReq)
	if err != nil {
		nodg.logger.WithError(err).WithFields(logrus.Fields{
			"clusterUUID": cluster.ClusterUUID,
		}).Error("failed to create resource")
		return resource.CreateNodeGroupResponse{}, err
	}

	createSecurityGroupReq := &request.CreateSecurityGroupRequest{
		SecurityGroup: request.SecurityGroup{
			Name:        fmt.Sprintf("%v-%v-worker-sg", cluster.ClusterName, req.NodeGroupName),
			Description: fmt.Sprintf("%v-%v-worker-sg", cluster.ClusterName, req.NodeGroupName),
		},
	}

	securityGroupResp, err := nodg.networkService.CreateSecurityGroup(ctx, token, *createSecurityGroupReq)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName":   cluster.ClusterName,
			"nodeGroupName": req.NodeGroupName,
		}).WithError(err).Error("failed to create security group")
		return resource.CreateNodeGroupResponse{}, err
	}

	addSecurityGroupResourceReq := &model.Resource{
		ClusterUUID:  cluster.ClusterUUID,
		ResourceType: "security_group",
		ResourceUUID: securityGroupResp.SecurityGroup.ID,
	}
	err = nodg.repository.Resources().CreateResource(ctx, addSecurityGroupResourceReq)
	if err != nil {
		nodg.logger.WithError(err).WithFields(logrus.Fields{
			"clusterUUID": cluster.ClusterUUID,
		}).Error("failed to create resource")
		return resource.CreateNodeGroupResponse{}, err
	}

	// The nodes get the join token from VKE when they redeem their bootstrap tokens. It is opened here
	// only so the request fails before servers are created that could never join.
	if _, err := openClusterToken(cluster.ClusterUUID, sealPurposeRegisterToken, cluster.ClusterRegisterToken); err != nil {
		nodg.logger.WithError(err).WithField("clusterUUID", cluster.ClusterUUID).Error("failed to open cluster register token")
		return resource.CreateNodeGroupResponse{}, err
	}

	// Rendered once per node: each node gets its own single-use token, the only sensitive value in its
	// user data.
	renderWorkerUserData := func() (string, error) {
		bootstrapToken, err := issueNodeBootstrapToken(ctx, nodg.repository, cluster.ClusterUUID, nodeBootstrapRoleJoin)
		if err != nil {
			return "", err
		}
		return GenerateUserDataFromTemplate("false",
			WorkerServerType,
			cluster.ClusterEndpoint,
			cluster.ClusterVersion,
			cluster.ClusterName,
			clusterID,
			"",
			config.GlobalConfig.GetWebConfig().Endpoint,
			config.GlobalConfig.GetVkeAgentConfig().VkeAgentVersion,
			strings.Join(req.NodeGroupLabels, ","),
			strings.Join(req.NodeGroupTaints, ","),
			"",
			"",
			"",
			"",
			config.GlobalConfig.GetPublicNetworkIDConfig().PublicNetworkID,
			bootstrapToken,
		)
	}

	//Get Cluster Shared Security Group
	getClusterSharedSecurityGroup, err := nodg.networkService.GetSecurityGroupByID(ctx, token, cluster.ClusterSharedSecurityGroup)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName":   cluster.ClusterName,
			"nodeGroupName": req.NodeGroupName,
		}).WithError(err).Error("failed to get cluster shared security group")
		return resource.CreateNodeGroupResponse{}, err
	}

	WorkerRequest := &request.CreateComputeRequest{
		Server: request.Server{
			Name:             "ServerName",
			ImageRef:         config.GlobalConfig.GetImageRefConfig().ImageRef,
			FlavorRef:        req.NodeFlavorUUID,
			KeyName:          cluster.ClusterNodeKeypairName,
			AvailabilityZone: "nova",
			SecurityGroups: []request.SecurityGroups{
				{Name: securityGroupResp.SecurityGroup.Name},
				{Name: getClusterSharedSecurityGroup.SecurityGroup.Name},
			},
			BlockDeviceMappingV2: []request.BlockDeviceMappingV2{
				{
					BootIndex:           0,
					DestinationType:     "volume",
					DeleteOnTermination: true,
					SourceType:          "image",
					UUID:                config.GlobalConfig.GetImageRefConfig().ImageRef,
					VolumeSize:          req.NodeDiskSize,
				},
			},
		},
		SchedulerHints: request.SchedulerHints{
			Group: serverGroupResp.ServerGroup.ID,
		},
	}

	subnetIDSArr := []string{}
	err = json.Unmarshal(cluster.ClusterSubnets, &subnetIDSArr)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName": cluster.ClusterName,
		}).WithError(err).Error("failed to unmarshal cluster subnets")
		return resource.CreateNodeGroupResponse{}, err
	}

	if len(subnetIDSArr) == 0 || subnetIDSArr[0] == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName": cluster.ClusterName,
		}).Error("failed to get subnet ids")
		return resource.CreateNodeGroupResponse{}, fmt.Errorf("failed to get subnet ids")
	}

	subnetID := subnetIDSArr[0]

	getNetworkIdResp, err := nodg.networkService.GetNetworkID(ctx, token, subnetID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName": cluster.ClusterName,
		}).WithError(err).Error("failed to get network id")
		return resource.CreateNodeGroupResponse{}, err
	}

	for i := 1; i <= req.NodeGroupMinSize; i++ {
		randSubnetId := GetRandomStringFromArray(subnetIDSArr)
		portRequest := &request.CreateNetworkPortRequest{
			Port: request.Port{
				NetworkID:    getNetworkIdResp.Subnet.NetworkID,
				Name:         fmt.Sprintf("%v-%s-port", cluster.ClusterName, req.NodeGroupName),
				AdminStateUp: true,
				FixedIps: []request.FixedIp{
					{
						SubnetID: randSubnetId,
					},
				},
				SecurityGroups: []string{securityGroupResp.SecurityGroup.ID, getClusterSharedSecurityGroup.SecurityGroup.ID},
			},
		}
		portResp, err := nodg.networkService.CreateNetworkPort(ctx, token, *portRequest)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"clusterName":   cluster.ClusterName,
				"nodeGroupName": req.NodeGroupName,
			}).WithError(err).Error("failed to create network port")
			return resource.CreateNodeGroupResponse{}, err
		}
		WorkerRequest.Server.Networks = []request.Networks{
			{Port: portResp.Port.ID},
		}
		WorkerRequest.Server.Name = fmt.Sprintf("%s-%s-%s", cluster.ClusterName, req.NodeGroupName, uuid.New().String()[:8])

		workerUserData, err := renderWorkerUserData()
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"clusterName":   cluster.ClusterName,
				"nodeGroupName": req.NodeGroupName,
			}).WithError(err).Error("failed to generate user data from template")
			return resource.CreateNodeGroupResponse{}, err
		}
		WorkerRequest.Server.UserData = Base64Encoder(workerUserData)

		_, err = nodg.computeService.CreateCompute(ctx, token, *WorkerRequest)
		if err != nil {
			return resource.CreateNodeGroupResponse{}, err
		}
	}

	err = nodg.repository.NodeGroups().CreateNodeGroups(ctx, &model.NodeGroups{
		NodeGroupUUID:          serverGroupResp.ServerGroup.ID,
		ClusterUUID:            cluster.ClusterUUID,
		NodeGroupName:          cluster.ClusterName + "-" + req.NodeGroupName,
		NodeFlavorUUID:         req.NodeFlavorUUID,
		NodeDiskSize:           req.NodeDiskSize,
		NodeGroupLabels:        nodeGroupLabelsJSON,
		NodeGroupTaints:        nodeGroupTaintsJSON,
		NodeGroupMinSize:       req.NodeGroupMinSize,
		NodeGroupMaxSize:       req.NodeGroupMaxSize,
		NodeGroupsType:         NodeGroupWorkerType,
		NodeGroupSecurityGroup: securityGroupResp.SecurityGroup.ID,
		NodeGroupsStatus:       NodeGroupActiveStatus,
		IsHidden:               false,
		NodeGroupCreateDate:    time.Now(),
	})

	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName":   cluster.ClusterName,
			"nodeGroupName": req.NodeGroupName,
		}).WithError(err).Error("failed to create node group")
		return resource.CreateNodeGroupResponse{}, err
	}

	err = nodg.repository.AuditLog().CreateAuditLog(ctx, &model.AuditLog{
		ClusterUUID: cluster.ClusterUUID,
		ProjectUUID: cluster.ClusterProjectUUID,
		Event:       fmt.Sprintf("Node group %s created", req.NodeGroupName),
		CreateDate:  time.Now(),
	})

	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterName":   cluster.ClusterName,
			"nodeGroupName": req.NodeGroupName,
		}).WithError(err).Error("failed to create audit log")
		return resource.CreateNodeGroupResponse{}, err
	}

	return resource.CreateNodeGroupResponse{
		ClusterID:   cluster.ClusterUUID,
		NodeGroupID: serverGroupResp.ServerGroup.ID,
	}, nil
}

func (nodg *nodeGroupsService) DeleteNodeGroup(ctx context.Context, authToken, clusterID, nodeGroupID string) error {
	token := strings.Clone(authToken)
	cluster, err := nodg.repository.Cluster().GetClusterByUUID(ctx, clusterID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).Error("failed to get cluster")
		return err
	}
	if cluster.ClusterProjectUUID == "" {
		nodg.logger.WithFields(logrus.Fields{
			"clusterID": clusterID,
		}).Error("failed to get cluster")
		return fmt.Errorf("failed to get cluster")
	}
	err = nodg.identityService.CheckAuthToken(ctx, token, cluster.ClusterProjectUUID)
	if err != nil {
		nodg.logger.Error("failed to check auth token")
		return err
	}
	nodeGroup, err := nodg.repository.NodeGroups().GetNodeGroupByUUID(ctx, nodeGroupID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupID": nodeGroupID,
		}).WithError(err).Error("failed to get node group")
		return err
	}
	if err := ensureNodeGroupInCluster(nodeGroup, cluster.ClusterUUID); err != nil {
		return err
	}
	computes, err := nodg.computeService.GetInstances(ctx, token, nodeGroup.NodeGroupUUID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupUUID": nodeGroup.NodeGroupUUID,
		}).WithError(err).Error("failed to get instances")
		return err
	}
	for _, server := range computes {
		serverUUID := strings.Split(server.Id, "/")[len(strings.Split(server.Id, "/"))-1]
		getNetworkPortID, err := nodg.networkService.GetComputeNetworkPorts(ctx, token, serverUUID)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"instanceUUID": server.Id,
			}).WithError(err).Error("failed to get compute network ports")
			return err
		}
		for _, portID := range getNetworkPortID.Ports {
			err := nodg.networkService.DeleteNetworkPort(ctx, token, portID)
			if err != nil {
				nodg.logger.WithFields(logrus.Fields{
					"portID": portID,
				}).WithError(err).Error("failed to delete network port")
				return err
			}
		}
		err = nodg.computeService.DeleteCompute(ctx, token, serverUUID)
		if err != nil {
			nodg.logger.WithFields(logrus.Fields{
				"instanceUUID": server.Id,
			}).WithError(err).Error("failed to delete compute")
			return err
		}
	}
	err = nodg.computeService.DeleteServerGroup(ctx, token, nodeGroup.NodeGroupUUID)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupUUID": nodeGroup.NodeGroupUUID,
		}).WithError(err).Error("failed to delete server group")
		return err
	}
	err = nodg.networkService.DeleteSecurityGroup(ctx, token, nodeGroup.NodeGroupSecurityGroup)
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupSecurityGroup": nodeGroup.NodeGroupSecurityGroup,
		}).WithError(err).Error("failed to delete security group")
		return err
	}

	err = nodg.repository.NodeGroups().UpdateNodeGroups(ctx, &model.NodeGroups{
		NodeGroupUUID:       nodeGroupID,
		NodeGroupsStatus:    NodeGroupDeletedStatus,
		IsHidden:            true,
		NodeGroupUpdateDate: time.Now(),
	})
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"nodeGroupID": nodeGroupID,
		}).WithError(err).Error("failed to update node group")
		return err
	}

	err = nodg.repository.AuditLog().CreateAuditLog(ctx, &model.AuditLog{
		ClusterUUID: cluster.ClusterUUID,
		ProjectUUID: cluster.ClusterProjectUUID,
		Event:       fmt.Sprintf("Node group %s deleted", nodeGroup.NodeGroupName),
		CreateDate:  time.Now(),
	})
	if err != nil {
		nodg.logger.WithFields(logrus.Fields{
			"clusterUUID": cluster.ClusterUUID,
		}).WithError(err).Error("failed to create audit log")
		return err
	}

	return nil
}
