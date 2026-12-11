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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

// BenchmarkScheduleReconciler_ReconcileSchedule measures allocations for
// creating/updating a Schedule ConfigMap for a Pod.
func BenchmarkScheduleReconciler_ReconcileSchedule(b *testing.B) {
	ctx := context.Background()
	s := runtime.NewScheme()
	_ = scheme.AddToScheme(s)
	_ = policyv1alpha1.Install(s)
	_ = clusterv1alpha1.Install(s)

	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()

	sr := &ScheduleReconciler{
		Client:        fakeClient,
		Context:       ctx,
		EventRecorder: &eventRecorderMock{},
		ClusterLister: newFakeClusterLister(fakeClient),
	}

	// Pre-create cluster so WakeStandbyClusterIfActiveUsageWorkload finds it
	// and does not log a warning on every iteration.
	cluster := &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kind-workload-1",
			Labels: map[string]string{
				clusterNameLabel:   "kind-workload-1",
				k8sVersionLabel:    "v1.22.0",
				cloudProviderLabel: "kind",
			},
		},
		Status: clusterv1alpha1.ClusterStatus{
			Conditions: []clusterv1alpha1.ClusterCondition{
				{Type: clusterv1alpha1.ClusterReady, Status: metav1.ConditionTrue},
			},
		},
	}
	_ = fakeClient.Create(ctx, cluster)

	// Pre-create cluster namespace so the first iteration does not skew
	// the average with a namespace-create.
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNamespace("kind-workload-1")},
	}
	_ = fakeClient.Create(ctx, ns)

	cases := []struct {
		name       string
		cpuRequest string
		memRequest string
	}{
		{name: "small pod", cpuRequest: "100m", memRequest: "128Mi"},
		{name: "medium pod", cpuRequest: "500m", memRequest: "512Mi"},
		{name: "large pod", cpuRequest: "2000m", memRequest: "4Gi"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "nginx",
					Namespace: "default",
					Labels:    map[string]string{ScheduleLabelKey: "true"},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "nginx",
						Image: "nginx:latest",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse(tc.cpuRequest),
								corev1.ResourceMemory: resource.MustParse(tc.memRequest),
							},
						},
					}},
				},
			}
			u, _ := toUnstructured(pod)
			u.SetAPIVersion("v1")
			u.SetKind("Pod")

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Vary a field each iteration so the manifest hash changes and the
				// benchmark exercises the full Update path instead of the "hash
				// unchanged" fast path.
				u.SetAnnotations(map[string]string{"bench-iter": fmt.Sprintf("%d", i)})
				_ = sr.ReconcileSchedule(ctx, u, false, "kind-workload-1", nil)
			}
		})
	}
}

// BenchmarkScheduleReconciler_FindTargetCluster measures policy matching and
// cluster-selection allocations per object.
func BenchmarkScheduleReconciler_FindTargetCluster(b *testing.B) {
	ctx := context.Background()
	s := runtime.NewScheme()
	_ = scheme.AddToScheme(s)
	_ = policyv1alpha1.Install(s)
	_ = clusterv1alpha1.Install(s)

	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()

	sr := &ScheduleReconciler{
		Client:        fakeClient,
		Context:       ctx,
		EventRecorder: &eventRecorderMock{},
		ClusterLister: newFakeClusterLister(fakeClient),
	}

	// Seed 2 clusters
	cluster1 := &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kind-workload-1",
			Labels: map[string]string{
				clusterNameLabel:   "kind-workload-1",
				k8sVersionLabel:    "v1.22.0",
				cloudProviderLabel: "kind",
			},
		},
		Status: clusterv1alpha1.ClusterStatus{
			Conditions: []clusterv1alpha1.ClusterCondition{
				{Type: clusterv1alpha1.ClusterReady, Status: metav1.ConditionTrue},
			},
		},
	}
	_ = fakeClient.Create(ctx, cluster1)

	cluster2 := &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kind-workload-2",
			Labels: map[string]string{
				clusterNameLabel:   "kind-workload-2",
				k8sVersionLabel:    "v1.23.0",
				cloudProviderLabel: "kind",
			},
		},
		Status: clusterv1alpha1.ClusterStatus{
			Conditions: []clusterv1alpha1.ClusterCondition{
				{Type: clusterv1alpha1.ClusterReady, Status: metav1.ConditionTrue},
			},
		},
	}
	_ = fakeClient.Create(ctx, cluster2)

	// Create the pod in the fake client so FindTargetCluster's Update for
	// ForceGroupByKey succeeds (happy path, not error path).
	_ = fakeClient.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels: map[string]string{
				"app":            "nginx",
				ScheduleLabelKey: "true",
				ForceGroupByKey:  "Pod-default-nginx",
			},
		},
	})

	// Pre-add ForceGroupByKey so every iteration exercises the same code
	// path (cluster selection). Without this, only the first iteration
	// triggers the in-place label add + Update, skewing the average.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels: map[string]string{
				"app":            "nginx",
				ScheduleLabelKey: "true",
				ForceGroupByKey:  "Pod-default-nginx",
			},
		},
	}
	u, _ := toUnstructured(pod)
	u.SetAPIVersion("v1")
	u.SetKind("Pod")

	cases := []struct {
		name     string
		policies []*policyv1alpha1.SchedulePolicy
	}{
		{
			name: "single policy",
			policies: []*policyv1alpha1.SchedulePolicy{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "policy-1"},
					Spec: policyv1alpha1.SchedulePolicySpec{
						NamespaceSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{"kubernetes.io/metadata.name": "default"},
						},
						ResourceSelectors: policyv1alpha1.ResourceSelectors{
							LabelSelectors: []metav1.LabelSelector{
								{MatchLabels: map[string]string{"app": "nginx"}},
							},
						},
						ClusterSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{clusterNameLabel: "kind-workload-1"},
						},
						GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
					},
				},
			},
		},
		{
			name: "3 policies",
			policies: []*policyv1alpha1.SchedulePolicy{
				{
					ObjectMeta: metav1.ObjectMeta{Name: "policy-1"},
					Spec: policyv1alpha1.SchedulePolicySpec{
						NamespaceSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{"kubernetes.io/metadata.name": "default"},
						},
						ResourceSelectors: policyv1alpha1.ResourceSelectors{
							LabelSelectors: []metav1.LabelSelector{
								{MatchLabels: map[string]string{"app": "nginx"}},
							},
						},
						ClusterSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{clusterNameLabel: "kind-workload-1"},
						},
						GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "policy-2"},
					Spec: policyv1alpha1.SchedulePolicySpec{
						NamespaceSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{"kubernetes.io/metadata.name": "default"},
						},
						ResourceSelectors: policyv1alpha1.ResourceSelectors{
							LabelSelectors: []metav1.LabelSelector{
								{MatchLabels: map[string]string{"app": "web"}},
							},
						},
						ClusterSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{clusterNameLabel: "kind-workload-2"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{Name: "policy-3"},
					Spec: policyv1alpha1.SchedulePolicySpec{
						NamespaceSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"},
						},
						ResourceSelectors: policyv1alpha1.ResourceSelectors{
							LabelSelectors: []metav1.LabelSelector{
								{MatchLabels: map[string]string{"component": "kube-apiserver"}},
							},
						},
						ClusterSelector: metav1.LabelSelector{
							MatchLabels: map[string]string{clusterNameLabel: "kind-workload-1"},
						},
					},
				},
			},
		},
		{
			name: "10 policies",
			policies: func() []*policyv1alpha1.SchedulePolicy {
				policies := make([]*policyv1alpha1.SchedulePolicy, 0, 10)
				for i := 0; i < 10; i++ {
					policies = append(policies, &policyv1alpha1.SchedulePolicy{
						ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("policy-%d", i+1)},
						Spec: policyv1alpha1.SchedulePolicySpec{
							NamespaceSelector: metav1.LabelSelector{
								MatchLabels: map[string]string{"kubernetes.io/metadata.name": "default"},
							},
							ResourceSelectors: policyv1alpha1.ResourceSelectors{
								LabelSelectors: []metav1.LabelSelector{
									{MatchLabels: map[string]string{"app": fmt.Sprintf("app-%d", i)}},
								},
							},
							ClusterSelector: metav1.LabelSelector{
								MatchExpressions: []metav1.LabelSelectorRequirement{
									{Key: clusterNameLabel, Operator: metav1.LabelSelectorOpIn, Values: []string{"kind-workload-1", "kind-workload-2"}},
								},
							},
						},
					})
				}
				return policies
			}(),
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _ = sr.FindTargetCluster(u, tc.policies, true)
			}
		})
	}
}
