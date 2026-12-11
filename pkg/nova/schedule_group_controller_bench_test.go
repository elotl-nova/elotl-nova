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
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

var (
	benchMetrics *SchedulerMetrics
	benchHelper  *scheduleGroupControllerBenchmarkHelper
)

func initBenchmarkResources() {
	if benchMetrics == nil {
		benchMetrics = NewSchedulerMetrics()
	}
	if benchHelper != nil {
		return // Already initialized, use existing metrics to avoid duplicate registration
	}
	s := runtime.NewScheme()
	_ = corev1.AddToScheme(s)
	_ = appsv1.AddToScheme(s)
	_ = policyv1alpha1.Install(s)
	_ = clusterv1alpha1.Install(s)
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	benchHelper = &scheduleGroupControllerBenchmarkHelper{
		fakeClient: fakeClient,
		metrics:    benchMetrics,
		scheme:     s,
	}
}

func resetBenchmarkClient() {
	// Reset only the fake client, not the metrics (metrics are singletons registered globally)
	if benchHelper == nil || benchHelper.scheme == nil {
		initBenchmarkResources()
		return
	}
	// Recreate the fake client with the existing scheme to get a clean state
	benchHelper.fakeClient = runtimefake.NewClientBuilder().WithScheme(benchHelper.scheme).Build()
}

type scheduleGroupControllerBenchmarkHelper struct {
	fakeClient client.Client
	metrics    *SchedulerMetrics
	scheme     *runtime.Scheme
}

func newScheduleGroupController() *ScheduleGroupController {
	if benchHelper == nil {
		initBenchmarkResources()
	}
	scheduleReconciler := &ScheduleReconciler{
		Context:                context.Background(),
		Client:                 benchHelper.fakeClient,
		EventRecorder:          &mockEventRecorder{},
		ClusterLister:          newFakeClusterLister(benchHelper.fakeClient),
		ClusterCreationEnabled: false,
		MaxCreatedClusters:     0,
	}
	return &ScheduleGroupController{
		Context:            context.Background(),
		Client:             benchHelper.fakeClient,
		DynamicClient:      nil,
		ScheduleReconciler: scheduleReconciler,
		EventRecorder:      &mockEventRecorder{},
		Metrics:            benchHelper.metrics,
		ClusterLister:      newFakeClusterLister(benchHelper.fakeClient),
	}
}

type mockEventRecorder struct{}

func (m *mockEventRecorder) Event(regarding runtime.Object, eventtype, reason, messageFmt string, args ...interface{}) {
}
func (m *mockEventRecorder) Eventf(regarding, related runtime.Object, eventtype, reason, action, messageFmt string, args ...interface{}) {
}
func (m *mockEventRecorder) AnnotatedEventf(object runtime.Object, annotations map[string]string, eventtype, reason, messageFmt string, args ...interface{}) {
}

// BenchmarkScheduleGroupController_spreadGroupOntoClusters measures spread calculation
func BenchmarkScheduleGroupController_spreadGroupOntoClusters(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()

	makeSpreadPolicy := func(name string, topologyKey string, splits []policyv1alpha1.SpreadPercentage) *policyv1alpha1.SchedulePolicy {
		return &policyv1alpha1.SchedulePolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: policyv1alpha1.SchedulePolicySpec{
				SpreadConstraints: &policyv1alpha1.SpreadConstraints{
					TopologyKey:     topologyKey,
					PercentageSplit: splits,
				},
			},
		}
	}

	cases := []struct {
		name           string
		skip           bool
		objectRefCount int
		group          *policyv1alpha1.ScheduleGroup
		policy         *policyv1alpha1.SchedulePolicy
		clusters       *clusterv1alpha1.ClusterList
	}{
		{
			name:           "spread onto 2 regions",
			objectRefCount: 2,
			group: &policyv1alpha1.ScheduleGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "test-group", Namespace: "default"},
				Policy:     policyv1alpha1.NamespacedName{Name: "spread-policy"},
			},
			policy: makeSpreadPolicy("spread-policy", "region", []policyv1alpha1.SpreadPercentage{
				{TopologyValue: "us-west", Percentage: 60},
				{TopologyValue: "us-east", Percentage: 40},
			}),
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1", Labels: map[string]string{"region": "us-west"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2", Labels: map[string]string{"region": "us-west"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3", Labels: map[string]string{"region": "us-east"}}},
				},
			},
		},
		{
			name:           "spread onto 3 regions",
			objectRefCount: 2,
			group: &policyv1alpha1.ScheduleGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "test-group", Namespace: "default"},
				Policy:     policyv1alpha1.NamespacedName{Name: "spread-policy-3"},
			},
			policy: makeSpreadPolicy("spread-policy-3", "region", []policyv1alpha1.SpreadPercentage{
				{TopologyValue: "us-west", Percentage: 40},
				{TopologyValue: "us-east", Percentage: 35},
				{TopologyValue: "eu-west", Percentage: 25},
			}),
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1", Labels: map[string]string{"region": "us-west"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2", Labels: map[string]string{"region": "us-east"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3", Labels: map[string]string{"region": "eu-west"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-4", Labels: map[string]string{"region": "us-west"}}},
				},
			},
		},
		{
			name:           "many object refs",
			objectRefCount: 8,
			group: &policyv1alpha1.ScheduleGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "test-group", Namespace: "default"},
				Policy:     policyv1alpha1.NamespacedName{Name: "spread-policy"},
			},
			policy: makeSpreadPolicy("spread-policy", "region", []policyv1alpha1.SpreadPercentage{
				{TopologyValue: "us-west", Percentage: 60},
				{TopologyValue: "us-east", Percentage: 40},
			}),
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1", Labels: map[string]string{"region": "us-west"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2", Labels: map[string]string{"region": "us-east"}}},
				},
			},
		},
		{
			name: "topology value missing",
			skip: true, // Skipped: intentionally triggers warnings from ensureCanSpreadToAllClusters
			group: &policyv1alpha1.ScheduleGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "test-group", Namespace: "default"},
				Policy:     policyv1alpha1.NamespacedName{Name: "spread-policy-missing"},
			},
			policy: makeSpreadPolicy("spread-policy-missing", "region", []policyv1alpha1.SpreadPercentage{
				{TopologyValue: "us-west", Percentage: 50},
				{TopologyValue: "ap-south", Percentage: 50}, // ap-south not in clusters
			}),
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1", Labels: map[string]string{"region": "us-west"}}},
					{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2", Labels: map[string]string{"region": "us-east"}}},
				},
			},
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			if tc.skip {
				b.Skip("skipped: intentionally triggers warnings from ensureCanSpreadToAllClusters")
			}
			// Reset client each sub-benchmark to ensure clean state
			resetBenchmarkClient()
			// Recreate controller to use the fresh client
			ctrl := newScheduleGroupController()
			group := tc.group.DeepCopy()
			for i := 0; i < tc.objectRefCount; i++ {
				group.ObjectRefs = append(group.ObjectRefs, policyv1alpha1.ObjectRef{
					GroupVersionKind: metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Name: fmt.Sprintf("deploy-%d", i+1), Namespace: "default"},
				})
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = ctrl.Client.Create(ctx, group.DeepCopy())
				for _, ref := range group.ObjectRefs {
					replicas := int32(1)
					deploy := &appsv1.Deployment{
						TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1"},
						ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: ref.Namespace},
						Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
					}
					_ = ctrl.Client.Create(ctx, deploy)
				}
				_ = ctrl.spreadGroupOntoClusters(group, tc.policy, tc.clusters)
			}
		})
	}
}

// BenchmarkScheduleGroupController_scheduleGroupToTheClusterWithAvailableResources
func BenchmarkScheduleGroupController_scheduleGroupToTheClusterWithAvailableResources(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()

	makeCluster := func(name string, cpu int64, memory int64) clusterv1alpha1.Cluster {
		return clusterv1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"region": "us-west"}},
			Status: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]corev1.ResourceList{
					"default": {
						corev1.ResourceCPU:    *resource.NewQuantity(cpu, resource.DecimalSI),
						corev1.ResourceMemory: *resource.NewQuantity(memory, resource.DecimalSI),
					},
				},
			},
		}
	}

	cases := []struct {
		name            string
		objectRefCount  int
		policy          *policyv1alpha1.SchedulePolicy
		clusters        *clusterv1alpha1.ClusterList
		multiClusterCap bool
	}{
		{
			name:           "single cluster with capacity",
			objectRefCount: 1,
			policy: &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "capacity-policy"},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				},
			},
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{makeCluster("cluster-1", 4000, 8*1024*1024*1024)},
			},
			multiClusterCap: false,
		},
		{
			name:           "multiple clusters with capacity",
			objectRefCount: 1,
			policy: &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "capacity-policy-multi"},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				},
			},
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					makeCluster("cluster-1", 2000, 4*1024*1024*1024),
					makeCluster("cluster-2", 2000, 4*1024*1024*1024),
				},
			},
			multiClusterCap: false,
		},
		{
			name:           "multi-cluster capacity enabled",
			objectRefCount: 1,
			policy: &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "capacity-policy-mcc"},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				},
			},
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					makeCluster("cluster-1", 2000, 4*1024*1024*1024),
					makeCluster("cluster-2", 2000, 4*1024*1024*1024),
				},
			},
			multiClusterCap: true,
		},
		{
			name:           "no cluster has enough resources",
			objectRefCount: 1,
			policy: &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "capacity-policy-fail"},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				},
			},
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{makeCluster("cluster-1", 100, 512*1024*1024)}, // very small
			},
			multiClusterCap: false,
		},
		{
			name:           "many object refs",
			objectRefCount: 5,
			policy: &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "capacity-policy-many"},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				},
			},
			clusters: &clusterv1alpha1.ClusterList{
				Items: []clusterv1alpha1.Cluster{
					makeCluster("cluster-1", 4000, 8*1024*1024*1024),
					makeCluster("cluster-2", 4000, 8*1024*1024*1024),
				},
			},
			multiClusterCap: false,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			// Reset client each sub-benchmark to ensure clean state
			resetBenchmarkClient()
			// Recreate controller to use the fresh client
			ctrl := newScheduleGroupController()
			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "test-group", Namespace: "default", Labels: map[string]string{}},
				Policy:     policyv1alpha1.NamespacedName{Name: tc.policy.Name},
			}
			for i := 0; i < tc.objectRefCount; i++ {
				group.ObjectRefs = append(group.ObjectRefs, policyv1alpha1.ObjectRef{
					GroupVersionKind: metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Name: fmt.Sprintf("deploy-%d", i+1), Namespace: "default"},
				})
			}
			ctrl.MultiClusterCapacity = tc.multiClusterCap
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, ref := range group.ObjectRefs {
					replicas := int32(1)
					deploy := &appsv1.Deployment{
						TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1"},
						ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: ref.Namespace},
						Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
					}
					_ = ctrl.Client.Create(ctx, deploy)
				}
				_ = ctrl.scheduleGroupToTheClusterWithAvailableResources(ctx, tc.policy, group, tc.clusters)
			}
		})
	}
}

// BenchmarkScheduleGroupController_tryCloneAndSchedule - JIT cloning path
// Skipped: requires ClusterCreationEnabled=true with real infrastructure
func BenchmarkScheduleGroupController_tryCloneAndSchedule(b *testing.B) {
	b.Skip("JIT cloning requires real infrastructure")
}

// BenchmarkScheduleGroupController_Reconcile measures end-to-end group reconciliation
func BenchmarkScheduleGroupController_Reconcile(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()

	makeCluster := func(name string) clusterv1alpha1.Cluster {
		return clusterv1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"env": "prod"}},
		}
	}

	cases := []struct {
		name           string
		scheduled      bool
		timeAdvance    time.Duration
		objectRefCount int
	}{
		{name: "unscheduled group", scheduled: false, timeAdvance: 0, objectRefCount: 1},
		{name: "already scheduled", scheduled: true, timeAdvance: 0, objectRefCount: 1},
		{name: "multiple object refs", scheduled: false, timeAdvance: 0, objectRefCount: 5},
		{name: "many object refs", scheduled: false, timeAdvance: 0, objectRefCount: 8},
		{name: "already scheduled with many refs", scheduled: true, timeAdvance: 0, objectRefCount: 8},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			// Reset client each sub-benchmark to ensure clean state
			resetBenchmarkClient()
			// Recreate controller to use the fresh client
			ctrl := newScheduleGroupController()
			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "test-policy"},
				Spec: policyv1alpha1.SchedulePolicySpec{
					ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				},
			}
			cluster := makeCluster("cluster-1")

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				group := &policyv1alpha1.ScheduleGroup{
					ObjectMeta: metav1.ObjectMeta{
						Name:              fmt.Sprintf("test-group-%d", i),
						Namespace:         "default",
						CreationTimestamp: metav1.NewTime(time.Now().Add(-tc.timeAdvance)),
					},
					Policy:    policyv1alpha1.NamespacedName{Name: "test-policy"},
					Scheduled: tc.scheduled,
				}
				if tc.scheduled {
					group.LastStatusUpdate = metav1.NewTime(time.Now())
				}
				for j := 0; j < tc.objectRefCount; j++ {
					name := fmt.Sprintf("deploy-%d-%d", i, j)
					group.ObjectRefs = append(group.ObjectRefs, policyv1alpha1.ObjectRef{
						GroupVersionKind: metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
						NamespacedName:   policyv1alpha1.NamespacedName{Name: name, Namespace: "default"},
					})
				}
				_ = ctrl.Client.Create(ctx, policy.DeepCopy())
				_ = ctrl.Client.Create(ctx, cluster.DeepCopy())
				_ = ctrl.Client.Create(ctx, group)
				for _, ref := range group.ObjectRefs {
					replicas := int32(1)
					deploy := &appsv1.Deployment{
						TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1"},
						ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: ref.Namespace},
						Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
					}
					_ = ctrl.Client.Create(ctx, deploy)
				}
				req := reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: group.Name}}
				_, _ = ctrl.Reconcile(ctx, req)
			}
		})
	}
}
