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
	"testing"
	"time"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/prometheus/client_golang/prometheus"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func TestObjRefsEqualExcludeVersion(t *testing.T) {
	rjobv1 := policyv1alpha1.ObjectRef{
		GroupVersionKind: v1.GroupVersionKind{
			Group:   "apps",
			Kind:    "RayJob",
			Version: "ray.io/v1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: "rayjob1",
			Name:      "rayjob-train",
		},
	}
	rjobv1alpha1 := policyv1alpha1.ObjectRef{
		GroupVersionKind: v1.GroupVersionKind{
			Group:   "apps",
			Kind:    "RayJob",
			Version: "ray.io/v1alpha1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: "rayjob1",
			Name:      "rayjob-train",
		},
	}
	assert.True(t, ObjRefsEqualExcludeVersion(rjobv1, rjobv1alpha1))
}

func newTestScheduleGroupController(t *testing.T, initObjects ...runtime.Object) (*ScheduleGroupController, *eventRecorderMock) {
	t.Helper()
	s := runtime.NewScheme()
	_ = scheme.AddToScheme(s)
	_ = v1alpha1.Install(s)
	_ = policyv1alpha1.Install(s)
	_ = rayv1.AddToScheme(s)

	fakeClient := runtimefake.NewClientBuilder().
		WithScheme(s).
		WithRuntimeObjects(initObjects...).Build()

	recorder := &eventRecorderMock{}

	metrics := &SchedulerMetrics{
		GroupScheduled: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "test_schedule_group_controller_scheduled_total",
			Help: "test",
		}, []string{MetricLabelResult}),
		GroupSpread: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "test_schedule_group_controller_spread_total",
			Help: "test",
		}, []string{MetricLabelResult}),
	}

	controller := &ScheduleGroupController{
		Context: context.Background(),
		Client:  fakeClient,
		ScheduleReconciler: &ScheduleReconciler{
			Context:       context.Background(),
			Client:        fakeClient,
			EventRecorder: recorder,
			ClusterLister: newFakeClusterLister(fakeClient),
		},
		EventRecorder: recorder,
		Metrics:       metrics,
		ClusterLister: newFakeClusterLister(fakeClient),
	}

	return controller, recorder
}

func TestGroupUpdateReschedChecksClusterCapacity(t *testing.T) {
	tests := []struct {
		name                   string
		cluster1Resources      map[string]corev1.ResourceList
		cluster2Resources      map[string]corev1.ResourceList
		deploymentResources    corev1.ResourceRequirements
		expectPickedCluster    string
		expectDecisionContains string
	}{
		{
			name: "skips current cluster when GPU resources insufficient for updated group",
			cluster1Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("8000m"),
					corev1.ResourceMemory: resource.MustParse("32Gi"),
				},
			},
			cluster2Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("2"),
				},
			},
			deploymentResources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("1000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectPickedCluster:    "cluster-2",
			expectDecisionContains: "does not have enough resources for updated group",
		},
		{
			name: "stays on current cluster when resources sufficient for updated group",
			cluster1Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("2"),
				},
			},
			cluster2Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("2"),
				},
			},
			deploymentResources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("1000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectPickedCluster:    "cluster-1",
			expectDecisionContains: "current cluster w/o any placement fail",
		},
		{
			name: "skips current cluster when MIG resources insufficient for updated group",
			cluster1Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("8000m"),
					corev1.ResourceMemory: resource.MustParse("32Gi"),
				},
			},
			cluster2Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:       resource.MustParse("8000m"),
					corev1.ResourceMemory:    resource.MustParse("32Gi"),
					"nvidia.com/mig-1g.18gb": resource.MustParse("4"),
				},
			},
			deploymentResources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					"nvidia.com/mig-1g.18gb": resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("500m"),
					corev1.ResourceMemory: resource.MustParse("2Gi"),
				},
			},
			expectPickedCluster:    "cluster-2",
			expectDecisionContains: "does not have enough resources for updated group",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			cluster1 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-1",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-1",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster1Resources,
				},
			}
			cluster2 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-2",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-2",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster2Resources,
				},
			}

			replicas := int32(1)
			deployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "gpu-deployment",
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "gpu-test"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "gpu-test"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:      "gpu-container",
									Image:     "test-image",
									Resources: tc.deploymentResources,
								},
							},
						},
					},
				},
			}

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-group",
					Labels: map[string]string{
						TargetClusterLabelKey:    "cluster-1",
						GroupUpdateRescheduleKey: "true",
						SchedulePolicyLabelKey:   "test-policy",
					},
				},
				Policy: policyv1alpha1.NamespacedName{
					Name: "test-policy",
				},
				Scheduled:        false,
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs: []policyv1alpha1.ObjectRef{
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "gpu-deployment",
						},
					},
				},
			}

			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-policy",
				},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: v1.LabelSelector{
						MatchExpressions: []v1.LabelSelectorRequirement{
							{
								Key:      "kubernetes.io/metadata.name",
								Operator: v1.LabelSelectorOpIn,
								Values:   []string{"cluster-1", "cluster-2"},
							},
						},
					},
					GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
				},
			}

			controller, recorder := newTestScheduleGroupController(
				t, cluster1, cluster2, deployment, group, policy,
			)

			clusterList := &v1alpha1.ClusterList{
				Items: []v1alpha1.Cluster{*cluster1, *cluster2},
			}

			err := controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusterList)
			assert.NoError(t, err)

			var schedulingDecision string
			for _, ev := range recorder.events {
				if ev.reason == EventReasonGroupSyncedToCluster {
					schedulingDecision = ev.message
					break
				}
			}
			assert.NotEmpty(t, schedulingDecision, "expected a scheduling decision event")
			assert.Contains(t, schedulingDecision, "Picked cluster "+tc.expectPickedCluster,
				"expected cluster %s to be picked, got decision: %s", tc.expectPickedCluster, schedulingDecision)
			assert.Contains(t, schedulingDecision, tc.expectDecisionContains)
		})
	}
}

// TestGroupUpdateReschedNoDoubleCountingExistingMembers verifies that the groupUpdateResched capacity check
// only considers NEW group members' requirements against AvailableResources (which already has existing
// members' consumption subtracted by the agent), avoiding double-counting existing members.
func TestGroupUpdateReschedNoDoubleCountingExistingMembers(t *testing.T) {
	tests := []struct {
		name                   string
		cluster1Available      map[string]corev1.ResourceList // reflects resources AFTER existing member consumption
		cluster2Available      map[string]corev1.ResourceList
		existingDeploymentRes  corev1.ResourceRequirements // already running on cluster-1
		newDeploymentRes       corev1.ResourceRequirements // newly added to the group
		expectPickedCluster    string
		expectDecisionContains string
	}{
		{
			name: "stays on current cluster when new member fits in remaining resources",
			// cluster-1 originally had 2 GPUs. Existing member uses 1 GPU,
			// so AvailableResources reports 1 GPU remaining.
			// The new member needs 1 GPU — which fits in the 1 available GPU.
			// Only the new member's requirements are checked against AvailableResources.
			cluster1Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("6000m"),
					corev1.ResourceMemory:     resource.MustParse("28Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("1"), // 1 of 2 GPUs free
				},
			},
			cluster2Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("2"), // no existing workloads
				},
			},
			existingDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			newDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectPickedCluster:    "cluster-1",
			expectDecisionContains: "current cluster w/o any placement fail",
		},
		{
			name: "stays on current cluster when both existing and new members have ample resources",
			// cluster-1 originally had 4 GPUs. Existing member uses 1 GPU,
			// so AvailableResources reports 3 GPUs remaining.
			// podsToSchedule includes BOTH members (2 GPUs total),
			// but 2 GPUs < 3 available → fits despite double-counting.
			cluster1Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("6000m"),
					corev1.ResourceMemory:     resource.MustParse("28Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("3"), // 3 of 4 GPUs free
				},
			},
			cluster2Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("4"),
				},
			},
			existingDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			newDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectPickedCluster:    "cluster-1",
			expectDecisionContains: "current cluster w/o any placement fail",
		},
		{
			name: "relocates when new member truly exceeds available resources",
			// cluster-1 originally had 2 GPUs. Existing member uses 1 GPU,
			// so AvailableResources reports 1 GPU remaining.
			// The new member needs 2 GPUs — which does NOT fit in 1 available.
			// Even without double-counting, the new member alone exceeds capacity.
			cluster1Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("6000m"),
					corev1.ResourceMemory:     resource.MustParse("28Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("1"), // 1 of 2 GPUs free
				},
			},
			cluster2Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("4"),
				},
			},
			existingDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			newDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("2"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectPickedCluster:    "cluster-2",
			expectDecisionContains: "does not have enough resources for updated group",
		},
		{
			name: "MIG stays on current cluster when new member fits in remaining slices",
			// cluster-1 originally had 2 MIG slices. Existing member uses 1,
			// so AvailableResources reports 1 MIG slice remaining.
			// Only the new member's 1 MIG slice is checked against 1 available → fits.
			cluster1Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:       resource.MustParse("6000m"),
					corev1.ResourceMemory:    resource.MustParse("28Gi"),
					"nvidia.com/mig-1g.18gb": resource.MustParse("1"), // 1 of 2 slices free
				},
			},
			cluster2Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:       resource.MustParse("8000m"),
					corev1.ResourceMemory:    resource.MustParse("32Gi"),
					"nvidia.com/mig-1g.18gb": resource.MustParse("4"),
				},
			},
			existingDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					"nvidia.com/mig-1g.18gb": resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			newDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					"nvidia.com/mig-1g.18gb": resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectPickedCluster:    "cluster-1",
			expectDecisionContains: "current cluster w/o any placement fail",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			cluster1 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-1",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-1",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster1Available,
				},
			}
			cluster2 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-2",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-2",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster2Available,
				},
			}

			replicas := int32(1)
			// TargetClusterLabelKey identifies objects already placed on the current cluster;
			// the groupUpdateResched path uses this to exclude existing members from the capacity check.
			existingDeployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "existing-deployment",
					Labels: map[string]string{
						TargetClusterLabelKey: "cluster-1",
					},
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "existing"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "existing"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:      "gpu-container",
									Image:     "test-image",
									Resources: tc.existingDeploymentRes,
								},
							},
						},
					},
				},
			}
			newDeployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "new-deployment",
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "new"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "new"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:      "gpu-container",
									Image:     "test-image",
									Resources: tc.newDeploymentRes,
								},
							},
						},
					},
				},
			}

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-group-double-count",
					Labels: map[string]string{
						TargetClusterLabelKey:    "cluster-1",
						GroupUpdateRescheduleKey: "true",
						SchedulePolicyLabelKey:   "test-policy",
					},
				},
				Policy: policyv1alpha1.NamespacedName{
					Name: "test-policy",
				},
				Scheduled:        false,
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs: []policyv1alpha1.ObjectRef{
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "existing-deployment",
						},
					},
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "new-deployment",
						},
					},
				},
			}

			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-policy",
				},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: v1.LabelSelector{
						MatchExpressions: []v1.LabelSelectorRequirement{
							{
								Key:      "kubernetes.io/metadata.name",
								Operator: v1.LabelSelectorOpIn,
								Values:   []string{"cluster-1", "cluster-2"},
							},
						},
					},
					GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
				},
			}

			controller, recorder := newTestScheduleGroupController(
				t, cluster1, cluster2, existingDeployment, newDeployment, group, policy,
			)

			clusterList := &v1alpha1.ClusterList{
				Items: []v1alpha1.Cluster{*cluster1, *cluster2},
			}

			err := controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusterList)
			assert.NoError(t, err)

			var schedulingDecision string
			for _, ev := range recorder.events {
				if ev.reason == EventReasonGroupSyncedToCluster {
					schedulingDecision = ev.message
					break
				}
			}
			assert.NotEmpty(t, schedulingDecision, "expected a scheduling decision event")
			assert.Contains(t, schedulingDecision, "Picked cluster "+tc.expectPickedCluster,
				"expected cluster %s to be picked, got decision: %s", tc.expectPickedCluster, schedulingDecision)
			assert.Contains(t, schedulingDecision, tc.expectDecisionContains)
		})
	}
}

func TestGroupUpdateReschedFallsBackToCurrentClusterWhenNothingFits(t *testing.T) {
	tests := []struct {
		name                   string
		groupUpdateResched     bool
		placeFailResched       bool
		expectError            bool
		expectDecisionContains string
	}{
		{
			name:                   "falls back to current cluster when no cluster fits during group update",
			groupUpdateResched:     true,
			expectError:            false,
			expectDecisionContains: "Falling back to current cluster cluster-1 for group update",
		},
		{
			name:               "returns error when no cluster fits during initial placement",
			groupUpdateResched: false,
			expectError:        true,
		},
		{
			name:               "no fallback when both groupUpdateResched and placeFailResched are set",
			groupUpdateResched: true,
			placeFailResched:   true,
			expectError:        true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			// Both clusters have insufficient GPU resources for the workload.
			cluster1 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-1",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-1",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime: v1.Now(),
					AvailableResources: map[string]corev1.ResourceList{
						"node-1": {
							corev1.ResourceCPU:    resource.MustParse("4000m"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
							// No GPUs available
						},
					},
				},
			}
			cluster2 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-2",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-2",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime: v1.Now(),
					AvailableResources: map[string]corev1.ResourceList{
						"node-1": {
							corev1.ResourceCPU:    resource.MustParse("4000m"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
							// No GPUs available
						},
					},
				},
			}

			replicas := int32(1)
			deployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "gpu-deployment",
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "gpu-test"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "gpu-test"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "gpu-container",
									Image: "test-image",
									Resources: corev1.ResourceRequirements{
										Limits: corev1.ResourceList{
											kubernetes.NvidiaGPULabel: resource.MustParse("2"),
										},
										Requests: corev1.ResourceList{
											corev1.ResourceCPU:    resource.MustParse("1000m"),
											corev1.ResourceMemory: resource.MustParse("4Gi"),
										},
									},
								},
							},
						},
					},
				},
			}

			groupLabels := map[string]string{
				TargetClusterLabelKey:  "cluster-1",
				SchedulePolicyLabelKey: "test-policy",
			}
			if tc.groupUpdateResched {
				groupLabels[GroupUpdateRescheduleKey] = "true"
			}
			if tc.placeFailResched {
				groupLabels[PlacementFailRescheduleKey] = "true"
			}

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name:   "test-group-fallback",
					Labels: groupLabels,
				},
				Policy: policyv1alpha1.NamespacedName{
					Name: "test-policy",
				},
				Scheduled:        false,
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs: []policyv1alpha1.ObjectRef{
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "gpu-deployment",
						},
					},
				},
			}

			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-policy",
				},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: v1.LabelSelector{
						MatchExpressions: []v1.LabelSelectorRequirement{
							{
								Key:      "kubernetes.io/metadata.name",
								Operator: v1.LabelSelectorOpIn,
								Values:   []string{"cluster-1", "cluster-2"},
							},
						},
					},
					GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
				},
			}

			controller, recorder := newTestScheduleGroupController(
				t, cluster1, cluster2, deployment, group, policy,
			)

			clusterList := &v1alpha1.ClusterList{
				Items: []v1alpha1.Cluster{*cluster1, *cluster2},
			}

			err := controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusterList)

			if tc.expectError {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not fit in any cluster")
				return
			}

			assert.NoError(t, err)

			var schedulingDecision string
			for _, ev := range recorder.events {
				if ev.reason == EventReasonGroupSyncedToCluster {
					schedulingDecision = ev.message
					break
				}
			}
			assert.NotEmpty(t, schedulingDecision, "expected a scheduling decision event")
			assert.Contains(t, schedulingDecision, tc.expectDecisionContains)
		})
	}
}

func TestSkipCapacityRelocateWithGroupUpdateReschedChecksCapacity(t *testing.T) {
	tests := []struct {
		name                   string
		cluster1Available      map[string]corev1.ResourceList
		cluster2Available      map[string]corev1.ResourceList
		existingDeploymentRes  corev1.ResourceRequirements
		newDeploymentRes       corev1.ResourceRequirements
		expectError            bool
		expectDecisionContains string
	}{
		{
			name: "stays on current cluster when new member fits despite SkipCapacityRelocate",
			cluster1Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("6000m"),
					corev1.ResourceMemory:     resource.MustParse("28Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("1"), // 1 of 2 GPUs free
				},
			},
			cluster2Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("4"),
				},
			},
			existingDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			newDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectError:            false,
			expectDecisionContains: "current cluster w/o any placement fail",
		},
		{
			name: "falls back to current cluster when new member does not fit with SkipCapacityRelocate",
			// cluster-1 has no GPUs available. cluster-2 has plenty, but SkipCapacityRelocate
			// restricts candidates to only the current cluster, so relocation is blocked.
			// The groupUpdateResched fallback places on current cluster as best-effort.
			cluster1Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("6000m"),
					corev1.ResourceMemory: resource.MustParse("28Gi"),
					// No GPUs available
				},
			},
			cluster2Available: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8000m"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("4"),
				},
			},
			existingDeploymentRes: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			newDeploymentRes: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					kubernetes.NvidiaGPULabel: resource.MustParse("1"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectError:            false,
			expectDecisionContains: "Falling back to current cluster cluster-1 for group update",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			cluster1 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-1",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-1",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster1Available,
				},
			}
			cluster2 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-2",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-2",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster2Available,
				},
			}

			replicas := int32(1)
			existingDeployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "existing-deployment",
					Labels: map[string]string{
						TargetClusterLabelKey: "cluster-1",
					},
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "existing"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "existing"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:      "container",
									Image:     "test-image",
									Resources: tc.existingDeploymentRes,
								},
							},
						},
					},
				},
			}
			newDeployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "new-deployment",
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "new"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "new"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:      "container",
									Image:     "test-image",
									Resources: tc.newDeploymentRes,
								},
							},
						},
					},
				},
			}

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-group-skip-capacity-relocate",
					Labels: map[string]string{
						TargetClusterLabelKey:    "cluster-1",
						GroupUpdateRescheduleKey: "true",
						SchedulePolicyLabelKey:   "test-policy",
					},
				},
				Policy: policyv1alpha1.NamespacedName{
					Name: "test-policy",
				},
				Scheduled:        false,
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs: []policyv1alpha1.ObjectRef{
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "existing-deployment",
						},
					},
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "new-deployment",
						},
					},
				},
			}

			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-policy",
				},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: v1.LabelSelector{
						MatchExpressions: []v1.LabelSelectorRequirement{
							{
								Key:      "kubernetes.io/metadata.name",
								Operator: v1.LabelSelectorOpIn,
								Values:   []string{"cluster-1", "cluster-2"},
							},
						},
					},
					GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
				},
			}

			controller, recorder := newTestScheduleGroupController(
				t, cluster1, cluster2, existingDeployment, newDeployment, group, policy,
			)
			controller.SkipCapacityRelocate = true

			clusterList := &v1alpha1.ClusterList{
				Items: []v1alpha1.Cluster{*cluster1, *cluster2},
			}

			err := controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusterList)

			if tc.expectError {
				assert.Error(t, err)
				return
			}

			assert.NoError(t, err)

			var schedulingDecision string
			for _, ev := range recorder.events {
				if ev.reason == EventReasonGroupSyncedToCluster {
					schedulingDecision = ev.message
					break
				}
			}
			assert.NotEmpty(t, schedulingDecision, "expected a scheduling decision event")
			assert.Contains(t, schedulingDecision, tc.expectDecisionContains)
		})
	}
}

func TestCanSpreadToClusters(t *testing.T) {
	t.Run("all topologies found", func(t *testing.T) {
		constraints := &policyv1alpha1.SpreadConstraints{
			TopologyKey: "test-key",
			PercentageSplit: []policyv1alpha1.SpreadPercentage{
				{
					TopologyValue: "test-value-1",
					Percentage:    1,
				},
				{
					TopologyValue: "test-value-2",
					Percentage:    1,
				},
			},
		}

		clusters := []v1alpha1.Cluster{
			{
				ObjectMeta: v1.ObjectMeta{
					Labels: map[string]string{
						"test-key": "test-value-1",
					},
				},
			},
			{
				ObjectMeta: v1.ObjectMeta{
					Labels: map[string]string{
						"test-key": "test-value-2",
					},
				},
			},
		}

		assert.NoError(t, ensureCanSpreadToAllClusters(constraints, clusters, "groupName"))
	})

	t.Run("missing topology", func(t *testing.T) {
		constraints := &policyv1alpha1.SpreadConstraints{
			TopologyKey: "test-key",
			PercentageSplit: []policyv1alpha1.SpreadPercentage{
				{
					TopologyValue: "test-value-1",
					Percentage:    1,
				},
				{
					TopologyValue: "test-value-2",
					Percentage:    1,
				},
			},
		}

		clusters := []v1alpha1.Cluster{
			{
				ObjectMeta: v1.ObjectMeta{
					Labels: map[string]string{
						"test-key": "test-value-1",
					},
				},
			},
		}

		assert.Error(t, ensureCanSpreadToAllClusters(constraints, clusters, "groupName"))
	})
}

func TestCheckSingleClusterCapacity(t *testing.T) {
	tests := []struct {
		name                   string
		cluster1Resources      map[string]corev1.ResourceList
		deploymentResources    corev1.ResourceRequirements
		expectError            bool
		expectPickedCluster    string
		expectDecisionContains string
	}{
		{
			name: "chooses single cluster if it has sufficient resources",
			cluster1Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("8000m"),
					corev1.ResourceMemory: resource.MustParse("32Gi"),
				},
			},
			deploymentResources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("1000m"),
					corev1.ResourceMemory: resource.MustParse("4Gi"),
				},
			},
			expectError:            false,
			expectPickedCluster:    "cluster-1",
			expectDecisionContains: "Single cluster matching policy test-policy selector kubernetes.io/metadata.name in (cluster-1): cluster-1",
		},
		{
			name: "does not choose single cluster if it does not have sufficient resources",
			cluster1Resources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("8000m"),
					corev1.ResourceMemory: resource.MustParse("32Gi"),
				},
			},
			deploymentResources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("1000m"),
					corev1.ResourceMemory: resource.MustParse("64Gi"),
				},
			},
			expectError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			cluster1 := &v1alpha1.Cluster{
				ObjectMeta: v1.ObjectMeta{
					Name: "cluster-1",
					Labels: map[string]string{
						"kubernetes.io/metadata.name": "cluster-1",
					},
				},
				Status: v1alpha1.ClusterStatus{
					Conditions: []v1alpha1.ClusterCondition{
						{
							Type:   v1alpha1.ClusterReady,
							Status: v1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime:     v1.Now(),
					AvailableResources: tc.cluster1Resources,
				},
			}

			replicas := int32(1)
			deployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace: "test-ns",
					Name:      "cpu-deployment",
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &v1.LabelSelector{
						MatchLabels: map[string]string{"app": "cpu-test"},
					},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: v1.ObjectMeta{
							Labels: map[string]string{"app": "cpu-test"},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:      "cpu-container",
									Image:     "test-image",
									Resources: tc.deploymentResources,
								},
							},
						},
					},
				},
			}

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-group",
					Labels: map[string]string{
						SchedulePolicyLabelKey: "test-policy",
					},
				},
				Policy: policyv1alpha1.NamespacedName{
					Name: "test-policy",
				},
				Scheduled:        false,
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs: []policyv1alpha1.ObjectRef{
					{
						GroupVersionKind: v1.GroupVersionKind{
							Group:   "apps",
							Version: "v1",
							Kind:    "Deployment",
						},
						NamespacedName: policyv1alpha1.NamespacedName{
							Namespace: "test-ns",
							Name:      "cpu-deployment",
						},
					},
				},
			}

			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-policy",
				},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: v1.LabelSelector{
						MatchExpressions: []v1.LabelSelectorRequirement{
							{
								Key:      "kubernetes.io/metadata.name",
								Operator: v1.LabelSelectorOpIn,
								Values:   []string{"cluster-1"},
							},
						},
					},
					GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
				},
			}

			controller, recorder := newTestScheduleGroupController(
				t, cluster1, deployment, group, policy,
			)

			clusterList := &v1alpha1.ClusterList{
				Items: []v1alpha1.Cluster{*cluster1},
			}

			err := controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusterList)

			if tc.expectError {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not fit in any cluster")
				return
			}
			assert.NoError(t, err)

			var schedulingDecision string
			for _, ev := range recorder.events {
				if ev.reason == EventReasonGroupSyncedToCluster {
					schedulingDecision = ev.message
					break
				}
			}
			assert.NotEmpty(t, schedulingDecision, "expected a scheduling decision event")
			assert.Contains(t, schedulingDecision, "Picked cluster "+tc.expectPickedCluster,
				"expected cluster %s to be picked, got decision: %s", tc.expectPickedCluster, schedulingDecision)
			assert.Contains(t, schedulingDecision, tc.expectDecisionContains)
		})
	}
}

func TestCloneNodeTaints(t *testing.T) {
	gpuTaint := corev1.Taint{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule}
	nodeTaints := map[string][]corev1.Taint{
		"node1": {
			gpuTaint,
			{Key: corev1.TaintNodeNotReady, Effect: corev1.TaintEffectNoExecute},
			{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute},
			{Key: corev1.TaintNodeMemoryPressure, Effect: corev1.TaintEffectNoSchedule},
			{Key: corev1.TaintNodeDiskPressure, Effect: corev1.TaintEffectNoSchedule},
			{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule},
			{Key: "node.cloudprovider.kubernetes.io/uninitialized", Value: "true", Effect: corev1.TaintEffectNoSchedule},
		},
		"node2": {
			{Key: "ToBeDeletedByClusterAutoscaler", Value: "1700000000", Effect: corev1.TaintEffectNoSchedule},
		},
		"node3": {gpuTaint},
	}

	got := cloneNodeTaints(nodeTaints)

	assert.Equal(t, map[string][]corev1.Taint{
		"node1": {gpuTaint},
		"node2": {},
		"node3": {gpuTaint},
	}, got)
	assert.Len(t, nodeTaints["node1"], 7, "input must not be modified")
}

// A source node that is briefly NotReady should still count toward clone fit, since the clone's nodes start fresh.
func TestCloneFitIgnoresTransientTaints(t *testing.T) {
	resources := map[string]corev1.ResourceList{
		"node1": {corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
	}
	nodeTaints := map[string][]corev1.Taint{
		"node1": {{Key: corev1.TaintNodeNotReady, Effect: corev1.TaintEffectNoExecute}},
	}
	newPodReqs := func() []*PodRequest {
		return []*PodRequest{{
			Name: "deployment:app:default",
			PodSpec: &corev1.PodSpec{Containers: []corev1.Container{{
				Name: "app",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
				},
			}}},
			Replicas: 1,
		}}
	}

	fit, _ := FitPodsOntoNodes(newPodReqs(), Transform(resources, nodeTaints, nil, nil, nil), false)
	assert.False(t, fit, "raw source taints block the pod")

	fit, _ = FitPodsOntoNodes(newPodReqs(), Transform(resources, cloneNodeTaints(nodeTaints), nil, nil, nil), false)
	assert.True(t, fit, "transient taints are dropped for clone fit")
}

func TestTryCloneAndSchedule_DoesNotModifyClusterSlices(t *testing.T) {
	// No provider, so no clone name is generated and nothing is cloned once the pods are found to fit.
	clusters := &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{{
		ObjectMeta: v1.ObjectMeta{Name: "cluster-1"},
		Status: v1alpha1.ClusterStatus{
			CapacityResources: map[string]corev1.ResourceList{
				"n1": {corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
			},
			CapacityResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
				"n1": gpuDeviceSlice("n1", "gpu-0"),
			},
		},
	}}}
	template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
	}}
	podReqs := []*PodRequest{{
		Name: "deployment:app:default",
		PodSpec: &corev1.PodSpec{Containers: []corev1.Container{{
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
			},
		}}},
		Replicas: 1,
		Claims:   &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}},
	}}
	group := &policyv1alpha1.ScheduleGroup{ObjectMeta: v1.ObjectMeta{Name: "group"}}

	err := (&ScheduleGroupController{}).tryCloneAndSchedule(context.Background(), nil, group, clusters, podReqs, nil)

	assert.NoError(t, err)
	assert.Len(t, clusters.Items[0].Status.CapacityResourceSlicesSpecs["n1"][NvidiaDRAGPUDeviceClass].Devices, 1,
		"checking fit must not consume the cluster status's devices")
}

// orderClustersByPriority picks the clusters a policy may use. With an orderedClusterSelector
// the clusters come back in the order of the selector's values (fill and spill).
func TestOrderClustersByPriority(t *testing.T) {
	newCluster := func(name, tier string) *v1alpha1.Cluster {
		return &v1alpha1.Cluster{ObjectMeta: v1.ObjectMeta{Name: name, Labels: map[string]string{"tier": tier}}}
	}
	lister := seedClusterIndexer(newCluster("cluster-a", "primary"), newCluster("cluster-b", "backup"))
	tierSelector := func(op v1.LabelSelectorOperator, values ...string) v1.LabelSelector {
		return v1.LabelSelector{MatchExpressions: []v1.LabelSelectorRequirement{{Key: "tier", Operator: op, Values: values}}}
	}

	t.Run("orderedClusterSelector returns clusters in priority order", func(t *testing.T) {
		policy := &policyv1alpha1.SchedulePolicy{Spec: policyv1alpha1.SchedulePolicySpec{
			OrderedClusterSelector: tierSelector(v1.LabelSelectorOpIn, "backup", "primary"),
		}}

		clusters, err := orderClustersByPriority(context.Background(), policy, lister)

		assert.NoError(t, err)
		assert.Equal(t, []string{"cluster-b", "cluster-a"}, ClusterNamesFromSlice(clusters))
	})

	t.Run("orderedClusterSelector only supports the In operator", func(t *testing.T) {
		policy := &policyv1alpha1.SchedulePolicy{Spec: policyv1alpha1.SchedulePolicySpec{
			OrderedClusterSelector: tierSelector(v1.LabelSelectorOpNotIn, "backup"),
		}}

		_, err := orderClustersByPriority(context.Background(), policy, lister)

		assert.Error(t, err)
	})

	t.Run("clusterSelector returns the matching clusters", func(t *testing.T) {
		policy := &policyv1alpha1.SchedulePolicy{Spec: policyv1alpha1.SchedulePolicySpec{
			ClusterSelector: v1.LabelSelector{MatchLabels: map[string]string{"tier": "primary"}},
		}}

		clusters, err := orderClustersByPriority(context.Background(), policy, lister)

		assert.NoError(t, err)
		assert.Equal(t, []string{"cluster-a"}, ClusterNamesFromSlice(clusters))
	})

	t.Run("no selector returns all clusters", func(t *testing.T) {
		clusters, err := orderClustersByPriority(context.Background(), &policyv1alpha1.SchedulePolicy{}, lister)

		assert.NoError(t, err)
		assert.ElementsMatch(t, []string{"cluster-a", "cluster-b"}, ClusterNamesFromSlice(clusters))
	})
}

// isGroupPolicyPredicate reconciles an updated ScheduleGroup only when it needs rescheduling
// or its member objects changed.
func TestIsGroupPolicyPredicateUpdate(t *testing.T) {
	member := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{NamespacedName: policyv1alpha1.NamespacedName{Namespace: "default", Name: name}}
	}
	scheduledGroup := &policyv1alpha1.ScheduleGroup{Scheduled: true, ObjectRefs: []policyv1alpha1.ObjectRef{member("app")}}
	update := func(newGroup *policyv1alpha1.ScheduleGroup) bool {
		return isGroupPolicyPredicate().Update(event.UpdateEvent{ObjectOld: scheduledGroup, ObjectNew: newGroup})
	}

	unscheduled := scheduledGroup.DeepCopy()
	unscheduled.Scheduled = false
	assert.True(t, update(unscheduled), "group marked for rescheduling")

	newMember := scheduledGroup.DeepCopy()
	newMember.ObjectRefs = append(newMember.ObjectRefs, member("db"))
	assert.True(t, update(newMember), "object added to group")

	assert.False(t, update(scheduledGroup.DeepCopy()), "nothing changed")
}

// ConvertClusterSliceToPointerList and ConvertClusterListToPointerSlice convert between the two
// ways clusters are passed around, copying each cluster.
func TestConvertClusterSliceAndList(t *testing.T) {
	clusters := []*v1alpha1.Cluster{
		{ObjectMeta: v1.ObjectMeta{Name: "cluster-a"}},
		{ObjectMeta: v1.ObjectMeta{Name: "cluster-b"}},
	}

	list := ConvertClusterSliceToPointerList(clusters)
	assert.Len(t, list.Items, 2)

	roundTrip := ConvertClusterListToPointerSlice(list)
	assert.Equal(t, []string{"cluster-a", "cluster-b"}, ClusterNamesFromSlice(roundTrip))
	assert.NotSame(t, clusters[0], roundTrip[0])

	assert.Empty(t, ConvertClusterListToPointerSlice(nil))
}
