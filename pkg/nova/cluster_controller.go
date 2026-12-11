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
	"fmt"
	"iter"
	"sync"
	"time"

	v1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	appsv1listers "k8s.io/client-go/listers/apps/v1"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// lastFullReconcileTime tracks the last time the expensive work (node/pod/GPU
// listing, idle status) was performed per cluster. This allows the heartbeat to
// update every cycle while throttling the expensive operations.
// Stored as map[string]time.Time via sync.Map.
var lastFullReconcileTime sync.Map

// InvalidateFullReconcile resets the throttle for clusterName so the next
// reconcile tick performs a full reconcile immediately. Call this when a node
// change (taint, label, capacity) is detected via the node informer so that
// the Cluster status reflects the change within one tick period rather than
// waiting up to fullReconcileInterval.
func InvalidateFullReconcile(clusterName string) {
	lastFullReconcileTime.Delete(clusterName)
}

// fullReconcileInterval is how often the expensive reconcile work (node/pod
// listing, GPU queries, idle status) runs per cluster. The heartbeat always
// updates every cycle regardless of this interval.
const fullReconcileInterval = 30 * time.Second

// ClusterController reports this agent's own Cluster status (ready
// condition, resources, idle status) to the control plane. It watches only
// its own Cluster object (ClusterName) and self-requeues every Period.
type ClusterController struct {
	ControlPlaneClusterClient elotlclientset.Interface
	WorkloadClusterClient     kubernetes.Interface
	CPClient                  client.Client
	ClusterName               string
	NamespacesExcludeActive   map[string]struct{}
	Period                    time.Duration
	NodeLister                corev1listers.NodeLister
	PodLister                 corev1listers.PodLister
	DeploymentLister          appsv1listers.DeploymentLister
}

func (c *ClusterController) Reconcile(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
	if err := ReadinessLimiter.SubmitWithContext(func(ctx context.Context) {
		EnsureReadyCondition(
			ctx,
			c.ControlPlaneClusterClient,
			c.WorkloadClusterClient,
			c.CPClient,
			c.ClusterName,
			c.NamespacesExcludeActive,
			c.NodeLister,
			c.PodLister,
			c.DeploymentLister,
		)
	}); err != nil {
		klog.Errorf("Failed to submit readiness task: %v", err)
	}
	return reconcile.Result{RequeueAfter: c.Period}, nil
}

func (c *ClusterController) WithControllerManager(mgr controllerruntime.Manager) error {
	return controllerruntime.NewControllerManagedBy(mgr).
		For(&v1alpha1.Cluster{}).
		WithEventFilter(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			// this agent only ever cares about its own Cluster object
			return obj.GetName() == c.ClusterName
		})).
		Named("cluster-ready-condition").
		Complete(c)
}

func syncKubernetesVersion(ctx context.Context, workloadClusterClient kubernetes.Interface, cpClient client.Client, clusterName string, cluster *v1alpha1.Cluster) error {
	kubernetesVersion, err := elotlk8s.GetKubernetesServerVersion(workloadClusterClient)
	if err != nil {
		klog.Errorf("Failed getting cluster kubernetes version")
		return nil
	}
	if kubernetesVersion == cluster.Spec.KubernetesVersion {
		return nil
	}
	klog.Infof("updating cluster %s kubernetes version from %s to %s", clusterName, cluster.Spec.KubernetesVersion, kubernetesVersion)
	specPatch := client.MergeFrom(cluster.DeepCopy())
	cluster.Spec.KubernetesVersion = kubernetesVersion
	if err := cpClient.Patch(ctx, cluster, specPatch); err != nil {
		klog.Errorf("Error while updating cluster spec: %v", err)
		return err
	}
	if err := cpClient.Get(ctx, types.NamespacedName{Name: clusterName}, cluster); err != nil {
		klog.Errorf("Error re-fetching cluster after spec patch: %v", err)
		return err
	}
	return nil
}

func EnsureReadyCondition(
	ctx context.Context,
	controlPlaneClusterClient elotlclientset.Interface,
	workloadClusterClient kubernetes.Interface,
	cpClient client.Client,
	clusterName string,
	namespacesExcludeActive map[string]struct{},
	nodeLister corev1listers.NodeLister,
	podLister corev1listers.PodLister,
	deploymentLister appsv1listers.DeploymentLister,
) {
	cluster := &v1alpha1.Cluster{}
	err := cpClient.Get(ctx, types.NamespacedName{Name: clusterName}, cluster)
	if err != nil {
		if apierrors.IsNotFound(err) {
			klog.Errorf("Cluster %v not found!", clusterName)
			return
		}
		klog.Errorf("Error while getting cluster: %v", err)
		return
	}

	// Allow the agent to recover a cluster that is in standby but has been
	// marked as not ready (e.g. because the agent was down).
	if IsClusterStandby(cluster) && !IsClusterMarkedAsNotReady(cluster) {
		return
	}

	// Determine whether enough time has elapsed since the last full reconcile.
	// The heartbeat always updates every cycle, but the expensive work (K8s
	// version check, node/pod listing, GPU queries, idle status) is throttled
	// to fullReconcileInterval to reduce CPU/memory pressure in steady state.
	var lastFull time.Time
	if v, ok := lastFullReconcileTime.Load(clusterName); ok {
		lastFull = v.(time.Time)
	}
	needsFullReconcile := time.Since(lastFull) >= fullReconcileInterval

	original := cluster.DeepCopy()

	if needsFullReconcile {
		lastFullReconcileTime.Store(clusterName, time.Now())
		if err := syncKubernetesVersion(ctx, workloadClusterClient, cpClient, clusterName, cluster); err != nil {
			return
		}
	}

	// Always update the heartbeat so the cluster is not marked disconnected.
	SetClusterCondition(&cluster.Status.Conditions, v1alpha1.ClusterCondition{
		Type:   v1alpha1.ClusterReady,
		Status: metav1.ConditionTrue,
		Reason: "ClusterReady",
	})

	if needsFullReconcile {
		err = reportClusterNodesResourcesAndTaints(ctx, workloadClusterClient, cluster, nodeLister, podLister)
		if err != nil {
			klog.Errorf("Error while aggregating cluster allocatable resources: %v", err)
			return
		}

		cluster.Status.Autoscaled = IsClusterAutoscaled(deploymentLister)
		reportWorkloadAwareSchedulingSupport(ctx, workloadClusterClient, cluster)

		err = reportClusterIdleStatus(ctx, cpClient, cluster, clusterName, namespacesExcludeActive)
		if err != nil {
			klog.Errorf("Error while reporting cluster idle status: %v", err)
			return
		}
	}

	updateConditionStatusFields(cluster)
	cluster.Status.LastUpdateTime = metav1.Now()

	// lastFullReconcileTime is already stored at the top of the
	// needsFullReconcile block (before syncKubernetesVersion) to prevent
	// transient errors from causing infinite full-reconcile spin.

	// Heartbeat-only updates use Patch, full reconciles use Update to send the complete status.
	if needsFullReconcile {
		err = cpClient.Status().Update(ctx, cluster)
	} else {
		err = cpClient.Status().Patch(ctx, cluster, client.MergeFrom(original))
	}
	if err != nil {
		klog.Errorf("Error while updating cluster status: %v", err)
		return
	}
	klog.V(4).Infof("cluster %s updated", clusterName)
}

func initializeClusterMaps(cluster *v1alpha1.Cluster, nodeCount int) {
	// Reuse existing maps to save memory allocations
	if cluster.Status.AvailableResources == nil {
		cluster.Status.AvailableResources = make(map[string]corev1.ResourceList, nodeCount)
	} else {
		clear(cluster.Status.AvailableResources)
	}
	if cluster.Status.CapacityResources == nil {
		cluster.Status.CapacityResources = make(map[string]corev1.ResourceList, nodeCount)
	} else {
		clear(cluster.Status.CapacityResources)
	}
	if cluster.Status.NodeTaints == nil {
		cluster.Status.NodeTaints = make(map[string][]corev1.Taint, nodeCount)
	} else {
		clear(cluster.Status.NodeTaints)
	}
	if cluster.Status.NodeLabels == nil {
		cluster.Status.NodeLabels = make(map[string]map[string]string, nodeCount)
	} else {
		clear(cluster.Status.NodeLabels)
	}
	if cluster.Status.AvailableResourceSlicesSpecs == nil {
		cluster.Status.AvailableResourceSlicesSpecs = make(map[string]map[string]resourcev1.ResourceSliceSpec, nodeCount)
	} else {
		clear(cluster.Status.AvailableResourceSlicesSpecs)
	}
	if cluster.Status.CapacityResourceSlicesSpecs == nil {
		cluster.Status.CapacityResourceSlicesSpecs = make(map[string]map[string]resourcev1.ResourceSliceSpec, nodeCount)
	} else {
		clear(cluster.Status.CapacityResourceSlicesSpecs)
	}
	cluster.Status.TotalAvailableResources = corev1.ResourceList{}
	cluster.Status.TotalCapacityResources = corev1.ResourceList{}
}

func reportClusterNodesResourcesAndTaints(ctx context.Context, c kubernetes.Interface, cluster *v1alpha1.Cluster, nodeLister corev1listers.NodeLister, podLister corev1listers.PodLister) error {
	nodeList, err := nodeLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("cannot get a node list: %s", err)
		return err
	}

	availableDRASlices, capacityDRASlices := GetNvidiaDRAGPUResources(ctx, c)

	allPods, err := podLister.List(labels.Everything())
	if err != nil {
		klog.Errorf("cannot get a pod list: %s", err)
		return err
	}

	nodeCount := len(nodeList)
	initializeClusterMaps(cluster, nodeCount)
	podsByNode := distributePodsByNode(allPods, nodeList)
	for _, node := range nodeList {
		if node.Spec.Unschedulable {
			klog.V(4).Infof("skipping node %s because is unschedulable", node.GetName())
			continue
		}
		nodePods := podsByNode[node.GetName()]
		nodePodsIter := podsToIterator(nodePods)
		available, capacity := GetNodeAvailableAndCapacityResources(nodePodsIter, node)
		cluster.Status.AvailableResources[node.GetName()] = available
		cluster.Status.CapacityResources[node.GetName()] = capacity
		addResourceList(cluster.Status.TotalAvailableResources, available)
		addResourceList(cluster.Status.TotalCapacityResources, capacity)
		cluster.Status.NodeTaints[node.GetName()] = node.Spec.Taints
		cluster.Status.NodeLabels[node.GetName()] = node.GetLabels()
		cluster.Status.AvailableResourceSlicesSpecs[node.GetName()] = availableDRASlices[node.GetName()]
		cluster.Status.CapacityResourceSlicesSpecs[node.GetName()] = capacityDRASlices[node.GetName()]
	}
	cluster.Status.PercentAvailableResources = GetPercentAvailableResources(
		cluster.Status.TotalAvailableResources, cluster.Status.TotalCapacityResources)

	cluster.Status.LastUpdateTime = metav1.NewTime(time.Now())
	return nil
}

// distributePodsByNode distributes pods across nodes in a single pass.
// Returns a map from node name to non-terminated pods running on that node.
// The returned pointers reference the informer cache and must not be mutated.
func distributePodsByNode(allPods []*corev1.Pod, nodes []*corev1.Node) map[string][]*corev1.Pod {
	nodeNames := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		nodeNames[node.GetName()] = struct{}{}
	}
	podsByNode := make(map[string][]*corev1.Pod, len(nodes))
	for _, pod := range allPods {
		nodeName := pod.Spec.NodeName
		if nodeName == "" {
			continue
		}
		if _, isNode := nodeNames[nodeName]; !isNode {
			continue
		}
		phase := pod.Status.Phase
		if phase == corev1.PodSucceeded || phase == corev1.PodFailed {
			continue
		}
		podsByNode[nodeName] = append(podsByNode[nodeName], pod)
	}
	return podsByNode
}

// podsToIterator adapts a pod pointer slice to the iter.Seq2 interface.
func podsToIterator(pods []*corev1.Pod) iter.Seq2[*corev1.Pod, error] {
	return func(yield func(*corev1.Pod, error) bool) {
		for _, pod := range pods {
			if !yield(pod, nil) {
				return
			}
		}
	}
}

func reportClusterIdleStatus(
	ctx context.Context,
	cpClient client.Client,
	cluster *v1alpha1.Cluster,
	clusterName string,
	namespacesExcludeActive map[string]struct{},
) error {
	clusterIdle := true
	idleCondition := FindClusterCondition(cluster.Status.Conditions, v1alpha1.ClusterIdle)
	if idleCondition != nil {
		clusterIdle = idleCondition.Status == metav1.ConditionTrue
	}

	configMaps := &corev1.ConfigMapList{}
	err := cpClient.List(ctx, configMaps, &client.ListOptions{Namespace: clusterNamespace(clusterName)})
	if err != nil {
		return fmt.Errorf("cannot get configMap list for reportClusterIdleStatus: %s", err)
	}
	activeUsage := containsActiveUsage(configMaps, namespacesExcludeActive)

	if clusterIdle {
		if activeUsage {
			SetClusterCondition(&cluster.Status.Conditions, v1alpha1.ClusterCondition{
				Type:   v1alpha1.ClusterIdle,
				Status: metav1.ConditionFalse,
				Reason: "ClusterItemsScheduled",
			})
		} else if idleCondition == nil {
			SetClusterCondition(&cluster.Status.Conditions, v1alpha1.ClusterCondition{
				Type:   v1alpha1.ClusterIdle,
				Status: metav1.ConditionTrue,
				Reason: "ClusterIdleConditionInitialized",
			})
		}
	} else if !activeUsage {
		SetClusterCondition(&cluster.Status.Conditions, v1alpha1.ClusterCondition{
			Type:   v1alpha1.ClusterIdle,
			Status: metav1.ConditionTrue,
			Reason: "NoClusterItemsScheduled",
		})
	}
	return nil
}

// Returns true if any nova-placed item in configMaps represents active cluster usage that e.g. should block entering standby
func containsActiveUsage(configMaps *corev1.ConfigMapList, namespacesExcludeActive map[string]struct{}) bool {
	for _, item := range configMaps.Items {
		if IsActiveUsage(item.Data["kind"], item.Data["namespace"], namespacesExcludeActive) {
			return true
		}
	}
	return false
}
