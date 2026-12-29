package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/antihax/optional"
	crusoeapi "github.com/crusoecloud/client-go/swagger/v1alpha5"
	"k8s.io/klog/v2"
)

const (
	CrusoeProjectID = "CRUSOE_PROJECT_ID"
)

var (
	ErrInstanceNotFound     = errors.New("instance not found")
	ErrProjectIDNotSet      = errors.New("CRUSOE_PROJECT_ID environment variable is not set")
	ErrClusterNotFound      = errors.New("kubernetes cluster not found")
	ErrVPCNotFound          = errors.New("vpc network not found")
	ErrEmptyInstanceID      = errors.New("instance ID is empty")
	ErrUnexpectedStatusCode = errors.New("unexpected status code")
)

type APIClientImpl struct {
	CrusoeAPIClient *crusoeapi.APIClient
}

type APIClient interface {
	GetInstanceByName(ctx context.Context, nodeName string) (*crusoeapi.InstanceV1Alpha5, error)
	GetIBNetwork(ctx context.Context, projectID, ibPartitionID string) (*crusoeapi.IbPartition, error)
	GetInstanceByID(ctx context.Context, instanceID string) (*crusoeapi.InstanceV1Alpha5, *http.Response, error)
	GetClusterByID(ctx context.Context, projectID, clusterID string) (*crusoeapi.KubernetesCluster, error)
	GetVPCNetworkByID(ctx context.Context, projectID, vpcID string) (*crusoeapi.VpcNetwork, error)
}

func (a *APIClientImpl) GetInstanceByName(ctx context.Context, nodeName string,
) (*crusoeapi.InstanceV1Alpha5, error) {
	projectID := os.Getenv(CrusoeProjectID)
	if projectID == "" {
		return nil, ErrProjectIDNotSet
	}
	instanceName := strings.Split(nodeName, ".")[0]

	listVMOpts := &crusoeapi.VMsApiListInstancesOpts{
		Names: optional.NewString(instanceName),
	}
	instances, instancesHTTPResp, instancesErr := a.CrusoeAPIClient.VMsApi.ListInstances(ctx, projectID, listVMOpts)
	if instancesHTTPResp != nil {
		defer instancesHTTPResp.Body.Close()
	}
	if instancesErr != nil {
		return nil, fmt.Errorf("failed to list instances: %w", instancesErr)
	}

	if len(instances.Items) == 0 {
		return nil, ErrInstanceNotFound
	}
	klog.Infof("getInstancebyName: %v", instances.Items[0])

	return &instances.Items[0], nil
}

func (a *APIClientImpl) GetIBNetwork(ctx context.Context,
	projectID, ibPartitionID string,
) (*crusoeapi.IbPartition, error) {
	ibPartition, response, err := a.CrusoeAPIClient.IBPartitionsApi.GetIBPartition(ctx, projectID, ibPartitionID)
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get IB partition %s: %w", ibPartitionID, err)
	}
	klog.Infof("getIBNetwork: %v", ibPartition)

	return &ibPartition, nil
}

func (a *APIClientImpl) GetInstanceByID(ctx context.Context,
	instanceID string,
) (*crusoeapi.InstanceV1Alpha5, *http.Response, error) {
	if instanceID == "" {
		return nil, nil, ErrEmptyInstanceID
	}

	projectID := os.Getenv(CrusoeProjectID)
	if projectID == "" {
		return nil, nil, ErrProjectIDNotSet
	}

	klog.Infof("getInstanceByID: %s", instanceID)
	listVMOpts := &crusoeapi.VMsApiListInstancesOpts{
		Ids: optional.NewString(instanceID),
	}
	instances, response, err := a.CrusoeAPIClient.VMsApi.ListInstances(ctx, projectID, listVMOpts)
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return nil, response, fmt.Errorf("failed to list instances: %w", err)
	}
	if response == nil || response.StatusCode != http.StatusOK {
		if response != nil {
			return nil, response, fmt.Errorf("%w: %d", ErrUnexpectedStatusCode, response.StatusCode)
		}

		return nil, nil, ErrUnexpectedStatusCode
	}
	klog.Infof("getInstanceByID: %v", instances)
	if len(instances.Items) == 0 {
		return nil, response, ErrInstanceNotFound
	}

	return &instances.Items[0], response, nil
}

// GetClusterByID fetches the Kubernetes cluster by its id. The CCM's
// --cluster-name flag carries the cluster UUID, not the display name.
func (a *APIClientImpl) GetClusterByID(ctx context.Context,
	projectID, clusterID string,
) (*crusoeapi.KubernetesCluster, error) {
	cluster, response, err := a.CrusoeAPIClient.KubernetesClustersApi.GetCluster(ctx, projectID, clusterID)
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get kubernetes cluster %s: %w", clusterID, err)
	}

	return &cluster, nil
}

// GetVPCNetworkByID fetches the VPC network by id.
func (a *APIClientImpl) GetVPCNetworkByID(ctx context.Context,
	projectID, vpcID string,
) (*crusoeapi.VpcNetwork, error) {
	vpc, response, err := a.CrusoeAPIClient.VPCNetworksApi.GetVPCNetwork(ctx, projectID, vpcID)
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get vpc network %s: %w", vpcID, err)
	}

	return &vpc, nil
}
