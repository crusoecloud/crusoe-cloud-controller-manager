package node

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crusoecloud/crusoe-cloud-controller-manager/internal/instances"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	coreinformers "k8s.io/client-go/informers/core/v1"
	clientset "k8s.io/client-go/kubernetes"
	v1lister "k8s.io/client-go/listers/core/v1"
	cloudproviderapi "k8s.io/cloud-provider/api"
	"k8s.io/klog/v2"
)

// labelRefreshPeriod is how often every initialized node is compared against Crusoe Cloud.
//
// ponytail: one GetInstanceByID per node per period, switch to a single project-wide
// ListInstances per period if large clusters make this noticeable on the API.
const labelRefreshPeriod = 5 * time.Minute

// LabelSource returns the labels a node should carry, see instances.RefreshLabels.
type LabelSource func(ctx context.Context, node *v1.Node) (map[string]string, error)

// LabelController keeps the node labels that can change, or only become known, after a node
// is initialized in sync with Crusoe Cloud. The upstream cloud node controller applies
// AdditionalLabels once, while the node carries the uninitialized taint, and never again.
type LabelController struct {
	kubeClient  clientset.Interface
	nodeLister  v1lister.NodeLister
	labelSource LabelSource
}

func NewLabelController(
	nodeInformer coreinformers.NodeInformer,
	kubeClient clientset.Interface,
	labelSource LabelSource,
) *LabelController {
	return &LabelController{
		kubeClient:  kubeClient,
		nodeLister:  nodeInformer.Lister(),
		labelSource: labelSource,
	}
}

// Run blocks until ctx is done, so it should be called via a goroutine.
func (c *LabelController) Run(ctx context.Context) {
	defer utilruntime.HandleCrash()
	wait.UntilWithContext(ctx, c.RefreshNodes, labelRefreshPeriod)
}

// RefreshNodes patches every initialized node whose labels differ from Crusoe Cloud. Nodes that
// still carry the uninitialized taint are left to the upstream cloud node controller.
func (c *LabelController) RefreshNodes(ctx context.Context) {
	nodes, err := c.nodeLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("error listing nodes from cache: %s", err)

		return
	}

	for _, node := range nodes {
		if slices.ContainsFunc(node.Spec.Taints, func(taint v1.Taint) bool {
			return taint.Key == cloudproviderapi.TaintExternalCloudProvider
		}) {

			continue
		}
		if err := c.refreshNode(ctx, node); err != nil {
			klog.Errorf("failed to refresh labels on node %s: %v", node.Name, err)
		}
	}
}

func (c *LabelController) refreshNode(ctx context.Context, node *v1.Node) error {
	desired, err := c.labelSource(ctx, node)
	if err != nil {
		return err
	}
	patch := labelPatch(node.Labels, desired)
	if len(patch) == 0 {
		return nil
	}
	data, err := json.Marshal(map[string]any{"metadata": map[string]any{"labels": patch}})
	if err != nil {
		return fmt.Errorf("failed to marshal label patch: %w", err)
	}
	if _, err := c.kubeClient.CoreV1().Nodes().Patch(ctx, node.Name, types.MergePatchType, data,
		metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("failed to patch node labels: %w", err)
	}
	klog.Infof("refreshed labels on node %s: %v", node.Name, patch)

	return nil
}

// labelPatch returns the merge patch label map that moves current to desired, with a nil value
// deleting a label. A label absent from desired is kept, since an empty API field means "not
// known yet". Waypoints are the exception: a non-empty desired set is authoritative, so higher
// indexes left over from a previous cabling are deleted.
func labelPatch(current, desired map[string]string) map[string]any {
	patch := make(map[string]any)
	hasWaypoints := false
	for key, value := range desired {
		hasWaypoints = hasWaypoints || strings.HasPrefix(key, instances.WaypointLabelPrefix)
		if current[key] != value {
			patch[key] = value
		}
	}
	for key := range current {
		if _, ok := desired[key]; !ok && hasWaypoints && strings.HasPrefix(key, instances.WaypointLabelPrefix) {
			patch[key] = nil
		}
	}

	return patch
}
