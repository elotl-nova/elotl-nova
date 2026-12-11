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
	"errors"
	"testing"

	v1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newObject(apiVersion, kind string, fields map[string]interface{}) *unstructured.Unstructured {
	content := map[string]interface{}{"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]interface{}{"name": "obj", "namespace": "ns"}}
	for k, v := range fields {
		content[k] = v
	}
	return &unstructured.Unstructured{Object: content}
}

func podSpecWithGroup() map[string]interface{} {
	return map[string]interface{}{"schedulingGroup": map[string]interface{}{"podGroupName": "gang"}}
}

func TestObjectNeedsWorkloadAwareScheduling(t *testing.T) {
	testCases := []struct {
		name     string
		obj      *unstructured.Unstructured
		expected bool
	}{
		{"PodGroup", newObject("scheduling.k8s.io/v1beta1", "PodGroup", nil), true},
		{"Workload", newObject("scheduling.k8s.io/v1beta1", "Workload", nil), true},
		{"Workload kind of another API group", newObject("example.com/v1", "Workload", nil), false},
		{"PriorityClass", newObject("scheduling.k8s.io/v1", "PriorityClass", nil), false},
		{"Pod in a group", newObject("v1", "Pod", map[string]interface{}{"spec": podSpecWithGroup()}), true},
		{"Pod not in a group", newObject("v1", "Pod", map[string]interface{}{"spec": map[string]interface{}{}}), false},
		{"Job with pods in a group", newObject("batch/v1", "Job", map[string]interface{}{
			"spec": map[string]interface{}{"template": map[string]interface{}{"spec": podSpecWithGroup()}}}), true},
		{"CronJob with pods in a group", newObject("batch/v1", "CronJob", map[string]interface{}{
			"spec": map[string]interface{}{"jobTemplate": map[string]interface{}{"spec": map[string]interface{}{
				"template": map[string]interface{}{"spec": podSpecWithGroup()}}}}}), true},
		{"Job asking for a gang", newObject("batch/v1", "Job", map[string]interface{}{
			"spec": map[string]interface{}{"scheduling": map[string]interface{}{
				"schedulingPolicy": map[string]interface{}{"gang": map[string]interface{}{}}}}}), true},
		{"Job with basic scheduling", newObject("batch/v1", "Job", map[string]interface{}{
			"spec": map[string]interface{}{"scheduling": map[string]interface{}{
				"schedulingPolicy": map[string]interface{}{"basic": map[string]interface{}{}}}}}), false},
		{"plain Deployment", newObject("apps/v1", "Deployment", map[string]interface{}{
			"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{}}}}), false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, objectNeedsWorkloadAwareScheduling(tc.obj))
		})
	}
}

func clientServing(resources ...string) *fake.Clientset {
	clientset := fake.NewClientset()
	apiResources := make([]metav1.APIResource, 0, len(resources))
	for _, resource := range resources {
		apiResources = append(apiResources, metav1.APIResource{Name: resource})
	}
	clientset.Resources = []*metav1.APIResourceList{{GroupVersion: "scheduling.k8s.io/v1beta1", APIResources: apiResources}}
	return clientset
}

// A real API server does this to a pod's schedulingGroup when the feature gate is off.
func dropSchedulingGroup(action k8stesting.Action) (bool, runtime.Object, error) {
	pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
	pod.Spec.SchedulingGroup = nil
	return true, pod, nil
}

func TestDetectWorkloadAwareSchedulingSupport(t *testing.T) {
	t.Run("APIs served and field kept", func(t *testing.T) {
		clientset := clientServing("workloads", "podgroups")
		supported, err := detectWorkloadAwareSchedulingSupport(context.Background(), clientset)
		require.NoError(t, err)
		assert.True(t, supported)

		for _, action := range clientset.Actions() {
			if create, ok := action.(k8stesting.CreateActionImpl); ok {
				assert.Equal(t, []string{metav1.DryRunAll}, create.CreateOptions.DryRun, "the check pod must be a dry run")
			}
		}
	})
	t.Run("API group not served", func(t *testing.T) {
		clientset := fake.NewClientset()
		supported, err := detectWorkloadAwareSchedulingSupport(context.Background(), clientset)
		require.NoError(t, err)
		assert.False(t, supported)
		for _, action := range clientset.Actions() {
			assert.NotEqual(t, "create", action.GetVerb(), "no dry run should be attempted")
		}
	})
	t.Run("only one API served", func(t *testing.T) {
		supported, err := detectWorkloadAwareSchedulingSupport(context.Background(), clientServing("podgroups"))
		require.NoError(t, err)
		assert.False(t, supported)
	})
	t.Run("field dropped", func(t *testing.T) {
		clientset := clientServing("workloads", "podgroups")
		clientset.PrependReactor("create", "pods", dropSchedulingGroup)
		supported, err := detectWorkloadAwareSchedulingSupport(context.Background(), clientset)
		require.NoError(t, err)
		assert.False(t, supported)
	})
	t.Run("dry run fails", func(t *testing.T) {
		clientset := clientServing("workloads", "podgroups")
		clientset.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("webhook unavailable")
		})
		_, err := detectWorkloadAwareSchedulingSupport(context.Background(), clientset)
		require.Error(t, err)
	})
}

func TestReportWorkloadAwareSchedulingSupport_KeepsLastValueOnFailure(t *testing.T) {
	clientset := clientServing("workloads", "podgroups")
	clientset.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("webhook unavailable")
	})
	cluster := &v1alpha1.Cluster{Status: v1alpha1.ClusterStatus{WorkloadAwareSchedulingSupported: true}}

	reportWorkloadAwareSchedulingSupport(context.Background(), clientset, cluster)

	assert.True(t, cluster.Status.WorkloadAwareSchedulingSupported)
}

func TestClustersAbleToRunGroup(t *testing.T) {
	supporting := v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "supporting"},
		Status: v1alpha1.ClusterStatus{WorkloadAwareSchedulingSupported: true}}
	other := v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "other"}}

	podGroup := newObject("scheduling.k8s.io/v1beta1", "PodGroup", nil)
	plainPod := newObject("v1", "Pod", map[string]interface{}{"spec": map[string]interface{}{}})
	refTo := func(obj *unstructured.Unstructured) policyv1alpha1.ObjectRef {
		gvk := obj.GroupVersionKind()
		return policyv1alpha1.ObjectRef{
			Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind,
			NamespacedName: policyv1alpha1.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()},
		}
	}
	controller := &ScheduleGroupController{
		Client:  ctrlfake.NewClientBuilder().WithObjects(client.Object(podGroup.DeepCopy()), client.Object(plainPod.DeepCopy())).Build(),
		Context: context.Background(),
	}
	groupOf := func(objs ...*unstructured.Unstructured) *policyv1alpha1.ScheduleGroup {
		group := &policyv1alpha1.ScheduleGroup{ObjectMeta: metav1.ObjectMeta{Name: "group"}}
		for _, obj := range objs {
			group.ObjectRefs = append(group.ObjectRefs, refTo(obj))
		}
		return group
	}
	listOf := func(clusters ...v1alpha1.Cluster) *v1alpha1.ClusterList {
		return &v1alpha1.ClusterList{Items: clusters}
	}

	t.Run("ordinary group keeps every cluster", func(t *testing.T) {
		got, err := controller.clustersAbleToRunGroup(groupOf(plainPod), listOf(other, supporting))
		require.NoError(t, err)
		assert.Equal(t, []string{"other", "supporting"}, got.ClusterNames())
	})
	t.Run("gang keeps only supporting clusters, in order", func(t *testing.T) {
		got, err := controller.clustersAbleToRunGroup(groupOf(plainPod, podGroup), listOf(other, supporting))
		require.NoError(t, err)
		assert.Equal(t, []string{"supporting"}, got.ClusterNames())
	})
	t.Run("gang with no supporting cluster cannot fit, so it is retried", func(t *testing.T) {
		_, err := controller.clustersAbleToRunGroup(groupOf(podGroup), listOf(other))
		var cannotFit *CannotFitError
		require.ErrorAs(t, err, &cannotFit)
		assert.Contains(t, err.Error(), "other")
	})
	t.Run("no clusters is left for the caller to report", func(t *testing.T) {
		got, err := controller.clustersAbleToRunGroup(groupOf(podGroup), listOf())
		require.NoError(t, err)
		assert.Empty(t, got.Items)
	})
}

// TestGangsAreNotSplitAcrossClusters checks both ways a group can be divided between clusters: a spread policy with
// spreadMode Divide, and multi-cluster capacity placement. Each ordinary Job shows that the path does divide a Job.
func TestGangsAreNotSplitAcrossClusters(t *testing.T) {
	ctx := context.Background()
	const gang, plain = "gang", "plain"
	newJob := func(name string, parallelism int32) *batchv1.Job {
		podSpec := *gpuPodRequest(name, 1, "1").PodSpec
		if name == gang {
			podSpec.SchedulingGroup = &corev1.PodSchedulingGroup{PodGroupName: ptr.To(gang)}
		}
		return &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: batchv1.JobSpec{
				Parallelism: ptr.To(parallelism),
				Template:    corev1.PodTemplateSpec{Spec: podSpec},
			},
		}
	}
	newCluster := func(name string) *v1alpha1.Cluster {
		return &v1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/metadata.name": name}},
			Status: v1alpha1.ClusterStatus{
				Conditions: []v1alpha1.ClusterCondition{
					{Type: v1alpha1.ClusterReady, Status: metav1.ConditionTrue, Reason: "ClusterReady"},
				},
				LastUpdateTime:                   metav1.Now(),
				WorkloadAwareSchedulingSupported: true,
				AvailableResources: map[string]corev1.ResourceList{
					"node-1": {
						corev1.ResourceCPU:        resource.MustParse("16"),
						corev1.ResourceMemory:     resource.MustParse("64Gi"),
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
					},
				},
			},
		}
	}
	newGroup := func(jobName string) *policyv1alpha1.ScheduleGroup {
		return &policyv1alpha1.ScheduleGroup{
			ObjectMeta: metav1.ObjectMeta{Name: "group", Labels: map[string]string{SchedulePolicyLabelKey: "test-policy"}},
			Policy:     policyv1alpha1.NamespacedName{Name: "test-policy"},
			ObjectRefs: []policyv1alpha1.ObjectRef{{
				GroupVersionKind: metav1.GroupVersionKind{Group: "batch", Version: "v1", Kind: JobKind},
				NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: jobName},
			}},
		}
	}
	newPolicy := func(spread *policyv1alpha1.SpreadConstraints) *policyv1alpha1.SchedulePolicy {
		return &policyv1alpha1.SchedulePolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "test-policy"},
			Spec: policyv1alpha1.SchedulePolicySpec{
				ClusterSelector: metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{{
						Key:      "kubernetes.io/metadata.name",
						Operator: metav1.LabelSelectorOpIn,
						Values:   []string{"cluster-1", "cluster-2"},
					}},
				},
				GroupBy:           &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
				SpreadConstraints: spread,
			},
		}
	}
	divide := &policyv1alpha1.SpreadConstraints{SpreadMode: policyv1alpha1.SpreadModeDivide}
	duplicate := &policyv1alpha1.SpreadConstraints{SpreadMode: policyv1alpha1.SpreadModeDuplicate}

	testCases := []struct {
		name         string
		job          string
		parallelism  int32
		spread       *policyv1alpha1.SpreadConstraints
		multiCluster bool
		wantErr      string
		wantCannot   bool
		wantLabel    string
		wantSpreadTo string
	}{
		{name: "Divide rejects a gang", job: gang, parallelism: 4, spread: divide, wantErr: "spreadMode Divide"},
		{
			name: "Divide still divides an ordinary Job", job: plain, parallelism: 4, spread: divide,
			wantLabel: SpreadOntoMultiple, wantSpreadTo: "cluster-1,cluster-2::Divide",
		},
		{
			name: "Duplicate keeps a gang whole on each cluster", job: gang, parallelism: 4, spread: duplicate,
			wantLabel: SpreadOntoMultiple, wantSpreadTo: "cluster-1,cluster-2::Duplicate",
		},
		{
			name: "multi-cluster capacity does not split a gang", job: gang, parallelism: 6, multiCluster: true,
			wantErr: "does not fit in any cluster", wantCannot: true,
		},
		{
			name: "multi-cluster capacity still splits an ordinary Job", job: plain, parallelism: 6, multiCluster: true,
			wantLabel: SpreadOntoMultiple,
		},
		{
			name: "multi-cluster capacity places a gang that fits on one cluster", job: gang, parallelism: 4, multiCluster: true,
			wantLabel: "cluster-1",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cluster1, cluster2 := newCluster("cluster-1"), newCluster("cluster-2")
			policy, group := newPolicy(tc.spread), newGroup(tc.job)
			controller, _ := newTestScheduleGroupController(t, cluster1, cluster2, policy, group, newJob(tc.job, tc.parallelism))
			controller.MultiClusterCapacity = tc.multiCluster
			clusters := &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{*cluster1, *cluster2}}

			err := controller.scheduleGroupUsingPolicy(ctx, group, policy, clusters)

			fresh := &policyv1alpha1.ScheduleGroup{}
			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: group.GetName()}, fresh))
			job := &batchv1.Job{}
			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Namespace: "test-ns", Name: tc.job}, job))
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				var cannotFit *CannotFitError
				assert.Equal(t, tc.wantCannot, errors.As(err, &cannotFit))
				assert.False(t, fresh.Scheduled)
				assert.NotContains(t, job.GetAnnotations(), SpreadAcrossAnnotation)
				return
			}
			require.NoError(t, err)
			assert.True(t, fresh.Scheduled)
			assert.Equal(t, tc.wantLabel, fresh.GetLabels()[TargetClusterLabelKey])
			if tc.wantSpreadTo != "" {
				assert.Equal(t, tc.wantSpreadTo, job.GetAnnotations()[SpreadAcrossAnnotation])
			}
		})
	}
}
