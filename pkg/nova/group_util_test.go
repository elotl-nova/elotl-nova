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

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"k8s.io/apimachinery/pkg/runtime/schema"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSelectGroupsForPolicy(t *testing.T) {
	policyA := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "policy-a",
		},
		Spec: policyv1alpha1.SchedulePolicySpec{
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: "foo"},
			NamespaceSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": "policy-a-namespace"},
			},
		},
	}

	groupsForPolicyA := []policyv1alpha1.ScheduleGroup{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "policy-a-1",
				Labels: map[string]string{
					SchedulePolicyLabelKey: "policy-a",
				},
			},
			Policy: policyv1alpha1.NamespacedName{
				Name:      "policy-a",
				Namespace: "policy-a-namespace",
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "policy-a-2",
				Labels: map[string]string{
					SchedulePolicyLabelKey: "policy-a",
				},
			},
			Policy: policyv1alpha1.NamespacedName{
				Name:      "policy-a",
				Namespace: "policy-a-namespace",
			},
		},
	}
	groupsForPolicyB := []policyv1alpha1.ScheduleGroup{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "policy-b-1",
				Labels: map[string]string{
					SchedulePolicyLabelKey: "policy-b",
				},
			},
			Policy: policyv1alpha1.NamespacedName{
				Name:      "policy-b",
				Namespace: "policy-a-namespace",
			},
		},
	}
	groupsForPolicyANamespaceC := []policyv1alpha1.ScheduleGroup{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "policy-a-1",
				Labels: map[string]string{
					SchedulePolicyLabelKey: "policy-a",
				},
			},
			Policy: policyv1alpha1.NamespacedName{
				Name:      "policy-a",
				Namespace: "policy-c-namespace",
			},
		},
	}
	allGroups := make([]policyv1alpha1.ScheduleGroup, 0,
		len(groupsForPolicyA)+len(groupsForPolicyB)+len(groupsForPolicyANamespaceC))
	allGroups = append(allGroups, groupsForPolicyA...)
	allGroups = append(allGroups, groupsForPolicyB...)
	allGroups = append(allGroups, groupsForPolicyANamespaceC...)

	cases := []struct {
		name           string
		policy         *policyv1alpha1.SchedulePolicy
		groups         []policyv1alpha1.ScheduleGroup
		expectedGroups []policyv1alpha1.ScheduleGroup
	}{
		{
			name:           "match groups by selector and namespace",
			policy:         policyA,
			groups:         allGroups,
			expectedGroups: groupsForPolicyA,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := runtimefake.NewClientBuilder().Build()
			assert.NoError(t, policyv1alpha1.Install(fakeClient.Scheme()))
			for _, group := range tc.groups {
				_ = fakeClient.Create(context.TODO(), &group)
			}

			groups, err := selectGroupsForPolicy(context.TODO(), fakeClient, tc.policy)
			assert.NoError(t, err)
			assert.Len(t, groups, len(tc.expectedGroups))

			sort.SliceStable(groups, func(i, j int) bool {
				return groups[i].GetName() < groups[j].GetName()
			})

			sort.SliceStable(tc.expectedGroups, func(i, j int) bool {
				return tc.expectedGroups[i].GetName() < tc.expectedGroups[j].GetName()
			})
			for i := range groups {
				assert.Equal(t, tc.expectedGroups[i].GetName(), groups[i].GetName())
				assert.Equal(t, tc.expectedGroups[i].GetNamespace(), groups[i].GetNamespace())
				assert.Equal(t, tc.expectedGroups[i].GetLabels()[SchedulePolicyLabelKey], groups[i].GetLabels()[SchedulePolicyLabelKey])
			}

		})
	}
}

func TestPodRescheduleTriggerPending(t *testing.T) {
	cases := []struct {
		name          string
		manifestPath  string
		shouldTrigger bool
	}{
		{
			name:          "pending unschedulable pod triggers",
			manifestPath:  "testdata/pod_pending_unschedulable.yaml",
			shouldTrigger: true,
		},
		{
			name:          "running unschedulable pod triggers (multi-cluster spread)",
			manifestPath:  "testdata/pod_running_unschedulable.yaml",
			shouldTrigger: true, // This would fail with early exit optimization
		},
		{
			name:          "pending schedulable pod does not trigger",
			manifestPath:  "testdata/pod_pending_schedulable.yaml",
			shouldTrigger: false,
		},
		{
			name:          "running schedulable pod does not trigger",
			manifestPath:  "testdata/pod_running_schedulable.yaml",
			shouldTrigger: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod := newEmptyUnstructured(schema.GroupVersionKind{
				Group:   "",
				Version: "v1",
				Kind:    PodKind,
			})
			elotlk8s.LoadResourceFromYaml(t, tc.manifestPath, pod)
			triggered, _ := podRescheduleTriggerPending(pod)
			assert.Equal(t, tc.shouldTrigger, triggered)
		})
	}
}

func TestDeploymentRescheduleTrigger(t *testing.T) {
	cases := []struct {
		manifestPath  string
		shouldTrigger bool
	}{
		{
			manifestPath:  "testdata/deployment_status_unavailable.yaml",
			shouldTrigger: true,
		},
		{
			manifestPath:  "testdata/deployment_status_available.yaml",
			shouldTrigger: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.manifestPath, func(t *testing.T) {
			deploy := newEmptyUnstructured(schema.GroupVersionKind{
				Group:   appsv1.GroupName,
				Version: appsv1.SchemeGroupVersion.Version,
				Kind:    DeploymentKind,
			})
			elotlk8s.LoadResourceFromYaml(t, tc.manifestPath, deploy)
			triggered, _, _ := deploymentRescheduleTrigger(deploy)
			assert.Equal(t, tc.shouldTrigger, triggered)
		})
	}
}

func TestJobRescheduleTrigger(t *testing.T) {
	cases := []struct {
		manifestPath  string
		shouldTrigger bool
	}{
		{
			manifestPath:  "testdata/job_status_running.yaml",
			shouldTrigger: true,
		},
		{
			manifestPath:  "testdata/job_status_complete.yaml",
			shouldTrigger: false,
		},
		{
			manifestPath:  "testdata/job_status_failed.yaml",
			shouldTrigger: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.manifestPath, func(t *testing.T) {
			job := newEmptyUnstructured(schema.GroupVersionKind{
				Group:   batchv1.GroupName,
				Version: batchv1.SchemeGroupVersion.Version,
				Kind:    JobKind,
			})
			elotlk8s.LoadResourceFromYaml(t, tc.manifestPath, job)
			triggered, _, _ := jobRescheduleTrigger(job)
			assert.Equal(t, tc.shouldTrigger, triggered)
		})
	}
}

func TestSortClusterListWithPreferredClusterFirst(t *testing.T) {
	clusterList := []clusterv1alpha1.Cluster{
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster-4"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "cluster-5"}},
	}

	cases := []struct {
		name             string
		preferredCluster string
		list             []clusterv1alpha1.Cluster
		expectedList     []clusterv1alpha1.Cluster
	}{
		{
			name:             "preferred cluster in the list",
			preferredCluster: "cluster-4",
			list:             clusterList,
			expectedList: []clusterv1alpha1.Cluster{
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-4"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-5"}},
			},
		},
		{
			name:             "list already sorted",
			preferredCluster: "cluster-1",
			list:             clusterList,
			expectedList: []clusterv1alpha1.Cluster{
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-4"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-5"}},
			},
		},
		{
			name:             "preferred not in the list",
			preferredCluster: "cluster-999",
			list:             clusterList,
			expectedList: []clusterv1alpha1.Cluster{
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-4"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-5"}},
			},
		},
		{
			name:             "preferred empty",
			preferredCluster: "",
			list:             clusterList,
			expectedList: []clusterv1alpha1.Cluster{
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-2"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-3"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-4"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "cluster-5"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sortClusterListWithPreferredClusterFirst(tc.preferredCluster, tc.list)
			assert.Equal(t, len(tc.expectedList), len(got))
			for i := range tc.expectedList {
				assert.Equal(t, tc.expectedList[i].GetName(), got[i].GetName())
			}
		})
	}
}

// newObjectWithStatus returns an unstructured object of the given kind with the given status.
func newObjectWithStatus(kind string, status map[string]interface{}) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{"status": status}}
	u.SetKind(kind)
	u.SetNamespace("default")
	u.SetName("test")
	return u
}

// readyCondition returns a status.conditions list holding one Ready condition.
func readyCondition(status, reason string) []interface{} {
	return []interface{}{map[string]interface{}{"type": "Ready", "status": status, "reason": reason}}
}

// A spread annotation that places an object on more than one cluster turns off the
// reschedule triggers below, because they assume the object is on a single cluster.
const multiClusterSpread = "cluster-1=3,cluster-2=2::Divide"

// statefulSetRescheduleTrigger fires unless all requested replicas are available, ready, current and updated.
func TestStatefulSetRescheduleTrigger(t *testing.T) {
	status := func(ready int64) map[string]interface{} {
		return map[string]interface{}{
			"replicas": int64(3), "availableReplicas": int64(3), "readyReplicas": ready,
			"currentReplicas": int64(3), "updatedReplicas": int64(3),
		}
	}

	triggered, _, _ := statefulSetRescheduleTrigger(newObjectWithStatus(StatefulSetKind, status(3)))
	assert.False(t, triggered, "all replicas ready")

	triggered, _, _ = statefulSetRescheduleTrigger(newObjectWithStatus(StatefulSetKind, status(2)))
	assert.True(t, triggered, "one replica not ready")

	triggered, _, _ = statefulSetRescheduleTrigger(newObjectWithStatus(StatefulSetKind, map[string]interface{}{}))
	assert.True(t, triggered, "no replicas yet")
}

// rayObjectRescheduleTrigger fires when fewer Ray workers are available than desired.
// Each Ray kind keeps the worker counts at a different place in its status.
func TestRayObjectRescheduleTrigger(t *testing.T) {
	workers := func(desired, available int64) map[string]interface{} {
		return map[string]interface{}{"desiredWorkerReplicas": desired, "availableWorkerReplicas": available}
	}

	t.Run("RayCluster", func(t *testing.T) {
		triggered, _ := rayObjectRescheduleTrigger(newObjectWithStatus(RayClusterKind, workers(2, 1)))
		assert.True(t, triggered)

		triggered, _ = rayObjectRescheduleTrigger(newObjectWithStatus(RayClusterKind, workers(2, 2)))
		assert.False(t, triggered)
	})

	t.Run("RayJob", func(t *testing.T) {
		job := newObjectWithStatus(RayJobKind, map[string]interface{}{"rayClusterStatus": workers(2, 1)})

		triggered, _ := rayObjectRescheduleTrigger(job)
		assert.True(t, triggered)
	})

	t.Run("RayService uses the pending cluster while one is being created", func(t *testing.T) {
		service := newObjectWithStatus(RayServiceKind, map[string]interface{}{
			"activeServiceStatus": map[string]interface{}{"rayClusterStatus": workers(2, 2)},
			"pendingServiceStatus": map[string]interface{}{
				"rayClusterName": "pending-cluster", "rayClusterStatus": workers(2, 0),
			},
		})

		triggered, _ := rayObjectRescheduleTrigger(service)
		assert.True(t, triggered)
	})

	t.Run("skipped for a Ray cluster spread across clusters", func(t *testing.T) {
		cluster := newObjectWithStatus(RayClusterKind, workers(2, 1))
		cluster.SetAnnotations(map[string]string{SpreadAcrossAnnotation: "cluster-1=1@head,cluster-2=1@worker::Divide"})

		triggered, _ := rayObjectRescheduleTrigger(cluster)
		assert.False(t, triggered)
	})
}

// nimServiceRescheduleTrigger fires while a NIMService is not in the Ready state.
func TestNIMServiceRescheduleTrigger(t *testing.T) {
	ready := newObjectWithStatus("NIMService", map[string]interface{}{"state": "Ready"})
	notReady := newObjectWithStatus("NIMService", map[string]interface{}{"state": "NotReady"})
	spread := newObjectWithStatus("NIMService", map[string]interface{}{"state": "NotReady"})
	spread.SetAnnotations(map[string]string{SpreadAcrossAnnotation: multiClusterSpread})

	triggered, _ := nimServiceRescheduleTrigger(ready)
	assert.False(t, triggered)

	triggered, _ = nimServiceRescheduleTrigger(notReady)
	assert.True(t, triggered)

	triggered, _ = nimServiceRescheduleTrigger(spread)
	assert.False(t, triggered)
}

// inferenceServiceRescheduleTrigger fires when a KServe InferenceService has a Ready=False condition.
func TestInferenceServiceRescheduleTrigger(t *testing.T) {
	notReady := newObjectWithStatus("InferenceService", map[string]interface{}{"conditions": readyCondition("False", "")})
	ready := newObjectWithStatus("InferenceService", map[string]interface{}{"conditions": readyCondition("True", "")})

	triggered, _ := inferenceServiceRescheduleTrigger(notReady)
	assert.True(t, triggered)

	triggered, _ = inferenceServiceRescheduleTrigger(ready)
	assert.False(t, triggered)
}

// dgdRescheduleTrigger fires only when a DynamoGraphDeployment is not ready because some of
// its resources are not ready.
func TestDGDRescheduleTrigger(t *testing.T) {
	resourcesNotReady := newObjectWithStatus("DynamoGraphDeployment",
		map[string]interface{}{"conditions": readyCondition("False", "some_resources_are_not_ready")})
	otherReason := newObjectWithStatus("DynamoGraphDeployment",
		map[string]interface{}{"conditions": readyCondition("False", "other")})

	triggered, _ := dgdRescheduleTrigger(resourcesNotReady)
	assert.True(t, triggered)

	triggered, _ = dgdRescheduleTrigger(otherReason)
	assert.False(t, triggered)
}

// jobsetRescheduleTrigger fires when a running JobSet has fewer ready than active jobs.
func TestJobSetRescheduleTrigger(t *testing.T) {
	jobStatus := func(ready, active int64) []interface{} {
		return []interface{}{map[string]interface{}{"ready": ready, "active": active}}
	}

	triggered, _ := jobsetRescheduleTrigger(newObjectWithStatus("JobSet",
		map[string]interface{}{"replicatedJobsStatus": jobStatus(1, 2)}))
	assert.True(t, triggered, "one active job not ready")

	triggered, _ = jobsetRescheduleTrigger(newObjectWithStatus("JobSet",
		map[string]interface{}{"replicatedJobsStatus": jobStatus(2, 2)}))
	assert.False(t, triggered, "all active jobs ready")

	triggered, _ = jobsetRescheduleTrigger(newObjectWithStatus("JobSet",
		map[string]interface{}{"terminalState": "Completed", "replicatedJobsStatus": jobStatus(0, 2)}))
	assert.False(t, triggered, "JobSet has finished")
}

// lwsRescheduleTrigger fires when a LeaderWorkerSet has fewer ready replicas than spec.replicas.
func TestLWSRescheduleTrigger(t *testing.T) {
	lws := func(desired, ready int64) *unstructured.Unstructured {
		u := newObjectWithStatus("LeaderWorkerSet", map[string]interface{}{"readyReplicas": ready})
		u.Object["spec"] = map[string]interface{}{"replicas": desired}
		return u
	}

	triggered, _ := lwsRescheduleTrigger(lws(2, 1))
	assert.True(t, triggered)

	triggered, _ = lwsRescheduleTrigger(lws(2, 2))
	assert.False(t, triggered)
}

// pyTorchJobRescheduleTrigger fires until a PyTorchJob has a completion time.
func TestPyTorchJobRescheduleTrigger(t *testing.T) {
	running := newObjectWithStatus("PyTorchJob", map[string]interface{}{})
	completed := newObjectWithStatus("PyTorchJob", map[string]interface{}{"completionTime": "2026-10-25T10:00:00Z"})

	triggered, _ := pyTorchJobRescheduleTrigger(running)
	assert.True(t, triggered)

	triggered, _ = pyTorchJobRescheduleTrigger(completed)
	assert.False(t, triggered)
}
