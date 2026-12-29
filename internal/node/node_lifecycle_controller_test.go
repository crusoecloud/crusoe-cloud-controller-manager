package node_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	crusoeapi "github.com/crusoecloud/client-go/swagger/v1alpha5"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/client"
	mock_client "github.com/crusoecloud/crusoe-cloud-controller-manager/internal/client/mock"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/instances"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/node"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	coreinformers "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/kubernetes/fake"
	cloudprovider "k8s.io/cloud-provider"
	cloudproviderapi "k8s.io/cloud-provider/api"
	clocktesting "k8s.io/utils/clock/testing"
)

type fakeCloudProvider struct {
	instances   cloudprovider.Instances
	instancesV2 cloudprovider.InstancesV2
}

func (f *fakeCloudProvider) Initialize(_ cloudprovider.ControllerClientBuilder, _ <-chan struct{}) {}

func (f *fakeCloudProvider) LoadBalancer() (cloudprovider.LoadBalancer, bool) {
	return nil, false
}

func (f *fakeCloudProvider) Instances() (cloudprovider.Instances, bool) {
	return f.instances, f.instances != nil
}

func (f *fakeCloudProvider) InstancesV2() (cloudprovider.InstancesV2, bool) {
	return f.instancesV2, f.instancesV2 != nil
}

func (f *fakeCloudProvider) Zones() (cloudprovider.Zones, bool) {
	return nil, false
}

func (f *fakeCloudProvider) Clusters() (cloudprovider.Clusters, bool) {
	return nil, false
}

func (f *fakeCloudProvider) Routes() (cloudprovider.Routes, bool) {
	return nil, false
}

func (f *fakeCloudProvider) ProviderName() string {
	return "crusoe"
}

func (f *fakeCloudProvider) HasClusterID() bool {
	return true
}

const (
	testLifecycleNodeName    = "node-lifecycle-1"
	testLifecycleInstanceID  = "inst-lifecycle-1"
	testLifecycleProviderID  = instances.ProviderPrefix + testLifecycleInstanceID
	testLifecycleVolumeAttID = "va-lifecycle-1"
)

func newLifecycleNotReadyNode() *v1.Node {
	return &v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: testLifecycleNodeName},
		Spec:       v1.NodeSpec{ProviderID: testLifecycleProviderID},
		Status: v1.NodeStatus{
			Conditions: []v1.NodeCondition{
				{
					Type:   v1.NodeReady,
					Status: v1.ConditionFalse,
				},
			},
		},
	}
}

func newLifecycleReadyNodeWithTaint(name, providerID string) *v1.Node {
	return &v1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1.NodeSpec{
			ProviderID: providerID,
			Taints: []v1.Taint{
				{
					Key:    cloudproviderapi.TaintNodeShutdown,
					Effect: v1.TaintEffectNoSchedule,
				},
			},
		},
		Status: v1.NodeStatus{
			Conditions: []v1.NodeCondition{
				{
					Type:   v1.NodeReady,
					Status: v1.ConditionTrue,
				},
			},
		},
	}
}

func newLifecycleVolumeAttachment(name, nodeName string) *storagev1.VolumeAttachment {
	return &storagev1.VolumeAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: storagev1.VolumeAttachmentSpec{
			Attacher: "test-attacher",
			NodeName: nodeName,
			Source: storagev1.VolumeAttachmentSource{
				PersistentVolumeName: &name,
			},
		},
	}
}

func setupLifecycleController(
	t *testing.T,
	mockClient client.APIClient,
	fakeClock *clocktesting.FakeClock,
	nodes []*v1.Node,
	volumeAttachments []*storagev1.VolumeAttachment,
) (*node.CloudNodeLifecycleController, *fake.Clientset, coreinformers.NodeInformer) {
	t.Helper()
	kubeClient := fake.NewClientset()
	informerFactory := informers.NewSharedInformerFactory(kubeClient, 0)
	nodeInformer := informerFactory.Core().V1().Nodes()

	for _, n := range nodes {
		require.NoError(t, nodeInformer.Informer().GetIndexer().Add(n))
		_, err := kubeClient.CoreV1().Nodes().Create(context.Background(), n, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	for _, va := range volumeAttachments {
		_, err := kubeClient.StorageV1().VolumeAttachments().Create(context.Background(), va, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	instService := instances.NewCrusoeInstancesWithClock(mockClient, fakeClock.Now)
	cloud := &fakeCloudProvider{
		instances:   instService,
		instancesV2: instService,
	}

	ctrl, err := node.NewCloudNodeLifecycleControllerWithClock(
		nodeInformer,
		kubeClient,
		cloud,
		5*time.Second,
		fakeClock,
	)
	require.NoError(t, err)

	return ctrl, kubeClient, nodeInformer
}

func updateLifecycleNodeReadyStatus(
	t *testing.T,
	kubeClient *fake.Clientset,
	nodeInformer coreinformers.NodeInformer,
	baseNode *v1.Node,
	readyStatus v1.ConditionStatus,
) {
	t.Helper()
	updated := baseNode.DeepCopy()
	updated.Status.Conditions[0].Status = readyStatus
	require.NoError(t, nodeInformer.Informer().GetIndexer().Update(updated))
	_, err := kubeClient.CoreV1().Nodes().UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func TestMonitorNodes_APIOutageDoesNotDeleteNodeOrVolumeAttachment(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	now := time.Now()
	fakeClock := clocktesting.NewFakeClock(now)
	mockClient := mock_client.NewMockApiClient(ctrl)

	// API returns connection error on any attempt
	apiErr := errors.New("dial tcp: connection refused")
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), testLifecycleInstanceID).Return(
		nil, nil, apiErr).AnyTimes()

	n := newLifecycleNotReadyNode()
	va := newLifecycleVolumeAttachment(testLifecycleVolumeAttID, testLifecycleNodeName)

	controller, kubeClient, _ := setupLifecycleController(
		t, mockClient, fakeClock, []*v1.Node{n}, []*storagev1.VolumeAttachment{va},
	)

	// Simulate periodic MonitorNodes passes spanning 5 minutes (well beyond 2 minute grace period)
	for step := range 10 {
		controller.MonitorNodes(context.Background())
		fakeClock.Step(30 * time.Second)
		_ = step
	}

	// Verify Node is NOT deleted
	nodeObj, err := kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.NoError(t, err, "node must survive API outage")
	assert.Equal(t, testLifecycleNodeName, nodeObj.Name)

	// Verify VolumeAttachment is NOT deleted
	vaObj, err := kubeClient.StorageV1().VolumeAttachments().Get(
		context.Background(), testLifecycleVolumeAttID, metav1.GetOptions{},
	)
	require.NoError(t, err, "volume attachment must survive API outage")
	assert.Equal(t, testLifecycleVolumeAttID, vaObj.Name)
}

func TestMonitorNodes_PerNodeBackoffOnAPIError(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	now := time.Now()
	fakeClock := clocktesting.NewFakeClock(now)
	mockClient := mock_client.NewMockApiClient(ctrl)

	apiErr := errors.New("server error 500")
	// Pass 1: API called and fails
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), testLifecycleInstanceID).Return(
		nil, &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody}, apiErr).Times(1)

	n := newLifecycleNotReadyNode()
	controller, _, _ := setupLifecycleController(t, mockClient, fakeClock, []*v1.Node{n}, nil)

	// Pass 1: triggers API error and puts node in backoff
	controller.MonitorNodes(context.Background())

	// Pass 2: immediately (0s elapsed), node is in backoff -> mock must NOT be called
	controller.MonitorNodes(context.Background())

	// Advance clock past initial backoff (5s)
	fakeClock.Step(6 * time.Second)

	// Pass 3: backoff expired -> API called for existence check AND shutdown check
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), testLifecycleInstanceID).Return(&crusoeapi.InstanceV1Alpha5{
		Id:    testLifecycleInstanceID,
		State: "STATE_RUNNING",
	}, nil, nil).Times(2)

	controller.MonitorNodes(context.Background())
}

func TestMonitorNodes_ConfirmedNotFoundDeletedAfterGracePeriod(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	now := time.Now()
	fakeClock := clocktesting.NewFakeClock(now)
	mockClient := mock_client.NewMockApiClient(ctrl)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), testLifecycleInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound).AnyTimes()

	n := newLifecycleNotReadyNode()
	va := newLifecycleVolumeAttachment(testLifecycleVolumeAttID, testLifecycleNodeName)

	controller, kubeClient, _ := setupLifecycleController(
		t, mockClient, fakeClock, []*v1.Node{n}, []*storagev1.VolumeAttachment{va},
	)

	// At T=0: instance missing, but in grace period -> surviving
	controller.MonitorNodes(context.Background())

	_, err := kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.NoError(t, err)

	// At T=1m: still in grace period -> surviving
	fakeClock.Step(1 * time.Minute)
	controller.MonitorNodes(context.Background())

	_, err = kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.NoError(t, err)

	// At T=2m1s: grace period expired -> deleted!
	fakeClock.Step(61 * time.Second)
	controller.MonitorNodes(context.Background())

	_, err = kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "node must be deleted after grace period")

	_, err = kubeClient.StorageV1().VolumeAttachments().Get(
		context.Background(), testLifecycleVolumeAttID, metav1.GetOptions{},
	)
	require.True(t, apierrors.IsNotFound(err), "volume attachment must be deleted after grace period")
}

func TestMonitorNodes_ReadyNodeRemovesShutdownTaint(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	fakeClock := clocktesting.NewFakeClock(time.Now())
	mockClient := mock_client.NewMockApiClient(ctrl)

	// Crusoe API should NOT be called for Ready nodes
	n := newLifecycleReadyNodeWithTaint(testLifecycleNodeName, testLifecycleProviderID)
	controller, kubeClient, _ := setupLifecycleController(t, mockClient, fakeClock, []*v1.Node{n}, nil)

	controller.MonitorNodes(context.Background())

	nodeObj, err := kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.NoError(t, err)

	for _, taint := range nodeObj.Spec.Taints {
		assert.NotEqual(t, cloudproviderapi.TaintNodeShutdown, taint.Key, "shutdown taint must be removed on Ready node")
	}
}

func TestMonitorNodes_ReadyNodeResetsNotFoundGracePeriod(t *testing.T) {
	t.Parallel()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	fakeClock := clocktesting.NewFakeClock(time.Now())
	mockClient := mock_client.NewMockApiClient(ctrl)

	notReadyNode := newLifecycleNotReadyNode()
	va := newLifecycleVolumeAttachment(testLifecycleVolumeAttID, testLifecycleNodeName)
	controller, kubeClient, nodeInformer := setupLifecycleController(
		t, mockClient, fakeClock, []*v1.Node{notReadyNode}, []*storagev1.VolumeAttachment{va},
	)

	// T=0: NotReady node gets a transient ErrInstanceNotFound -> starts grace period, survives
	mockClient.EXPECT().GetInstanceByID(gomock.Any(), testLifecycleInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound).Times(2)
	controller.MonitorNodes(context.Background())

	// T=30s: Node becomes Ready -> MonitorNodes clears cached not-found timestamp (no API calls)
	fakeClock.Step(30 * time.Second)
	updateLifecycleNodeReadyStatus(t, kubeClient, nodeInformer, notReadyNode, v1.ConditionTrue)
	controller.MonitorNodes(context.Background())

	// T=1h30s: Hours later, node goes NotReady and gets a single ErrInstanceNotFound.
	// Must get a fresh 2-minute grace period rather than deleting immediately.
	fakeClock.Step(1 * time.Hour)
	updateLifecycleNodeReadyStatus(t, kubeClient, nodeInformer, notReadyNode, v1.ConditionFalse)

	mockClient.EXPECT().GetInstanceByID(gomock.Any(), testLifecycleInstanceID).Return(
		nil, nil, client.ErrInstanceNotFound).AnyTimes()
	controller.MonitorNodes(context.Background())

	_, err := kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.NoError(t, err, "node must receive a fresh grace period after having been Ready")

	// T=1h30s + 2m1s: Fresh grace period expires -> Node and VolumeAttachment are deleted
	fakeClock.Step(121 * time.Second)
	controller.MonitorNodes(context.Background())

	_, err = kubeClient.CoreV1().Nodes().Get(context.Background(), testLifecycleNodeName, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "node must be deleted once fresh grace period elapses")
	_, err = kubeClient.StorageV1().VolumeAttachments().Get(
		context.Background(), testLifecycleVolumeAttID, metav1.GetOptions{},
	)
	require.True(t, apierrors.IsNotFound(err), "volume attachment must be deleted once fresh grace period elapses")
}
