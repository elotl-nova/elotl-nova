// Copyright The Nova Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

package nova

import (
	"context"
	"sort"
	"testing"
	"time"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	appsv1listers "k8s.io/client-go/listers/apps/v1"
	corev1listers "k8s.io/client-go/listers/core/v1"
	cache "k8s.io/client-go/tools/cache"

	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// fakeNodeLister creates a NodeLister backed by an in-memory indexer for testing.
func fakeNodeLister(nodes ...*corev1.Node) corev1listers.NodeLister {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, node := range nodes {
		if err := indexer.Add(node); err != nil {
			panic(err)
		}
	}
	return corev1listers.NewNodeLister(indexer)
}

// fakeDeploymentLister creates a DeploymentLister backed by an in-memory indexer for testing.
func fakeDeploymentLister(deployments ...*appsv1.Deployment) appsv1listers.DeploymentLister {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, d := range deployments {
		if err := indexer.Add(d); err != nil {
			panic(err)
		}
	}
	return appsv1listers.NewDeploymentLister(indexer)
}

// fakePodLister creates a PodLister backed by an in-memory indexer for testing.
func fakePodLister(pods ...*corev1.Pod) corev1listers.PodLister {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, pod := range pods {
		if err := indexer.Add(pod); err != nil {
			panic(err)
		}
	}
	return corev1listers.NewPodLister(indexer)
}

func TestClusterController_Reconcile(t *testing.T) {
	// Initialize concurrency limiters for this test
	Initialize(context.Background())
	defer Shutdown()

	// Reset the throttle map to avoid cross-test interference.
	lastFullReconcileTime.Range(func(k, _ any) bool { lastFullReconcileTime.Delete(k); return true })

	clusterName := "existingCluster"

	// Create a new scheme for this test to avoid concurrent map access
	scheme := runtime.NewScheme()
	assert.NoError(t, clientgoscheme.AddToScheme(scheme))
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClientCP := runtimefake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&clusterv1alpha1.Cluster{}).Build()

	// Create the cluster in the fake client
	cluster := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              clusterName,
			KubernetesVersion: "v1.33",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterName,
		},
	}
	assert.NoError(t, fakeClientCP.Create(context.TODO(), cluster))

	assert.Equal(t, 0, len(cluster.Status.Conditions))

	period := 10 * time.Millisecond
	ctx, cancel := context.WithDeadline(context.TODO(), time.Now().Add(period+time.Second))
	defer cancel()
	workloadClient := newWorkloadPlaneClientWithMasterNode()
	controlPlaneClusterClient := newControlPlaneWithTestCluster(clusterName)
	nodeLister := fakeNodeLister(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "master"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10"),
				corev1.ResourceMemory: resource.MustParse("20Gi"),
			},
		},
	})
	podLister := fakePodLister()
	deploymentLister := fakeDeploymentLister()
	c := &ClusterController{
		ControlPlaneClusterClient: controlPlaneClusterClient,
		WorkloadClusterClient:     workloadClient,
		CPClient:                  fakeClientCP,
		ClusterName:               clusterName,
		NamespacesExcludeActive:   nil,
		Period:                    period,
		NodeLister:                nodeLister,
		PodLister:                 podLister,
		DeploymentLister:          deploymentLister,
	}
	result, err := c.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: clusterName}})
	require.NoError(t, err)
	assert.Equal(t, period, result.RequeueAfter)
	// Reconcile submits the actual status update async via ReadinessLimiter;
	// wait for it to land before asserting.
	ReadinessLimiter.Wait()

	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{Name: clusterName}, cluster)
	assert.NoError(t, err)
	assert.NotNil(t, cluster)

	assert.Equal(t, 2, len(cluster.Status.Conditions))

	condition := &cluster.Status.Conditions[0]
	assert.NotEmpty(t, condition.LastHeartbeatTime)
	assert.True(
		t,
		!condition.LastHeartbeatTime.Before(&condition.LastTransitionTime),
		"condition.LastHeartbeatTime %s should not be before condition.LastTransitionTime %s",
		condition.LastHeartbeatTime, condition.LastTransitionTime,
	)
}

func TestEnsureReadyCondition(t *testing.T) {
	clusterName := "existingCluster"

	// Create a new scheme for this test to avoid concurrent map access
	scheme := runtime.NewScheme()
	assert.NoError(t, clientgoscheme.AddToScheme(scheme))
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClientCP := runtimefake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&clusterv1alpha1.Cluster{}).Build()

	// Create the cluster in the fake client
	cluster := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              clusterName,
			KubernetesVersion: "v1.33",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterName,
		},
	}
	assert.NoError(t, fakeClientCP.Create(context.TODO(), cluster))

	assert.Equal(t, 0, len(cluster.Status.Conditions))
	workloadClient := newWorkloadPlaneClientWithMasterNode()
	controlPlaneClusterClient := newControlPlaneWithTestCluster(clusterName)
	nodeLister := fakeNodeLister(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "master"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10"),
				corev1.ResourceMemory: resource.MustParse("20Gi"),
			},
		},
	})
	podLister := fakePodLister()
	deploymentLister := fakeDeploymentLister()

	EnsureReadyCondition(context.TODO(), controlPlaneClusterClient, workloadClient, fakeClientCP, clusterName, nil, nodeLister, podLister, deploymentLister)

	err := fakeClientCP.Get(context.TODO(), types.NamespacedName{Name: clusterName}, cluster)
	assert.NoError(t, err)
	assert.NotNil(t, cluster)

	assert.Equal(t, cluster.Status.Conditions[0].Type, clusterv1alpha1.ClusterReady)
}

func TestEnsureReadyCondition_HeartbeatPatch(t *testing.T) {
	clusterName := "existingCluster"

	// Reset the throttle map to avoid cross-test interference.
	lastFullReconcileTime.Range(func(k, _ any) bool { lastFullReconcileTime.Delete(k); return true })
	defer lastFullReconcileTime.Range(func(k, _ any) bool { lastFullReconcileTime.Delete(k); return true })

	scheme := runtime.NewScheme()
	assert.NoError(t, clientgoscheme.AddToScheme(scheme))
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClientCP := runtimefake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&clusterv1alpha1.Cluster{}).Build()

	cluster := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              clusterName,
			KubernetesVersion: "v1.33",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterName,
		},
	}
	assert.NoError(t, fakeClientCP.Create(context.TODO(), cluster))

	workloadClient := newWorkloadPlaneClientWithMasterNode()
	controlPlaneClusterClient := newControlPlaneWithTestCluster(clusterName)
	nodeLister := fakeNodeLister(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "master"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10"),
				corev1.ResourceMemory: resource.MustParse("20Gi"),
			},
		},
	})
	podLister := fakePodLister()
	deploymentLister := fakeDeploymentLister()

	// Pre-set lastFullReconcileTime to now so the first call is heartbeat-only
	// (needsFullReconcile = false because time.Since(now) < fullReconcileInterval).
	lastFullReconcileTime.Store(clusterName, time.Now())

	// First call: heartbeat-only (needsFullReconcile=false). Should use Patch, not Update.
	EnsureReadyCondition(context.TODO(), controlPlaneClusterClient, workloadClient, fakeClientCP, clusterName, nil, nodeLister, podLister, deploymentLister)

	err := fakeClientCP.Get(context.TODO(), types.NamespacedName{Name: clusterName}, cluster)
	assert.NoError(t, err)
	assert.NotNil(t, cluster)
	assert.Equal(t, clusterv1alpha1.ClusterReady, cluster.Status.Conditions[0].Type)
	assert.Equal(t, metav1.ConditionTrue, cluster.Status.Conditions[0].Status)
	assert.False(t, cluster.Status.LastUpdateTime.IsZero(), "LastUpdateTime should be set")

	// Verify that the cluster status was patched (not fully replaced) by
	// checking that resource fields are NOT populated — a heartbeat-only
	// patch should not trigger reportClusterNodesResourcesAndTaints.
	assert.Nil(t, cluster.Status.AvailableResources, "heartbeat-only should not populate AvailableResources")
}

func TestEnsureReadyCondition_FullReconcile(t *testing.T) {
	clusterName := "existingCluster"

	// Reset the throttle map and force a full reconcile on the first call.
	lastFullReconcileTime.Range(func(k, _ any) bool { lastFullReconcileTime.Delete(k); return true })
	defer lastFullReconcileTime.Range(func(k, _ any) bool { lastFullReconcileTime.Delete(k); return true })

	scheme := runtime.NewScheme()
	assert.NoError(t, clientgoscheme.AddToScheme(scheme))
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClientCP := runtimefake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&clusterv1alpha1.Cluster{}).Build()

	cluster := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              clusterName,
			KubernetesVersion: "v1.33",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterName,
		},
	}
	assert.NoError(t, fakeClientCP.Create(context.TODO(), cluster))

	workloadClient := newWorkloadPlaneClientWithMasterNode()
	controlPlaneClusterClient := newControlPlaneWithTestCluster(clusterName)
	nodeLister := fakeNodeLister(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "master"},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10"),
				corev1.ResourceMemory: resource.MustParse("20Gi"),
			},
		},
	})
	podLister := fakePodLister()
	deploymentLister := fakeDeploymentLister()

	// Force a full reconcile by setting lastFullReconcileTime to zero.
	// This causes needsFullReconcile to be true, which uses Status().Update().
	lastFullReconcileTime.Store(clusterName, time.Time{})

	EnsureReadyCondition(context.TODO(), controlPlaneClusterClient, workloadClient, fakeClientCP, clusterName, nil, nodeLister, podLister, deploymentLister)

	err := fakeClientCP.Get(context.TODO(), types.NamespacedName{Name: clusterName}, cluster)
	assert.NoError(t, err)
	assert.NotNil(t, cluster)
	assert.Equal(t, clusterv1alpha1.ClusterReady, cluster.Status.Conditions[0].Type)
	assert.Equal(t, metav1.ConditionTrue, cluster.Status.Conditions[0].Status)
	assert.False(t, cluster.Status.LastUpdateTime.IsZero(), "LastUpdateTime should be set")

	// Verify that the full reconcile populated resource fields.
	assert.NotNil(t, cluster.Status.AvailableResources, "full reconcile should populate AvailableResources")
}

func TestDistributePodsByNode(t *testing.T) {
	makeNode := func(name string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name},
		}
	}
	makePod := func(name, nodeName string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       corev1.PodSpec{NodeName: nodeName},
			Status:     corev1.PodStatus{Phase: phase},
		}
	}

	cases := []struct {
		name     string
		pods     []*corev1.Pod
		nodes    []*corev1.Node
		expected map[string][]string // node name -> sorted pod names
	}{
		{
			name:     "empty pods and nodes",
			pods:     nil,
			nodes:    nil,
			expected: map[string][]string{},
		},
		{
			name:     "nodes with no pods",
			pods:     nil,
			nodes:    []*corev1.Node{makeNode("node-a"), makeNode("node-b")},
			expected: map[string][]string{},
		},
		{
			name:     "pod with empty NodeName is excluded",
			pods:     []*corev1.Pod{makePod("pod-1", "", corev1.PodRunning)},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{},
		},
		{
			name:     "pod on unknown node is excluded",
			pods:     []*corev1.Pod{makePod("pod-1", "unknown-node", corev1.PodRunning)},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{},
		},
		{
			name: "terminated pods are excluded (Succeeded)",
			pods: []*corev1.Pod{
				makePod("pod-done", "node-a", corev1.PodSucceeded),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{},
		},
		{
			name: "terminated pods are excluded (Failed)",
			pods: []*corev1.Pod{
				makePod("pod-failed", "node-a", corev1.PodFailed),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{},
		},
		{
			name: "Pending pod with NodeName is included (bound)",
			pods: []*corev1.Pod{
				makePod("pod-pending", "node-a", corev1.PodPending),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{"node-a": {"pod-pending"}},
		},
		{
			name: "Running pod is included",
			pods: []*corev1.Pod{
				makePod("pod-run", "node-a", corev1.PodRunning),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{"node-a": {"pod-run"}},
		},
		{
			name: "Unknown phase pod is included",
			pods: []*corev1.Pod{
				makePod("pod-unk", "node-a", corev1.PodUnknown),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{"node-a": {"pod-unk"}},
		},
		{
			name: "multiple pods on same node are grouped",
			pods: []*corev1.Pod{
				makePod("pod-1", "node-a", corev1.PodRunning),
				makePod("pod-2", "node-a", corev1.PodRunning),
				makePod("pod-3", "node-a", corev1.PodPending),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{"node-a": {"pod-1", "pod-2", "pod-3"}},
		},
		{
			name: "pods distributed across multiple nodes",
			pods: []*corev1.Pod{
				makePod("pod-a1", "node-a", corev1.PodRunning),
				makePod("pod-b1", "node-b", corev1.PodRunning),
				makePod("pod-b2", "node-b", corev1.PodPending),
			},
			nodes:    []*corev1.Node{makeNode("node-a"), makeNode("node-b")},
			expected: map[string][]string{"node-a": {"pod-a1"}, "node-b": {"pod-b1", "pod-b2"}},
		},
		{
			name: "mix of included and excluded pods",
			pods: []*corev1.Pod{
				makePod("pod-run", "node-a", corev1.PodRunning),
				makePod("pod-done", "node-a", corev1.PodSucceeded),
				makePod("pod-fail", "node-a", corev1.PodFailed),
				makePod("pod-empty", "", corev1.PodRunning),
				makePod("pod-unknown-node", "node-c", corev1.PodRunning),
			},
			nodes:    []*corev1.Node{makeNode("node-a")},
			expected: map[string][]string{"node-a": {"pod-run"}},
		},
		{
			name: "node with no matching pods has no entry",
			pods: []*corev1.Pod{
				makePod("pod-b1", "node-b", corev1.PodRunning),
			},
			nodes:    []*corev1.Node{makeNode("node-a"), makeNode("node-b")},
			expected: map[string][]string{"node-b": {"pod-b1"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := distributePodsByNode(tc.pods, tc.nodes)

			// Convert result to sorted pod name slices for deterministic comparison.
			resultNames := make(map[string][]string, len(result))
			for node, pods := range result {
				names := make([]string, len(pods))
				for i, p := range pods {
					names[i] = p.Name
				}
				sort.Strings(names)
				resultNames[node] = names
			}

			require.Equal(t, len(tc.expected), len(resultNames), "node count mismatch")
			for node, expectedPods := range tc.expected {
				assert.Equal(t, expectedPods, resultNames[node], "pods for node %s", node)
			}
		})
	}
}
