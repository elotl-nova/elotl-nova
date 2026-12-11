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

	"github.com/stretchr/testify/assert"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

func TestSchedulerReconciler_createOrUpdateScheduleGroup(t *testing.T) {
	clusterName := "two"
	clusterDetails := &ClusterDetails{
		Provider:          "kind",
		KubernetesVersion: "v1.22.0",
		KubernetesCluster: "two",
	}
	labels := createLabelSetFromClusterDetails(clusterName, clusterDetails)
	groupingKey := "group"

	schedulePolicy := policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "policy1",
		},
		Spec: policyv1alpha1.SchedulePolicySpec{
			NamespaceSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"kubernetes.io/metadata.name": "default",
				},
			},
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{
						MatchLabels: map[string]string{"foo": "bar"},
					},
				},
			},
			GroupBy: &policyv1alpha1.GroupBy{
				LabelKey: groupingKey,
			},
		},
	}

	podRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   corev1.SchemeGroupVersion.Group,
			Version: corev1.SchemeGroupVersion.Version,
			Kind:    PodKind,
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: "default",
			Name:      "pod1",
		},
	}
	emptyScheduleGroupName := "policy1-3"

	emptyScheduleGroup := &policyv1alpha1.ScheduleGroup{
		// this is an empty group
		ObjectMeta: metav1.ObjectMeta{
			Name: emptyScheduleGroupName,
			Labels: map[string]string{
				SchedulePolicyLabelKey: schedulePolicy.GetName(),
				groupingKey:            "B",
			},
		},
		Policy: policyv1alpha1.NamespacedName{
			Name:      schedulePolicy.GetName(),
			Namespace: "default",
		},
	}
	scheduleGroupAname := "policy1-050c5d5e"
	scheduleGroupA := &policyv1alpha1.ScheduleGroup{
		// this is an active group
		ObjectMeta: metav1.ObjectMeta{
			Name: scheduleGroupAname,
			Labels: map[string]string{
				SchedulePolicyLabelKey: schedulePolicy.GetName(),
				groupingKey:            "A",
			},
		},
		LastStatusUpdate: metav1.Now(),
		ObjectRefs: []policyv1alpha1.ObjectRef{
			{
				GroupVersionKind: metav1.GroupVersionKind{
					Group:   corev1.SchemeGroupVersion.Group,
					Version: corev1.SchemeGroupVersion.Version,
					Kind:    PodKind,
				},
				NamespacedName: policyv1alpha1.NamespacedName{
					Namespace: "default",
					Name:      "different-pod",
				},
			},
		},
		Policy: policyv1alpha1.NamespacedName{
			Name:      schedulePolicy.GetName(),
			Namespace: "default",
		},
	}
	scheduleGroupWithPodRefName := "policy1-1"

	scheduleGroupWithPodRef := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:   scheduleGroupWithPodRefName,
			Labels: map[string]string{SchedulePolicyLabelKey: schedulePolicy.GetName()},
		},
		ObjectRefs: []policyv1alpha1.ObjectRef{
			podRef,
		},
		Policy: policyv1alpha1.NamespacedName{
			Name:      schedulePolicy.GetName(),
			Namespace: "default",
		},
		Scheduled: true,
	}

	cases := []struct {
		name                string
		objectLabels        map[string]string
		policy              policyv1alpha1.SchedulePolicy
		scheduleGroups      []policyv1alpha1.ScheduleGroup
		expectedErr         error
		expectScheduleGroup func(t *testing.T, c client.Client)
		expectEvent         func(t *testing.T, eventRecorder *eventRecorderMock)
	}{
		{
			name:           "group not found",
			policy:         schedulePolicy,
			scheduleGroups: []policyv1alpha1.ScheduleGroup{},
			expectedErr:    GroupNotFoundErr(fmt.Errorf("no schedule group found for default/pod1")),
			expectScheduleGroup: func(t *testing.T, c client.Client) {
				sgList := &policyv1alpha1.ScheduleGroupList{}
				err := c.List(context.TODO(), sgList)
				assert.NoError(t, err)
				assert.Equal(t, 0, len(sgList.Items))
			},
			expectEvent: func(t *testing.T, eventRecorder *eventRecorderMock) {
				assert.Len(t, eventRecorder.events, 0)
			},
		},
		{
			name:   "schedule group owning an object exists",
			policy: schedulePolicy,
			scheduleGroups: []policyv1alpha1.ScheduleGroup{
				*scheduleGroupWithPodRef, // policy1-1
				*scheduleGroupA,          // policy1-050c5d5e
				*emptyScheduleGroup,      // policy1-3
			},
			objectLabels: map[string]string{"foo": "bar", groupingKey: "A"},
			expectedErr:  nil,
			expectScheduleGroup: func(t *testing.T, c client.Client) {
				sgList := &policyv1alpha1.ScheduleGroupList{}
				err := c.List(context.TODO(), sgList)
				assert.NoError(t, err)
				assertObjectRefInScheduleGroup(t, scheduleGroupWithPodRefName, podRef, sgList)
			},
			expectEvent: func(t *testing.T, eventRecorder *eventRecorderMock) {
				assert.Len(t, eventRecorder.events, 0)
			},
		},
		{
			name:   "obj added to newly created schedule group",
			policy: schedulePolicy,
			scheduleGroups: []policyv1alpha1.ScheduleGroup{
				*scheduleGroupA,
				*emptyScheduleGroup,
			},
			objectLabels: map[string]string{"foo": "bar", groupingKey: "A"},
			expectedErr:  nil,
			expectScheduleGroup: func(t *testing.T, c client.Client) {
				sgList := &policyv1alpha1.ScheduleGroupList{}
				err := c.List(context.TODO(), sgList)
				assert.NoError(t, err)
				assertObjectRefInScheduleGroup(t, scheduleGroupAname, podRef, sgList)
			},
			expectEvent: func(t *testing.T, eventRecorder *eventRecorderMock) {
				assert.Len(t, eventRecorder.events, 1)
				event := eventRecorder.events[0]
				assert.Equal(t, EventReasonAddedToGroup, event.reason)
				assert.Equal(t, corev1.EventTypeNormal, event.eventtype)
				assert.Equal(t, fmt.Sprintf("added to ScheduleGroup %s "+
					"which contains objects with groupBy.labelKey group=A", scheduleGroupAname),
					event.message,
				)
			},
		},
		{
			name:           "obj added to newly created schedule group",
			policy:         schedulePolicy,
			scheduleGroups: []policyv1alpha1.ScheduleGroup{},
			objectLabels:   map[string]string{"foo": "bar", groupingKey: "A"},
			expectedErr:    nil,
			expectScheduleGroup: func(t *testing.T, c client.Client) {
				sgList := &policyv1alpha1.ScheduleGroupList{}
				err := c.List(context.TODO(), sgList)
				assert.NoError(t, err)
				assertObjectRefInScheduleGroup(t, "policy1-4e4a6204", podRef, sgList)
			},
			expectEvent: func(t *testing.T, eventRecorder *eventRecorderMock) {
				assert.Len(t, eventRecorder.events, 1)
				event := eventRecorder.events[0]
				assert.Equal(t, EventReasonAddedToGroup, event.reason)
				assert.Equal(t, corev1.EventTypeNormal, event.eventtype)
				assert.Equal(t, ""+
					"added to newly created ScheduleGroup policy1-4e4a6204 "+
					"containing objects with groupBy.labelKey group=A",
					event.message,
				)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClient := runtimefake.NewClientBuilder().Build()
			_ = clusterv1alpha1.Install(fakeClient.Scheme())
			_ = policyv1alpha1.Install(fakeClient.Scheme())
			eventRecorder := &eventRecorderMock{}
			sr := &ScheduleReconciler{
				Context:       context.TODO(),
				Client:        fakeClient,
				EventRecorder: eventRecorder,
				ClusterLister: newFakeClusterLister(fakeClient),
			}

			// setup cluster object
			clusterObj := &clusterv1alpha1.Cluster{
				Spec: clusterv1alpha1.ClusterSpec{
					Name:              clusterName,
					KubernetesVersion: "v1.22.0",
					KubernetesCluster: "two",
					Provider:          "kind",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   clusterName,
					Labels: labels,
				},
				Status: clusterv1alpha1.ClusterStatus{
					Conditions:     []clusterv1alpha1.ClusterCondition{},
					LastUpdateTime: metav1.Now(),
				},
			}
			// create cluster object
			assert.NoError(t, fakeClient.Create(context.TODO(), clusterObj))

			// create schedule policy
			assert.NoError(t, fakeClient.Create(context.TODO(), &tc.policy))

			// create schedule groups
			for _, sg := range tc.scheduleGroups {
				assert.NoError(t, fakeClient.Create(context.TODO(), &sg))
			}

			// setup the pod
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod1",
					Namespace: "default",
				},
			}
			pod.SetLabels(tc.objectLabels)
			u, err := toUnstructured(pod)
			assert.NoError(t, err)
			u.SetGroupVersionKind(schema.GroupVersionKind{
				Kind:    PodKind,
				Version: corev1.SchemeGroupVersion.Version,
				Group:   corev1.SchemeGroupVersion.Group,
			})

			// create the pod
			assert.NoError(t, fakeClient.Create(context.TODO(), pod))

			// allow schedule reconciler to handle schedule group policy
			_, err = sr.createOrUpdateScheduleGroup(tc.policy, u)
			assert.Equal(t, tc.expectedErr, err)

			// check schedule group
			tc.expectScheduleGroup(t, fakeClient)
			tc.expectEvent(t, eventRecorder)
		})
	}
}

func assertObjectRefInScheduleGroup(t *testing.T, scheduleGroupName string, objRef policyv1alpha1.ObjectRef, sgList *policyv1alpha1.ScheduleGroupList) {
	t.Helper()
	for _, sg := range sgList.Items {
		switch sg.GetName() {
		case scheduleGroupName:
			assert.True(t, GroupHasObjectRefAlready(&sg, objRef), "objRef %s expected in group %s", objRef, sg.GetName())
		default:
			assert.False(t, GroupHasObjectRefAlready(&sg, objRef), "objRef %s not expected in group %s", objRef, sg.GetName())
		}
	}
}

func testMatchGVK(
	group, version, kind, objApiVersion, objKind string,
) bool {
	var gvk = schema.FromAPIVersionAndKind(objApiVersion, objKind)
	return matchGVK(
		&policyv1alpha1.GroupVersionKind{
			Group:   group,
			Version: version,
			Kind:    kind,
		},
		&gvk,
	)
}

func TestMatchGVK(t *testing.T) {
	assert.True(t, testMatchGVK("", "", "", "core/v1", "Pod"))
	assert.True(t, testMatchGVK("", "", "", "v1", "Pod"))
	assert.True(t, testMatchGVK("core", "", "", "v1", "Pod"))
	assert.True(t, testMatchGVK("core", "v1", "", "v1", "Pod"))
	assert.True(t, testMatchGVK("core", "v1", "Pod", "v1", "Pod"))
	assert.True(t, testMatchGVK("core", "", "", "core/v1", "Pod"))
	assert.True(t, testMatchGVK("core", "v1", "", "core/v1", "Pod"))
	assert.True(t, testMatchGVK("core", "v1", "Pod", "core/v1", "Pod"))

	assert.False(t, testMatchGVK("foobar", "v1", "Pod", "v1", "Pod"))
	assert.False(t, testMatchGVK("core", "v2", "Pod", "v1", "Pod"))
	assert.False(t, testMatchGVK("core", "v1", "Pod", "v1", "ConfigMap"))
}

func buildPolicy(
	labels map[string]string,
	kinds []policyv1alpha1.GroupVersionKind,
) *policyv1alpha1.SchedulePolicy {
	return &policyv1alpha1.SchedulePolicy{
		Spec: policyv1alpha1.SchedulePolicySpec{
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					metav1.LabelSelector{
						MatchLabels: labels,
					},
				},
				Kinds: kinds,
			},
		},
	}
}

func TestApplyObjectSpreadMutations(t *testing.T) {
	deploy := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":        "test",
			"labels":      map[string]interface{}{"user-label": "keep"},
			"annotations": map[string]interface{}{"user-annotation": "keep"},
		},
		"spec": map[string]interface{}{"replicas": int64(6)},
	}}

	applyObjectSpreadMutations(deploy, "cluster-a", map[string]int64{"cluster-a": 2, "cluster-b": 4})

	v, found, _ := unstructured.NestedInt64(deploy.Object, "spec", "replicas")
	assert.True(t, found)
	assert.Equal(t, int64(2), v, "per-cluster replica count should be applied")
	assert.Equal(t, "true", deploy.GetLabels()[SpreadProductLabel])
	assert.Equal(t, "test", deploy.GetAnnotations()[MergeStatusTrialAnnotation])
	assert.Equal(t, "keep", deploy.GetLabels()["user-label"])
	assert.Equal(t, "keep", deploy.GetAnnotations()["user-annotation"])

	job := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   map[string]interface{}{"name": "test-job"},
		"spec":       map[string]interface{}{"parallelism": int64(9)},
	}}

	applyObjectSpreadMutations(job, "cluster-b", map[string]int64{"cluster-a": 4, "cluster-b": 5})

	p, found, _ := unstructured.NestedInt64(job.Object, "spec", "parallelism")
	assert.True(t, found)
	assert.Equal(t, int64(5), p, "per-cluster parallelism should be applied")
}

// Fieldpath overrides must reach arbitrary nested paths, e.g. a CronJob's
// spec.jobTemplate.spec.parallelism.
func TestApplyObjectSpreadMutations_CronJobFieldPathOverride(t *testing.T) {
	overridesJSON := `[{"topologyValue":"cluster-a","resources":[{` +
		`"apiVersion":"batch/v1","kind":"CronJob","namespace":"default","name":"cj",` +
		`"override":[{"fieldPath":"spec.jobTemplate.spec.parallelism","value":{"staticValue":"2"}}]}]}]`

	newCronJob := func() *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "batch/v1",
			"kind":       "CronJob",
			"metadata": map[string]interface{}{
				"name":      "cj",
				"namespace": "default",
				"annotations": map[string]interface{}{
					SpreadPerClusterOverrides: overridesJSON,
				},
			},
			"spec": map[string]interface{}{
				"schedule": "* * * * *",
				"jobTemplate": map[string]interface{}{
					"spec": map[string]interface{}{"parallelism": int64(1)},
				},
			},
		}}
	}

	// StaticValue is a string, so fieldpath.SetValue writes "2" (not int32) —
	// pre-existing override-mechanism behavior.
	matched := newCronJob()
	applyObjectSpreadMutations(matched, "cluster-a", nil)
	v, found, _ := unstructured.NestedString(matched.Object, "spec", "jobTemplate", "spec", "parallelism")
	assert.True(t, found)
	assert.Equal(t, "2", v, "fieldpath override must reach the nested jobTemplate spec")

	// Other clusters are unaffected.
	unmatched := newCronJob()
	applyObjectSpreadMutations(unmatched, "cluster-b", nil)
	p, found, _ := unstructured.NestedInt64(unmatched.Object, "spec", "jobTemplate", "spec", "parallelism")
	assert.True(t, found)
	assert.Equal(t, int64(1), p, "override for another cluster must not apply")
}

func TestFetchFullObject_NilDynamicClient(t *testing.T) {
	sr := &ScheduleReconciler{DynamicClient: nil}
	slim := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]interface{}{"name": "test"},
	}}

	full, err := sr.fetchFullObject(context.Background(), slim)
	assert.NoError(t, err)
	assert.Equal(t, slim, full, "nil DynamicClient should return the object content unchanged")
	assert.NotSame(t, slim, full, "must return a copy so callers can mutate safely")
}

func TestFetchFullObject_SkipsFetchForNonProjectedKinds(t *testing.T) {
	// Empty fake client: any GET would fail. Non-projected kinds keep their
	// full spec in the cache and must be copied without an API call.
	fakeClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(), map[schema.GroupVersionResource]string{},
	)
	sr := &ScheduleReconciler{DynamicClient: fakeClient}

	for _, obj := range []*unstructured.Unstructured{
		{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Service",
			"metadata":   map[string]interface{}{"name": "svc", "namespace": "default"},
			"spec":       map[string]interface{}{"clusterIP": "None"},
		}},
		{Object: map[string]interface{}{
			"apiVersion": "example.com/v1",
			"kind":       "Ox", // plural would be "oxes"; a guessed GET would 404
			"metadata":   map[string]interface{}{"name": "ox", "namespace": "default"},
			"spec":       map[string]interface{}{"field": "value"},
		}},
	} {
		full, err := sr.fetchFullObject(context.Background(), obj)
		assert.NoError(t, err, "kind %s", obj.GetKind())
		assert.Equal(t, obj, full, "kind %s", obj.GetKind())
		assert.NotSame(t, obj, full, "kind %s must be copied", obj.GetKind())
	}
}

func TestFetchFullObject_FakeDynamicClient(t *testing.T) {
	// Create a fake dynamic client and pre-populate a Deployment object.
	fullObj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "42",
		},
		"spec": map[string]interface{}{
			"replicas": int64(3),
			"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
			"template": map[string]interface{}{
				"spec": map[string]interface{}{
					"containers": []interface{}{
						map[string]interface{}{"name": "web", "image": "nginx"},
					},
				},
			},
		},
	}}

	gvrToListKind := map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}: "DeploymentList",
	}
	fakeClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(), gvrToListKind, fullObj,
	)

	sr := &ScheduleReconciler{DynamicClient: fakeClient}

	// The slim object has a stripped spec (like the informer cache would hold).
	slim := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":      "my-deploy",
			"namespace": "default",
		},
		"spec": map[string]interface{}{
			"replicas": int64(3),
		},
	}}
	slim.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	full, err := sr.fetchFullObject(context.Background(), slim)
	assert.NoError(t, err)
	assert.NotNil(t, full)

	// The fetched object should have the full spec, not the slim one.
	v, found, _ := unstructured.NestedInt64(full.Object, "spec", "replicas")
	assert.True(t, found)
	assert.Equal(t, int64(3), v)

	// The full object should retain fields the slim copy stripped.
	_, selectorFound, _ := unstructured.NestedMap(full.Object, "spec", "selector")
	assert.True(t, selectorFound, "full object should have selector (stripped in slim)")

	containers, _, _ := unstructured.NestedSlice(full.Object, "spec", "template", "spec", "containers")
	assert.Len(t, containers, 1, "full object should have containers")
}

func TestFetchFullObject_FakeDynamicClient_NotFound(t *testing.T) {
	gvrToListKind := map[schema.GroupVersionResource]string{
		{Group: "apps", Version: "v1", Resource: "deployments"}: "DeploymentList",
	}
	fakeClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(), gvrToListKind,
	)

	sr := &ScheduleReconciler{DynamicClient: fakeClient}

	slim := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]interface{}{"name": "missing", "namespace": "default"},
	}}
	slim.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	_, err := sr.fetchFullObject(context.Background(), slim)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "get Deployment default/missing")
}

func TestUpsertSchedule_SkipOnUnchangedResourceVersion(t *testing.T) {
	s := newTestScheme()
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	eventRecorder := &eventRecorderMock{}

	sr := &ScheduleReconciler{
		Context:       context.TODO(),
		Client:        fakeClient,
		EventRecorder: eventRecorder,
	}

	targetCluster := "test-cluster"
	clusterNS := clusterNamespace(targetCluster)

	// Create the cluster namespace (required for the schedule ConfigMap)
	assert.NoError(t, fakeClient.Create(context.TODO(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNS},
	}))

	// Workload with resourceVersion "100"
	workload := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "100",
		},
		"spec": map[string]interface{}{
			"replicas": int64(2),
			"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"labels": map[string]interface{}{"app": "web"}},
				"spec": map[string]interface{}{
					"containers": []interface{}{
						map[string]interface{}{"name": "web", "image": "nginx"},
					},
				},
			},
		},
	}}
	workload.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	// Pre-create schedule ConfigMap with same resourceVersion
	sName := scheduleName("Deployment", "default", "my-deploy")
	existingSchedule := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: clusterNS,
			Name:      sName,
		},
		Data: map[string]string{
			"resource-version": "100",
			"manifest-hash":    "original-hash",
		},
	}
	assert.NoError(t, fakeClient.Create(context.TODO(), existingSchedule))

	// Call upsertSchedule — resourceVersion matches, should skip
	err := sr.upsertSchedule(context.TODO(), targetCluster, workload, nil, existingSchedule)
	assert.NoError(t, err)

	// Verify ConfigMap was NOT updated (hash unchanged)
	fetched := &corev1.ConfigMap{}
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetched)
	assert.NoError(t, err)
	assert.Equal(t, "original-hash", fetched.Data["manifest-hash"], "should skip update when resourceVersion unchanged")
	assert.Equal(t, "100", fetched.Data["resource-version"])

	// Verify no events were recorded
	assert.Empty(t, eventRecorder.events)
}

// Regression: spread distribution can change without a resourceVersion bump;
// the fast path must not skip updates when mutators are present.
func TestUpsertSchedule_MutatorsBypassResourceVersionFastPath(t *testing.T) {
	s := newTestScheme()
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	eventRecorder := &eventRecorderMock{}

	sr := &ScheduleReconciler{
		Context:       context.TODO(),
		Client:        fakeClient,
		EventRecorder: eventRecorder,
	}

	targetCluster := "test-cluster"
	clusterNS := clusterNamespace(targetCluster)
	assert.NoError(t, fakeClient.Create(context.TODO(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNS},
	}))

	workload := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "100",
		},
		"spec": map[string]interface{}{"replicas": int64(6)},
	}}
	workload.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	// Existing schedule: same resourceVersion, old replica distribution.
	sName := scheduleName("Deployment", "default", "my-deploy")
	existingSchedule := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: clusterNS, Name: sName},
		Data: map[string]string{
			"resource-version": "100",
			"manifest-hash":    "hash-from-old-distribution",
		},
	}
	assert.NoError(t, fakeClient.Create(context.TODO(), existingSchedule))

	// New distribution assigns 2 replicas to this cluster.
	mutate := func(u *unstructured.Unstructured) {
		applyObjectSpreadMutations(u, targetCluster, map[string]int64{targetCluster: 2})
	}
	err := sr.upsertSchedule(context.TODO(), targetCluster, workload, nil, existingSchedule, mutate)
	assert.NoError(t, err)

	fetched := &corev1.ConfigMap{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetched))
	assert.NotEqual(t, "hash-from-old-distribution", fetched.Data["manifest-hash"],
		"schedule must be rewritten when the spread distribution changes, even with an unchanged resourceVersion")

	manifest, err := getWorkloadFromSchedule(fetched)
	assert.NoError(t, err)
	replicas, found, _ := unstructured.NestedInt64(manifest.Object, "spec", "replicas")
	assert.True(t, found)
	assert.Equal(t, int64(2), replicas, "manifest must carry the per-cluster replica count")

	// Mutations must apply to a copy, not the passed-in workload.
	origReplicas, _, _ := unstructured.NestedInt64(workload.Object, "spec", "replicas")
	assert.Equal(t, int64(6), origReplicas, "cached workload object must not be mutated")
}

// Regression: matching policy can change without a resourceVersion bump;
// the fast path must not keep stale policy identity in the schedule.
func TestUpsertSchedule_PolicyChangeBypassesResourceVersionFastPath(t *testing.T) {
	s := newTestScheme()
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	eventRecorder := &eventRecorderMock{}

	sr := &ScheduleReconciler{
		Context:       context.TODO(),
		Client:        fakeClient,
		EventRecorder: eventRecorder,
	}

	targetCluster := "test-cluster"
	clusterNS := clusterNamespace(targetCluster)
	assert.NoError(t, fakeClient.Create(context.TODO(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNS},
	}))

	workload := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "100",
		},
		"spec": map[string]interface{}{"replicas": int64(1)},
	}}
	workload.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	sName := scheduleName("Deployment", "default", "my-deploy")
	existingSchedule := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: clusterNS, Name: sName},
		Data: map[string]string{
			"resource-version":     "100",
			"manifest-hash":        "old-hash",
			"matching-policy-name": "old-policy",
			"matching-policy-id":   "old-uid",
		},
	}
	assert.NoError(t, fakeClient.Create(context.TODO(), existingSchedule))

	newPolicy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "new-policy", UID: "new-uid"},
	}
	err := sr.upsertSchedule(context.TODO(), targetCluster, workload, newPolicy, existingSchedule)
	assert.NoError(t, err)

	fetched := &corev1.ConfigMap{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetched))
	assert.Equal(t, "new-policy", fetched.Data["matching-policy-name"],
		"policy identity must be refreshed even when resourceVersion is unchanged")
	assert.Equal(t, "new-uid", fetched.Data["matching-policy-id"])
}

func TestUpsertSchedule_UpdatesOnResourceVersionChange(t *testing.T) {
	s := newTestScheme()
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	eventRecorder := &eventRecorderMock{}

	sr := &ScheduleReconciler{
		Context:       context.TODO(),
		Client:        fakeClient,
		EventRecorder: eventRecorder,
	}

	targetCluster := "test-cluster"
	clusterNS := clusterNamespace(targetCluster)

	// Create namespace
	assert.NoError(t, fakeClient.Create(context.TODO(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNS},
	}))

	// Workload with resourceVersion "200" (changed from "100")
	workload := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "200",
		},
		"spec": map[string]interface{}{
			"replicas": int64(2),
			"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"labels": map[string]interface{}{"app": "web"}},
				"spec": map[string]interface{}{
					"containers": []interface{}{
						map[string]interface{}{"name": "web", "image": "nginx"},
					},
				},
			},
		},
	}}
	workload.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	// Pre-create schedule with old resourceVersion
	sName := scheduleName("Deployment", "default", "my-deploy")
	existingSchedule := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: clusterNS,
			Name:      sName,
		},
		Data: map[string]string{
			"resource-version": "100",
			"manifest-hash":    "old-hash",
		},
	}
	assert.NoError(t, fakeClient.Create(context.TODO(), existingSchedule))

	// Call upsertSchedule — resourceVersion changed, should update
	err := sr.upsertSchedule(context.TODO(), targetCluster, workload, nil, existingSchedule)
	assert.NoError(t, err)

	// Verify ConfigMap WAS updated
	fetched := &corev1.ConfigMap{}
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetched)
	assert.NoError(t, err)
	assert.NotEqual(t, "old-hash", fetched.Data["manifest-hash"], "hash should be updated")
	assert.Equal(t, "200", fetched.Data["resource-version"], "resource-version should be updated")
	assert.NotEmpty(t, fetched.Data["manifest"], "manifest should be populated")
	assert.Equal(t, SchedulePending, fetched.Data["status"], "status should be pending")

	// Verify event was recorded
	assert.Len(t, eventRecorder.events, 1)
	assert.Equal(t, EventReasonWorkloadScheduled, eventRecorder.events[0].reason)
}

func TestUpsertSchedule_InitialInsert(t *testing.T) {
	s := newTestScheme()
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	eventRecorder := &eventRecorderMock{}

	sr := &ScheduleReconciler{
		Context:       context.TODO(),
		Client:        fakeClient,
		EventRecorder: eventRecorder,
	}

	targetCluster := "test-cluster"
	clusterNS := clusterNamespace(targetCluster)

	// Create the cluster namespace
	assert.NoError(t, fakeClient.Create(context.TODO(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNS},
	}))

	// Workload with resourceVersion "1"
	workload := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "1",
		},
		"spec": map[string]interface{}{
			"replicas": int64(2),
			"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"labels": map[string]interface{}{"app": "web"}},
				"spec": map[string]interface{}{
					"containers": []interface{}{
						map[string]interface{}{"name": "web", "image": "nginx"},
					},
				},
			},
		},
	}}
	workload.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	// Empty ConfigMap (Data == nil), as applySchedule creates it.
	sName := scheduleName("Deployment", "default", "my-deploy")
	emptySchedule := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: clusterNS,
			Name:      sName,
		},
	}
	assert.NoError(t, fakeClient.Create(context.TODO(), emptySchedule))

	// Call upsertSchedule — Data is nil, should NOT skip
	err := sr.upsertSchedule(context.TODO(), targetCluster, workload, nil, emptySchedule)
	assert.NoError(t, err)

	// Verify ConfigMap WAS populated with workload data
	fetched := &corev1.ConfigMap{}
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetched)
	assert.NoError(t, err)
	assert.NotEmpty(t, fetched.Data["manifest"], "manifest should be populated on initial insert")
	assert.Equal(t, "1", fetched.Data["resource-version"], "resource-version should be set")
	assert.NotEmpty(t, fetched.Data["manifest-hash"], "manifest-hash should be set")
	assert.Equal(t, SchedulePending, fetched.Data["status"], "status should be pending")
	assert.Equal(t, "Deployment", fetched.Data["kind"], "kind should be Deployment")

	// Verify event was recorded
	assert.Len(t, eventRecorder.events, 1)
	assert.Equal(t, EventReasonWorkloadScheduled, eventRecorder.events[0].reason)
}

func TestUpsertSchedule_SkipOnUnchangedHash(t *testing.T) {
	s := newTestScheme()
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	eventRecorder := &eventRecorderMock{}

	sr := &ScheduleReconciler{
		Context:       context.TODO(),
		Client:        fakeClient,
		EventRecorder: eventRecorder,
	}

	targetCluster := "test-cluster"
	clusterNS := clusterNamespace(targetCluster)

	// Create the cluster namespace
	assert.NoError(t, fakeClient.Create(context.TODO(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterNS},
	}))

	// Workload with resourceVersion "2" (changed from "1")
	workload := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":            "my-deploy",
			"namespace":       "default",
			"resourceVersion": "2",
		},
		"spec": map[string]interface{}{
			"replicas": int64(2),
			"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"labels": map[string]interface{}{"app": "web"}},
				"spec": map[string]interface{}{
					"containers": []interface{}{
						map[string]interface{}{"name": "web", "image": "nginx"},
					},
				},
			},
		},
	}}
	workload.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})

	// First call with resourceVersion "1" populates the schedule and its hash.
	firstWorkload := workload.DeepCopy()
	firstWorkload.SetResourceVersion("1")

	firstSchedule := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: clusterNS,
			Name:      scheduleName("Deployment", "default", "my-deploy"),
		},
	}
	assert.NoError(t, fakeClient.Create(context.TODO(), firstSchedule))

	// First call: resourceVersion "1" → initial insert
	err := sr.upsertSchedule(context.TODO(), targetCluster, firstWorkload, nil, firstSchedule)
	assert.NoError(t, err)

	// Read back to get the hash that was written
	fetched := &corev1.ConfigMap{}
	sName := scheduleName("Deployment", "default", "my-deploy")
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetched)
	assert.NoError(t, err)
	originalHash := fetched.Data["manifest-hash"]
	assert.NotEmpty(t, originalHash)

	// Clear the event recorder from the first call
	eventRecorder.events = nil

	// Second call: resourceVersion "2" but same manifest hash — must skip.
	err = sr.upsertSchedule(context.TODO(), targetCluster, workload, nil, fetched)
	assert.NoError(t, err)

	// Verify ConfigMap was NOT updated again
	fetchedAfter := &corev1.ConfigMap{}
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Namespace: clusterNS, Name: sName}, fetchedAfter)
	assert.NoError(t, err)
	assert.Equal(t, originalHash, fetchedAfter.Data["manifest-hash"], "hash should remain unchanged when manifest content is the same")

	// Verify no events were recorded for the skip
	assert.Empty(t, eventRecorder.events, "no events should be recorded when hash skip triggers")
}

func TestGetPolicy(t *testing.T) {
	var policy1 = buildPolicy(
		map[string]string{"foo": "bar"},
		[]policyv1alpha1.GroupVersionKind{
			{Kind: "Pod"},
			{Kind: "ConfigMap"},
		},
	)
	var policy2 = buildPolicy(
		map[string]string{"foo": "bar"},
		[]policyv1alpha1.GroupVersionKind{
			{Kind: "Namespace"},
		},
	)
	var policies = []*policyv1alpha1.SchedulePolicy{policy1, policy2}

	var pod = &unstructured.Unstructured{}
	pod.SetAPIVersion("core/v1")
	pod.SetKind("Pod")
	pod.SetLabels(map[string]string{"foo": "bar"})
	assert.Equal(t, policy1, GetPolicy(pod, policies))

	var namespace = &unstructured.Unstructured{}
	namespace.SetAPIVersion("core/v1")
	namespace.SetKind("Namespace")
	namespace.SetLabels(map[string]string{"foo": "bar"})
	assert.Equal(t, policy2, GetPolicy(namespace, policies))

	var badPod = &unstructured.Unstructured{}
	badPod.SetAPIVersion("core/v1")
	badPod.SetKind("Pod")
	badPod.SetLabels(map[string]string{"bad": "label"})

	assert.Nil(t, GetPolicy(badPod, policies))

	var deploy = &unstructured.Unstructured{}
	deploy.SetAPIVersion("apps/v1")
	deploy.SetKind("Deployment")
	deploy.SetLabels(map[string]string{"foo": "bar"})

	assert.Nil(t, GetPolicy(deploy, policies))
}

func TestFindTargetClusterForceGroupByKeepsCacheAndSpec(t *testing.T) {
	ctx := context.Background()

	// makeDeploy builds a Deployment; image=="" yields the slimmed cache view.
	makeDeploy := func(image string) *unstructured.Unstructured {
		d := &unstructured.Unstructured{}
		d.SetAPIVersion("apps/v1")
		d.SetKind("Deployment")
		d.SetNamespace("default")
		d.SetName("my-deploy")
		d.SetLabels(map[string]string{"app": "web"})
		container := map[string]interface{}{"name": "web"}
		if image != "" {
			container["image"] = image
		}
		_ = unstructured.SetNestedSlice(d.Object,
			[]interface{}{container}, "spec", "template", "spec", "containers")
		return d
	}

	fakeClient := runtimefake.NewClientBuilder().
		WithObjects(makeDeploy("nginx:latest")).Build()
	_ = clusterv1alpha1.Install(fakeClient.Scheme())
	sr := &ScheduleReconciler{
		Context:       ctx,
		Client:        fakeClient,
		ClusterLister: newFakeClusterLister(fakeClient),
	}

	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "policy-1"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{"app": "web"}},
				},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}

	// skipGroupPolicyUpdate=true: exercise the label write without group creation.
	cacheAliased := makeDeploy("")
	_, matched := sr.FindTargetCluster(cacheAliased,
		[]*policyv1alpha1.SchedulePolicy{policy}, true)
	assert.Equal(t, policy, matched)

	// Caller's (cache) object is not mutated and the stored spec is kept:
	// only the label is patched, not the projected cache object rewritten.
	_, found := cacheAliased.GetLabels()[ForceGroupByKey]
	assert.False(t, found, "input cache object must not be modified")

	stored := makeDeploy("")
	nsName := types.NamespacedName{Namespace: "default", Name: "my-deploy"}
	assert.NoError(t, fakeClient.Get(ctx, nsName, stored))
	assert.Equal(t, "Deployment-default-my-deploy",
		stored.GetLabels()[ForceGroupByKey])
	containers, containersFound, err := unstructured.NestedSlice(
		stored.Object, "spec", "template", "spec", "containers")
	assert.NoError(t, err)
	assert.True(t, containersFound)
	assert.Equal(t, "nginx:latest",
		containers[0].(map[string]interface{})["image"],
		"workload spec must be preserved")
}

func TestFindTargetClusterForceGroupByStillGroupsNewObject(t *testing.T) {
	ctx := context.Background()

	makeDeploy := func() *unstructured.Unstructured {
		d := &unstructured.Unstructured{}
		d.SetAPIVersion("apps/v1")
		d.SetKind("Deployment")
		d.SetNamespace("default")
		d.SetName("my-deploy")
		d.SetLabels(map[string]string{"app": "web"})
		return d
	}

	fakeClient := runtimefake.NewClientBuilder().WithObjects(makeDeploy()).Build()
	_ = clusterv1alpha1.Install(fakeClient.Scheme())
	_ = policyv1alpha1.Install(fakeClient.Scheme())
	sr := &ScheduleReconciler{
		Context:       ctx,
		Client:        fakeClient,
		EventRecorder: &eventRecorderMock{},
		ClusterLister: newFakeClusterLister(fakeClient),
	}

	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "policy-1"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{"app": "web"}},
				},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}

	// skipGroupPolicyUpdate=false is the placement path: besides persisting the
	// label, the object must still be assigned to a ForceGroupBy-keyed group.
	obj := makeDeploy() // no ForceGroupByKey label yet
	_, matched := sr.FindTargetCluster(obj,
		[]*policyv1alpha1.SchedulePolicy{policy}, false)
	assert.Equal(t, policy, matched)

	_, found := obj.GetLabels()[ForceGroupByKey]
	assert.False(t, found, "input cache object must not be modified")

	groupList := &policyv1alpha1.ScheduleGroupList{}
	assert.NoError(t, fakeClient.List(ctx, groupList))
	assert.Len(t, groupList.Items, 1,
		"a ForceGroupBy-keyed ScheduleGroup must be created")
	assert.Equal(t, "Deployment-default-my-deploy",
		groupList.Items[0].GetLabels()[ForceGroupByKey])
}
