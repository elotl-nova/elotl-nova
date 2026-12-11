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
	"io"
	"testing"

	"k8s.io/klog/v2"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	clusterlisters "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	policylisters "github.com/elotl-nova/elotl-nova/pkg/generated/listers/policy/v1alpha1"
)

// simpleSchedulePolicyLister is a minimal policylisters.SchedulePolicyLister backed by a slice.
// Used in benchmarks where a real indexer is unnecessary overhead.
type simpleSchedulePolicyLister struct {
	items []*policyv1alpha1.SchedulePolicy
}

func (l *simpleSchedulePolicyLister) List(selector labels.Selector) ([]*policyv1alpha1.SchedulePolicy, error) {
	var result []*policyv1alpha1.SchedulePolicy
	for _, item := range l.items {
		if selector.Matches(labels.Set(item.GetLabels())) {
			result = append(result, item)
		}
	}
	return result, nil
}

func (l *simpleSchedulePolicyLister) Get(name string) (*policyv1alpha1.SchedulePolicy, error) {
	for _, item := range l.items {
		if item.GetName() == name {
			return item, nil
		}
	}
	return nil, fmt.Errorf("not found: %s", name)
}

func seedNamespaceIndexer(namespaces ...*corev1.Namespace) corelisters.NamespaceLister {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	for _, ns := range namespaces {
		if err := indexer.Add(ns); err != nil {
			panic(err)
		}
	}
	return corelisters.NewNamespaceLister(indexer)
}

func seedGenericPolicyLister(policies ...*policyv1alpha1.SchedulePolicy) policylisters.SchedulePolicyLister {
	return &simpleSchedulePolicyLister{items: policies}
}

func seedClusterIndexer(clusters ...*clusterv1alpha1.Cluster) clusterlisters.ClusterLister {
	indexer := cache.NewIndexer(cache.DeletionHandlingMetaNamespaceKeyFunc, cache.Indexers{})
	for _, c := range clusters {
		if err := indexer.Add(c); err != nil {
			panic(err)
		}
	}
	return clusterlisters.NewClusterLister(indexer)
}

// BenchmarkScheduler_listSchedulePolicies measures namespace-aware policy filtering
// after policies have been listed from the informer cache.
func BenchmarkScheduler_listSchedulePolicies(b *testing.B) {
	b.ReportAllocs()
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	p := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "default-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			NamespaceSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": "default"},
			},
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{"app": "nginx"}},
				},
			},
		},
	}

	scheduler := &Scheduler{
		NamespaceLister:      seedNamespaceIndexer(defaultNamespace),
		schedulePolicyLister: seedGenericPolicyLister(p),
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels:    map[string]string{"app": "nginx"},
		},
	}
	u, _ := toUnstructured(pod)
	u.SetAPIVersion("v1")
	u.SetKind("Pod")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = scheduler.listSchedulePolicies(u)
	}
}

// BenchmarkScheduler_OnAdd measures end-to-end scheduler placement allocations
// including toUnstructured, policy matching, label update, and ReconcileSchedule.
func BenchmarkScheduler_OnAdd(b *testing.B) {
	b.ReportAllocs()
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	defaultNs := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "default",
			Labels: map[string]string{"kubernetes.io/metadata.name": "default"},
		},
	}

	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "test-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			NamespaceSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": "default"},
			},
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{ScheduleLabelKey: "true"}},
				},
			},
			ClusterSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{clusterNameLabel: "kind-workload-1"},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}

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
			AvailableResources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("2000m"),
					corev1.ResourceMemory: resource.MustParse("10Gi"),
				},
			},
		},
	}

	scheduler, client := newSchedulerWithFakeClient()
	scheduler.NamespaceLister = seedNamespaceIndexer(defaultNs)
	scheduler.schedulePolicyLister = seedGenericPolicyLister(policy)
	scheduler.ScheduleReconciler.ClusterLister = seedClusterIndexer(cluster)

	// Pre-create pod in fake client so OnAdd finds it (Get + Update cycle).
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
			}},
		},
	}
	_ = client.Create(context.TODO(), pod)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Pass a copy each iteration so the benchmark measures the scheduler's
		// own DeepCopy + toUnstructured, not the test harness allocation.
		scheduler.OnAdd(pod.DeepCopyObject())
	}
}
