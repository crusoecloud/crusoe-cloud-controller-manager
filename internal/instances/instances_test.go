package instances_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	v1alpha5 "github.com/crusoecloud/client-go/swagger/v1alpha5"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/client"
	mock_client "github.com/crusoecloud/crusoe-cloud-controller-manager/internal/client/mock"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/instances"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	TestPrivateIPv4       = "10.0.0.1"
	TestPublicIPv4        = "192.168.0.1"
	TestStateShutoff      = "STATE_SHUTOFF"
	TestStateRunning      = "STATE_RUNNING"
	TestUnitLabelKey      = "crusoe.ai/unit.id"
	TestWaypoint1LabelKey = "crusoe.ai/waypoint.1.id"
	TestWaypoint2LabelKey = "crusoe.ai/waypoint.2.id"
	TestWaypoint3LabelKey = "crusoe.ai/waypoint.3.id"
	TESTInstanceID        = "2480b2f8-d63a-401e-90ff-0d79b5b3e007"
	TESTNodeName          = "node1"
	TestInstanceType      = "c1a.2x"
	TESTHostname          = "testhost-1"
	ProviderIDPrefix      = "crusoe://"
	CrusoeProjectID       = "CRUSOE_PROJECT_ID"
	TestProjectID         = "1841af90-a4f6-4412-8b23-b7035a6c72ae"
	TestLocation          = "us-easttesting1-a"
	TestUnitID            = "75e92d94-a380-4ceb-9232-4c356923b468"
	TestWaypointID1       = "0d65e5ff-5349-5c07-8ef6-7121ef9a15f6"
	TestWaypointID2       = "1f3c8ab2-6d21-4e70-9a55-2b8e4c1d7f90"
	TestWaypointID3       = "9b4e7d10-3c85-42af-8e61-5a7f0c2b6d34"
)

func TestNodeAddresses(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Set the CRUSOE_PROJECT_ID environment variable
	os.Setenv(CrusoeProjectID, TestProjectID)

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByName(gomock.Any(), "node1").Return(&v1alpha5.InstanceV1Alpha5{
		NetworkInterfaces: []v1alpha5.NetworkInterface{
			{
				Ips: []v1alpha5.IpAddresses{
					{
						PrivateIpv4: &v1alpha5.PrivateIpv4Address{Address: TestPrivateIPv4},
						PublicIpv4:  &v1alpha5.PublicIpv4Address{Address: TestPublicIPv4},
					},
				},
			},
		},
		Name:     "node1",
		Location: TestLocation,
	}, nil)

	addresses, err := instanceService.NodeAddresses(context.Background(), types.NodeName(TESTNodeName))
	require.NoError(t, err)
	require.Len(t, addresses, 3)
	require.Equal(t, TestPrivateIPv4, addresses[0].Address)
	require.Equal(t, TestPublicIPv4, addresses[1].Address)
	require.Equal(t, "node1.us-easttesting1-a.compute.internal", addresses[2].Address)
}

// A stopped instance is served with its network interfaces detached, which used to panic.
func TestInstanceMetadataNoNetworkInterfaces(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		Id:       TESTInstanceID,
		Name:     TESTNodeName,
		Location: TestLocation,
		State:    TestStateShutoff,
	}, nil, nil)

	node := &v1.Node{Spec: v1.NodeSpec{ProviderID: ProviderIDPrefix + TESTInstanceID}}
	metadata, err := instanceService.InstanceMetadata(context.Background(), node)
	require.ErrorIs(t, err, instances.ErrNoNodeAddress)
	require.Nil(t, metadata)
}

// An instance without a public IP still has a usable internal address.
func TestNodeAddressesNoPublicIP(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	os.Setenv(CrusoeProjectID, TestProjectID)

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)
	mockClient.EXPECT().GetInstanceByName(gomock.Any(), TESTNodeName).Return(&v1alpha5.InstanceV1Alpha5{
		NetworkInterfaces: []v1alpha5.NetworkInterface{
			{Ips: []v1alpha5.IpAddresses{{PrivateIpv4: &v1alpha5.PrivateIpv4Address{Address: TestPrivateIPv4}}}},
		},
		Name:     TESTNodeName,
		Location: TestLocation,
	}, nil)

	addresses, err := instanceService.NodeAddresses(context.Background(), types.NodeName(TESTNodeName))
	require.NoError(t, err)
	require.Len(t, addresses, 2)
	require.Equal(t, v1.NodeInternalIP, addresses[0].Type)
	require.Equal(t, TestPrivateIPv4, addresses[0].Address)
	require.Equal(t, v1.NodeHostName, addresses[1].Type)
}

// A stopped instance keeps its dynamic public IP object but loses the address itself.
func TestNodeAddressesEmptyPublicIP(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	os.Setenv(CrusoeProjectID, TestProjectID)

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)
	mockClient.EXPECT().GetInstanceByName(gomock.Any(), TESTNodeName).Return(&v1alpha5.InstanceV1Alpha5{
		NetworkInterfaces: []v1alpha5.NetworkInterface{
			{Ips: []v1alpha5.IpAddresses{{
				PrivateIpv4: &v1alpha5.PrivateIpv4Address{Address: TestPrivateIPv4},
				PublicIpv4:  &v1alpha5.PublicIpv4Address{Type_: "dynamic"},
			}}},
		},
		Name:     TESTNodeName,
		Location: TestLocation,
	}, nil)

	addresses, err := instanceService.NodeAddresses(context.Background(), types.NodeName(TESTNodeName))
	require.NoError(t, err)
	require.Len(t, addresses, 2)
	require.Equal(t, v1.NodeInternalIP, addresses[0].Type)
	require.Equal(t, v1.NodeHostName, addresses[1].Type)
}

func TestInstanceID(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)
	mockClient.EXPECT().GetInstanceByName(gomock.Any(), TESTNodeName).Return(&v1alpha5.InstanceV1Alpha5{
		Id: TESTInstanceID,
	}, nil)

	instanceID, err := instanceService.InstanceID(context.Background(), types.NodeName(TESTNodeName))
	require.NoError(t, err)
	require.Equal(t, TESTInstanceID, instanceID)
}

func TestInstanceExistsByProviderID(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{}, nil, nil)

	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)
}

func TestInstanceShutdownByProviderID(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		State: TestStateShutoff,
	}, nil, nil)

	shutdown, err := instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, shutdown)
}

func TestInstanceShutdownByProviderIDInstanceMissingFromCloudProvider(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil,
		nil, client.ErrInstanceNotFound).AnyTimes()
	instanceService := instances.NewCrusoeInstances(mockClient)

	// Instance shutdown by ID should return true on third attempt
	// attempt #1
	shutdown, err := instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.ErrorIs(t, err, client.ErrInstanceNotFound)
	require.False(t, shutdown)

	// attempt #2
	shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.ErrorIs(t, err, client.ErrInstanceNotFound)
	require.False(t, shutdown)

	// attempt #3
	shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.ErrorIs(t, err, client.ErrInstanceNotFound)
	require.False(t, shutdown)

	// attempt #4
	shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, shutdown)
}

func TestInstanceShutdownByProviderID_RecoveryResetsCounter(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	// Attempt 1: not found
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	shutdown, err := instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.ErrorIs(t, err, client.ErrInstanceNotFound)
	require.False(t, shutdown)

	// Attempt 2: not found
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.ErrorIs(t, err, client.ErrInstanceNotFound)
	require.False(t, shutdown)

	// Instance recovered: found by API (running)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		Id:    TESTInstanceID,
		State: TestStateRunning,
	}, nil, nil)
	shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.False(t, shutdown)

	// Now misses again: counter must have been reset, so 3 consecutive misses all return false/ErrInstanceNotFound
	// before the 4th miss returns true. Without the reset, the 2nd miss here would already return true.
	for range 3 {
		mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
			nil, nil, client.ErrInstanceNotFound)
		shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
		require.ErrorIs(t, err, client.ErrInstanceNotFound)
		require.False(t, shutdown)
	}

	// 4th consecutive miss after recovery returns true
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	shutdown, err = instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, shutdown)
}

func TestInstanceShutdownByProviderID_TransientError(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	transportErr := errors.New("timeout")
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil, nil, transportErr)
	shutdown, err := instanceService.InstanceShutdownByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.Error(t, err)
	require.ErrorIs(t, err, transportErr)
	require.False(t, shutdown)
}

func TestInstanceExistsByProviderID_TransportError(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	now := time.Now()
	clockTime := now
	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstancesWithClock(mockClient, func() time.Time {
		return clockTime
	})

	transportErr := errors.New("dial tcp: i/o timeout")
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil, nil, transportErr).Times(3)

	// Call at T=0
	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.Error(t, err)
	require.ErrorIs(t, err, transportErr)
	require.False(t, exists)

	// Advance clock past 2 minutes grace period
	clockTime = now.Add(5 * time.Minute)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.Error(t, err)
	require.ErrorIs(t, err, transportErr)
	require.False(t, exists)

	// Advance clock further
	clockTime = now.Add(1 * time.Hour)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.Error(t, err)
	require.ErrorIs(t, err, transportErr)
	require.False(t, exists)
}

func TestInstanceExistsByProviderID_HTTPStatusErrors(t *testing.T) {
	t.Parallel()

	statusCodes := []int{
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		http.StatusTooManyRequests,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
	}

	for _, code := range statusCodes {
		t.Run(http.StatusText(code), func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockClient := mock_client.NewMockApiClient(ctrl)
			instanceService := instances.NewCrusoeInstances(mockClient)

			apiErr := fmt.Errorf("crusoe API error: %d", code)
			resp := &http.Response{StatusCode: code, Body: http.NoBody}
			mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil, resp, apiErr)

			exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
			require.Error(t, err)
			require.ErrorIs(t, err, apiErr)
			require.False(t, exists)
		})
	}
}

func TestInstanceExistsByProviderID_ProjectIDNotSet(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil, nil, client.ErrProjectIDNotSet)

	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.Error(t, err)
	require.ErrorIs(t, err, client.ErrProjectIDNotSet)
	require.False(t, exists)
}

func TestInstanceExistsByProviderID_DefensiveNilInstance(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	// API returned nil instance and nil error (defensive case)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil, nil, nil)

	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.ErrorIs(t, err, instances.ErrNoInstance)
	require.False(t, exists)
}

func TestInstanceExistsByProviderID_ConfirmedNotFoundGracePeriod(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	now := time.Now()
	clockTime := now
	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstancesWithClock(mockClient, func() time.Time {
		return clockTime
	})

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound).AnyTimes()

	// At T=0: instance reported not found, but within grace period -> returns true, nil
	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// At T=1m59s: still within grace period -> returns true, nil
	clockTime = now.Add(instances.InstanceNotFoundInterval - time.Second)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// At T=2m: grace period elapsed -> returns false, nil
	clockTime = now.Add(instances.InstanceNotFoundInterval)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.False(t, exists)
}

func TestInstanceExistsByProviderID_StaleTimestampRegression(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	startTime := time.Now()
	clockTime := startTime
	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstancesWithClock(mockClient, func() time.Time {
		return clockTime
	})

	// T=0: Node exists and is healthy
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		Id: TESTInstanceID,
	}, nil, nil)
	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// Advance clock by 1 hour. Node now disappears.
	clockTime = startTime.Add(1 * time.Hour)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound).AnyTimes()

	// At T=1h: must NOT immediately delete, must receive full 2-minute grace period!
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// At T=1h + 1m: still within grace period
	clockTime = clockTime.Add(1 * time.Minute)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// At T=1h + 2m: grace period elapsed -> false, nil
	clockTime = clockTime.Add(1 * time.Minute)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.False(t, exists)
}

func TestInstanceExistsByProviderID_RecoveryResetsGracePeriod(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	startTime := time.Now()
	clockTime := startTime
	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstancesWithClock(mockClient, func() time.Time {
		return clockTime
	})

	// T=0: ErrInstanceNotFound (grace period starts)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// T=1m: Node recovers and is returned by API
	clockTime = startTime.Add(1 * time.Minute)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		Id: TESTInstanceID,
	}, nil, nil)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// T=2m: Node disappears again. Timer should be reset!
	clockTime = startTime.Add(2 * time.Minute)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists, "should get full new grace period after recovery")

	// T=2m + 1m50s: still in new grace period
	clockTime = clockTime.Add(110 * time.Second)
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)
}

func TestInstanceExistsByProviderID_TransientErrorDuringGracePeriod(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	startTime := time.Now()
	clockTime := startTime
	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstancesWithClock(mockClient, func() time.Time {
		return clockTime
	})

	// T=0: ErrInstanceNotFound
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound)
	exists, err := instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.True(t, exists)

	// T=3m: During API outage (transport error), return error, do NOT delete!
	clockTime = startTime.Add(3 * time.Minute)
	transportErr := errors.New("connection reset by peer")
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(nil, nil, transportErr)
	exists, err = instanceService.InstanceExistsByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.Error(t, err)
	require.ErrorIs(t, err, transportErr)
	require.False(t, exists)
}

func TestInstanceMetadata(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		Id: TESTInstanceID,
		NetworkInterfaces: []v1alpha5.NetworkInterface{
			{
				Ips: []v1alpha5.IpAddresses{
					{
						PrivateIpv4: &v1alpha5.PrivateIpv4Address{Address: TestPrivateIPv4},
						PublicIpv4:  &v1alpha5.PublicIpv4Address{Address: TestPublicIPv4},
					},
				},
			},
		},
		Name:     TESTNodeName,
		Location: TestLocation,
	}, nil, nil)

	node := &v1.Node{
		Spec: v1.NodeSpec{
			ProviderID: ProviderIDPrefix + TESTInstanceID,
		},
	}

	metadata, err := instanceService.InstanceMetadata(context.Background(), node)
	require.NoError(t, err)
	require.NotNil(t, metadata)
	require.Equal(t, ProviderIDPrefix+TESTInstanceID, metadata.ProviderID)
	require.Equal(t, fmt.Sprintf("%s.%s.compute.internal", TESTNodeName, TestLocation), metadata.NodeAddresses[2].Address)
}

func TestNodeAddressesByProviderID(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	os.Setenv(CrusoeProjectID, TestProjectID)

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		NetworkInterfaces: []v1alpha5.NetworkInterface{
			{
				Ips: []v1alpha5.IpAddresses{
					{
						PrivateIpv4: &v1alpha5.PrivateIpv4Address{Address: TestPrivateIPv4},
						PublicIpv4:  &v1alpha5.PublicIpv4Address{Address: TestPublicIPv4},
					},
				},
			},
		},
		Name:     TESTNodeName,
		Location: TestLocation,
	}, nil, nil)

	addresses, err := instanceService.NodeAddressesByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.Len(t, addresses, 3)
	require.Equal(t, TestPrivateIPv4, addresses[0].Address)
	require.Equal(t, TestPublicIPv4, addresses[1].Address)
	require.Equal(t, fmt.Sprintf("%s.%s.compute.internal", TESTNodeName, TestLocation), addresses[2].Address)
}

func TestGetInstanceType(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByName(gomock.Any(), TESTNodeName).Return(&v1alpha5.InstanceV1Alpha5{
		Type_: TestInstanceType,
	}, nil)

	instanceType, err := instanceService.InstanceType(context.Background(), types.NodeName(TESTNodeName))
	require.NoError(t, err)
	require.Equal(t, TestInstanceType, instanceType)
}

func TestGetInstanceTypeByProviderID(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		Type_: TestInstanceType,
	}, nil, nil)

	instanceType, err := instanceService.InstanceTypeByProviderID(context.Background(), ProviderIDPrefix+TESTInstanceID)
	require.NoError(t, err)
	require.Equal(t, TestInstanceType, instanceType)
}

func TestCurrentNodeName(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	nodeName, err := instanceService.CurrentNodeName(context.Background(), TESTHostname)
	require.NoError(t, err)
	require.Equal(t, types.NodeName(TESTHostname), nodeName)
}

func TestInstanceShutdown(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByName(gomock.Any(), TESTNodeName).Return(&v1alpha5.InstanceV1Alpha5{
		Id: TESTInstanceID,
	}, nil)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
		State: TestStateShutoff,
	}, nil, nil)

	node := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: TESTNodeName,
		},
	}

	shutdown, err := instanceService.InstanceShutdown(context.Background(), node)
	require.NoError(t, err)
	require.True(t, shutdown)
}

func TestInstanceExists(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockClient := mock_client.NewMockApiClient(ctrl)
	instanceService := instances.NewCrusoeInstances(mockClient)

	mockClient.EXPECT().GetInstanceByName(gomock.Any(), TESTNodeName).Return(&v1alpha5.InstanceV1Alpha5{
		Id: TESTInstanceID,
	}, nil)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{}, nil, nil)

	node := &v1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: TESTNodeName,
		},
	}

	exists, err := instanceService.InstanceExists(context.Background(), node)
	require.NoError(t, err)
	require.True(t, exists)
}

//nolint:funlen // table driven test with several API response shapes
func TestInstanceMetadataUnitAndWaypointLabels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		unitID         string
		waypointIDs    []string
		expectedLabels map[string]string
		absentLabels   []string
	}{
		{
			name:         "fields absent for backward compatibility",
			absentLabels: []string{TestUnitLabelKey, TestWaypoint1LabelKey},
		},
		{
			name:           "unit id only",
			unitID:         TestUnitID,
			expectedLabels: map[string]string{TestUnitLabelKey: TestUnitID},
			absentLabels:   []string{TestWaypoint1LabelKey},
		},
		{
			name:        "two waypoints split into two labels",
			unitID:      TestUnitID,
			waypointIDs: []string{TestWaypointID1, TestWaypointID2},
			expectedLabels: map[string]string{
				TestUnitLabelKey:      TestUnitID,
				TestWaypoint1LabelKey: TestWaypointID1,
				TestWaypoint2LabelKey: TestWaypointID2,
			},
			absentLabels: []string{TestWaypoint3LabelKey},
		},
		{
			name:        "comma separated value in a single element is split",
			waypointIDs: []string{TestWaypointID1 + "," + TestWaypointID2},
			expectedLabels: map[string]string{
				TestWaypoint1LabelKey: TestWaypointID1,
				TestWaypoint2LabelKey: TestWaypointID2,
			},
			absentLabels: []string{TestWaypoint3LabelKey},
		},
		{
			name:         "empty values do not produce labels",
			waypointIDs:  []string{"", "  "},
			absentLabels: []string{TestWaypoint1LabelKey},
		},
		{
			name:         "whitespace only unit id does not produce a label",
			unitID:       "   ",
			absentLabels: []string{TestUnitLabelKey},
		},
		{
			name:        "more than two waypoints are all labelled",
			waypointIDs: []string{TestWaypointID1, TestWaypointID2, TestWaypointID3},
			expectedLabels: map[string]string{
				TestWaypoint1LabelKey: TestWaypointID1,
				TestWaypoint2LabelKey: TestWaypointID2,
				TestWaypoint3LabelKey: TestWaypointID3,
			},
			absentLabels: []string{"crusoe.ai/waypoint.4.id"},
		},
		{
			name:        "duplicate waypoints keep contiguous numbering",
			waypointIDs: []string{TestWaypointID1, TestWaypointID1},
			expectedLabels: map[string]string{
				TestWaypoint1LabelKey: TestWaypointID1,
				TestWaypoint2LabelKey: TestWaypointID1,
			},
			absentLabels: []string{TestWaypoint3LabelKey},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockClient := mock_client.NewMockApiClient(ctrl)
			instanceService := instances.NewCrusoeInstances(mockClient)

			mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(&v1alpha5.InstanceV1Alpha5{
				Id: TESTInstanceID,
				NetworkInterfaces: []v1alpha5.NetworkInterface{
					{
						Ips: []v1alpha5.IpAddresses{
							{
								PrivateIpv4: &v1alpha5.PrivateIpv4Address{Address: TestPrivateIPv4},
								PublicIpv4:  &v1alpha5.PublicIpv4Address{Address: TestPublicIPv4},
							},
						},
					},
				},
				Name:        TESTNodeName,
				Location:    TestLocation,
				UnitId:      test.unitID,
				WaypointIds: test.waypointIDs,
			}, nil, nil)

			node := &v1.Node{
				Spec: v1.NodeSpec{
					ProviderID: ProviderIDPrefix + TESTInstanceID,
				},
			}

			metadata, err := instanceService.InstanceMetadata(context.Background(), node)
			require.NoError(t, err)
			require.NotNil(t, metadata)

			for key, expectedValue := range test.expectedLabels {
				require.Equal(t, expectedValue, metadata.AdditionalLabels[key], "label %s", key)
				require.LessOrEqual(t, len(metadata.AdditionalLabels[key]), 63, "label %s exceeds value limit", key)
			}
			for _, key := range test.absentLabels {
				require.NotContains(t, metadata.AdditionalLabels, key)
			}
		})
	}
}

func TestRefreshLabels(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		instance *v1alpha5.InstanceV1Alpha5
		err      error
		want     map[string]string
	}{
		{
			name: "only state, unit and waypoint labels",
			instance: &v1alpha5.InstanceV1Alpha5{
				Id:          TESTInstanceID,
				State:       "STATE_RUNNING",
				PodId:       "pod-a",
				UnitId:      TestUnitID,
				WaypointIds: []string{TestWaypointID1},
			},
			want: map[string]string{
				instances.InstanceStateLabel:           "STATE_RUNNING",
				instances.UnitIDLabel:                  TestUnitID,
				instances.WaypointLabelPrefix + "1.id": TestWaypointID1,
			},
		},
		{
			name:     "empty state is omitted",
			instance: &v1alpha5.InstanceV1Alpha5{Id: TESTInstanceID},
			want:     map[string]string{},
		},
		{
			name: "API error is returned",
			err:  client.ErrInstanceNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockClient := mock_client.NewMockApiClient(ctrl)
			instanceService := instances.NewCrusoeInstances(mockClient)
			mockClient.EXPECT().GetInstanceByID(gomock.Any(), TESTInstanceID).Return(test.instance, nil, test.err)

			node := &v1.Node{Spec: v1.NodeSpec{ProviderID: ProviderIDPrefix + TESTInstanceID}}
			labels, err := instanceService.RefreshLabels(context.Background(), node)
			if test.err != nil {
				require.ErrorIs(t, err, test.err)

				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, labels)
		})
	}
}
