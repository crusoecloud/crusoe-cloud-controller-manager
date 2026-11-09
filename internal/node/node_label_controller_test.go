package node_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/instances"
	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/node"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	cloudproviderapi "k8s.io/cloud-provider/api"
)

const (
	testRunningState = "STATE_RUNNING"
	testUnitID       = "unit-a"
	hostnameLabel    = "kubernetes.io/hostname"
	waypoint1        = instances.WaypointLabelPrefix + "1.id"
	waypoint2        = instances.WaypointLabelPrefix + "2.id"
)

func newLabelTestNode(name string, labels map[string]string, uninitialized bool) *v1.Node {
	n := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	if uninitialized {
		n.Spec.Taints = []v1.Taint{{Key: cloudproviderapi.TaintExternalCloudProvider, Effect: v1.TaintEffectNoSchedule}}
	}

	return n
}

func newLabelTestController(
	t *testing.T, source node.LabelSource, nodes ...*v1.Node,
) (*node.LabelController, *fake.Clientset) {
	t.Helper()
	kubeClient := fake.NewClientset()
	nodeInformer := informers.NewSharedInformerFactory(kubeClient, 0).Core().V1().Nodes()
	for _, n := range nodes {
		require.NoError(t, nodeInformer.Informer().GetIndexer().Add(n))
		_, err := kubeClient.CoreV1().Nodes().Create(context.Background(), n, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	kubeClient.ClearActions()

	return node.NewLabelController(nodeInformer, kubeClient, source), kubeClient
}

func nodeLabels(t *testing.T, kubeClient *fake.Clientset, name string) map[string]string {
	t.Helper()
	n, err := kubeClient.CoreV1().Nodes().Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err)

	return n.Labels
}

func TestLabelControllerRefreshNodes(t *testing.T) {
	t.Parallel()
	running := map[string]string{instances.InstanceStateLabel: testRunningState}
	tests := []struct {
		name          string
		current       map[string]string
		desired       map[string]string
		uninitialized bool
		want          map[string]string
	}{
		{
			name:    "unit id served empty at init is added once it arrives",
			current: map[string]string{hostnameLabel: "n1", instances.InstanceStateLabel: testRunningState},
			desired: map[string]string{instances.InstanceStateLabel: testRunningState, instances.UnitIDLabel: testUnitID},
			want: map[string]string{
				hostnameLabel: "n1", instances.InstanceStateLabel: testRunningState, instances.UnitIDLabel: testUnitID,
			},
		},
		{
			name:    "instance state change is applied",
			current: running,
			desired: map[string]string{instances.InstanceStateLabel: "STATE_SHUTOFF"},
			want:    map[string]string{instances.InstanceStateLabel: "STATE_SHUTOFF"},
		},
		{
			name:    "label missing from the API response is kept without a patch",
			current: map[string]string{instances.InstanceStateLabel: testRunningState, instances.UnitIDLabel: testUnitID},
			desired: running,
			want:    map[string]string{instances.InstanceStateLabel: testRunningState, instances.UnitIDLabel: testUnitID},
		},
		{
			name:    "stale higher waypoint is removed when the set shrinks",
			current: map[string]string{hostnameLabel: "n1", waypoint1: "wp-a", waypoint2: "wp-b"},
			desired: map[string]string{waypoint1: "wp-c"},
			want:    map[string]string{hostnameLabel: "n1", waypoint1: "wp-c"},
		},
		{
			name:          "uninitialized node is left to the cloud node controller",
			current:       running,
			desired:       map[string]string{instances.UnitIDLabel: testUnitID},
			uninitialized: true,
			want:          running,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source := func(_ context.Context, _ *v1.Node) (map[string]string, error) { return test.desired, nil }
			controller, kubeClient := newLabelTestController(t, source,
				newLabelTestNode("n1", maps.Clone(test.current), test.uninitialized))

			controller.RefreshNodes(context.Background())

			require.Equal(t, !maps.Equal(test.current, test.want), len(kubeClient.Actions()) > 0, "patch issued")
			require.Equal(t, test.want, nodeLabels(t, kubeClient, "n1"))
		})
	}
}

func TestLabelControllerErrorDoesNotStopOtherNodes(t *testing.T) {
	t.Parallel()
	source := func(_ context.Context, n *v1.Node) (map[string]string, error) {
		if n.Name == "broken" {
			return nil, errors.New("instance not found")
		}

		return map[string]string{instances.UnitIDLabel: testUnitID}, nil
	}
	controller, kubeClient := newLabelTestController(t, source,
		newLabelTestNode("broken", nil, false), newLabelTestNode("healthy", nil, false))

	controller.RefreshNodes(context.Background())

	require.Empty(t, nodeLabels(t, kubeClient, "broken"))
	require.Equal(t, map[string]string{instances.UnitIDLabel: testUnitID}, nodeLabels(t, kubeClient, "healthy"))
}
