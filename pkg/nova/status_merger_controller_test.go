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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	nimv1alpha1 "github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// The tests below merge the status of workload "web" in namespace "default".

var (
	mergerDeploymentGVK  = schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: DeploymentKind}
	mergerStatefulSetGVK = schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: StatefulSetKind}
	mergerReplicaSetGVK  = schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: ReplicaSetKind}
	mergerJobGVK         = schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: JobKind}
	mergerServiceGVK     = schema.GroupVersionKind{Version: "v1", Kind: ServiceKind}
	mergerNIMServiceGVK  = schema.GroupVersionKind{Group: "apps.nvidia.com", Version: "v1alpha1", Kind: NIMServiceKind}
	mergerNIMCacheGVK    = schema.GroupVersionKind{Group: "apps.nvidia.com", Version: "v1alpha1", Kind: NIMCacheKind}
)

// mergerStatusCM returns a status ConfigMap for "web" as the agent of cluster writes it: the status
// is JSON-encoded, then base64-encoded, under Data["status"].
func mergerStatusCM(name, cluster string, gvk schema.GroupVersionKind, status any) *corev1.ConfigMap {
	encoded, err := json.Marshal(status)
	if err != nil {
		panic(err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: SpecialNamespaceForStatusCMs,
			Labels: map[string]string{
				MergeStatusLabelNamespace:  "default",
				MergeStatusLabelObjectName: "web",
				MergeStatusClusterOrigin:   cluster,
				MergeStatusGroupLabel:      gvk.Group,
				MergeStatusVersionLabel:    gvk.Version,
				MergeStatusKindLabel:       gvk.Kind,
			},
		},
		Data: map[string]string{"status": base64.StdEncoding.EncodeToString(encoded)},
	}
}

func mergerStatusList(cms ...*corev1.ConfigMap) *corev1.ConfigMapList {
	list := &corev1.ConfigMapList{}
	for _, cm := range cms {
		list.Items = append(list.Items, *cm)
	}
	return list
}

// mergerWorkload returns the control plane copy of "web" with the given kind.
func mergerWorkload(gvk schema.GroupVersionKind) *unstructured.Unstructured {
	u := newEmptyUnstructured(gvk)
	u.SetName("web")
	u.SetNamespace("default")
	return u
}

// mergeStatuses merges the status ConfigMaps into a copy of "web" and returns the merged status.
func mergeStatuses(t *testing.T, workload *unstructured.Unstructured, cms ...*corev1.ConfigMap) map[string]any {
	t.Helper()
	merged := mergeStatusFromManyObjects(mergerStatusList(cms...), workload)
	require.NotNil(t, merged, "merge returned nil")
	status, found, err := unstructured.NestedMap(merged.Object, "status")
	require.NoError(t, err)
	require.True(t, found, "merged object has no status")
	return status
}

func conditionField(t *testing.T, status map[string]any, field string) []string {
	t.Helper()
	conds, _, err := unstructured.NestedSlice(status, "conditions")
	require.NoError(t, err)
	values := make([]string, 0, len(conds))
	for _, c := range conds {
		values = append(values, c.(map[string]any)[field].(string))
	}
	return values
}

func TestDecodeStatusData(t *testing.T) {
	t.Run("decodes the status", func(t *testing.T) {
		cm := mergerStatusCM("cm", "cluster-a", mergerDeploymentGVK, map[string]any{"replicas": 1})

		got := decodeStatusData(*cm)

		require.NotNil(t, got)
		assert.JSONEq(t, `{"replicas":1}`, string(*got))
	})

	t.Run("skips a ConfigMap being deleted", func(t *testing.T) {
		cm := mergerStatusCM("cm", "cluster-a", mergerDeploymentGVK, map[string]any{"replicas": 1})
		cm.DeletionTimestamp = ptr.To(metav1.Now())

		assert.Nil(t, decodeStatusData(*cm))
	})

	t.Run("skips invalid base64", func(t *testing.T) {
		cm := mergerStatusCM("cm", "cluster-a", mergerDeploymentGVK, nil)
		cm.Data["status"] = "not base64!"

		assert.Nil(t, decodeStatusData(*cm))
	})
}

func TestMergeStatusFromManyObjectsReturnsNilForUnsupportedKind(t *testing.T) {
	podGVK := schema.GroupVersionKind{Version: "v1", Kind: PodKind}
	list := mergerStatusList(mergerStatusCM("cm", "cluster-a", podGVK, map[string]any{"phase": "Running"}))

	assert.Nil(t, mergeStatusFromManyObjects(list, mergerWorkload(podGVK)))
}

func TestMergeDeploymentStatus(t *testing.T) {
	status := mergeStatuses(t, mergerWorkload(mergerDeploymentGVK),
		mergerStatusCM("a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{
			Replicas: 3, ReadyReplicas: 3, AvailableReplicas: 3, UpdatedReplicas: 3,
			Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Message: "ok"}},
		}),
		mergerStatusCM("b", "cluster-b", mergerDeploymentGVK, appsv1.DeploymentStatus{
			Replicas: 2, ReadyReplicas: 1, AvailableReplicas: 1, UnavailableReplicas: 1, UpdatedReplicas: 2,
		}),
	)

	assert.EqualValues(t, 5, status["replicas"])
	assert.EqualValues(t, 4, status["readyReplicas"])
	assert.EqualValues(t, 4, status["availableReplicas"])
	assert.EqualValues(t, 1, status["unavailableReplicas"])
	assert.EqualValues(t, 5, status["updatedReplicas"])
	assert.Equal(t, []string{"ok(synced from cluster-a cluster)"}, conditionField(t, status, "message"))
}

func TestMergeDeploymentStatusSkipsUnusableConfigMaps(t *testing.T) {
	deleting := mergerStatusCM("deleting", "cluster-b", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 100})
	deleting.DeletionTimestamp = ptr.To(metav1.Now())
	badJSON := mergerStatusCM("bad", "cluster-c", mergerDeploymentGVK, nil)
	badJSON.Data["status"] = base64.StdEncoding.EncodeToString([]byte("{not json"))

	status := mergeStatuses(t, mergerWorkload(mergerDeploymentGVK),
		mergerStatusCM("good", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 2}),
		deleting,
		badJSON,
	)

	assert.EqualValues(t, 2, status["replicas"])
}

func TestMergeStatefulSetStatus(t *testing.T) {
	status := mergeStatuses(t, mergerWorkload(mergerStatefulSetGVK),
		mergerStatusCM("a", "cluster-a", mergerStatefulSetGVK, appsv1.StatefulSetStatus{
			Replicas: 2, ReadyReplicas: 2, CurrentReplicas: 2, AvailableReplicas: 2, UpdatedReplicas: 2,
		}),
		mergerStatusCM("b", "cluster-b", mergerStatefulSetGVK, appsv1.StatefulSetStatus{
			Replicas: 3, ReadyReplicas: 1, CurrentReplicas: 3, AvailableReplicas: 1,
			Conditions: []appsv1.StatefulSetCondition{{Type: "Progressing", Status: corev1.ConditionTrue, Message: "rolling"}},
		}),
	)

	assert.EqualValues(t, 5, status["replicas"])
	assert.EqualValues(t, 3, status["readyReplicas"])
	assert.EqualValues(t, 5, status["currentReplicas"])
	assert.EqualValues(t, 3, status["availableReplicas"])
	assert.EqualValues(t, 2, status["updatedReplicas"])
	assert.Equal(t, []string{"rolling(synced from cluster-b cluster)"}, conditionField(t, status, "message"))
}

func TestMergeReplicaSetStatus(t *testing.T) {
	t.Run("sums replica counts", func(t *testing.T) {
		status := mergeStatuses(t, mergerWorkload(mergerReplicaSetGVK),
			mergerStatusCM("a", "cluster-a", mergerReplicaSetGVK, appsv1.ReplicaSetStatus{Replicas: 2, ReadyReplicas: 2, AvailableReplicas: 2, FullyLabeledReplicas: 2}),
			mergerStatusCM("b", "cluster-b", mergerReplicaSetGVK, appsv1.ReplicaSetStatus{Replicas: 1, FullyLabeledReplicas: 1}),
		)

		assert.EqualValues(t, 3, status["replicas"])
		assert.EqualValues(t, 2, status["readyReplicas"])
		assert.EqualValues(t, 2, status["availableReplicas"])
		assert.EqualValues(t, 3, status["fullyLabeledReplicas"])
	})

	// The control plane copy can be a generation ahead of every workload cluster. The merged
	// observedGeneration is raised to it so ArgoCD reports the ReplicaSet as Healthy.
	t.Run("raises observedGeneration to the control plane generation", func(t *testing.T) {
		workload := mergerWorkload(mergerReplicaSetGVK)
		workload.SetGeneration(4)

		status := mergeStatuses(t, workload,
			mergerStatusCM("a", "cluster-a", mergerReplicaSetGVK, appsv1.ReplicaSetStatus{ObservedGeneration: 3}),
		)

		assert.EqualValues(t, 4, status["observedGeneration"])
	})
}

func TestMergeServiceStatus(t *testing.T) {
	status := mergeStatuses(t, mergerWorkload(mergerServiceGVK),
		mergerStatusCM("a", "cluster-a", mergerServiceGVK, corev1.ServiceStatus{
			LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "10.0.0.1"}}},
		}),
		mergerStatusCM("b", "cluster-b", mergerServiceGVK, corev1.ServiceStatus{
			LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{Hostname: "lb.example.com"}}},
			Conditions:   []metav1.Condition{{Type: "LoadBalancerReady", Status: metav1.ConditionTrue, Reason: "Ready", Message: "lb up"}},
		}),
	)

	ingress, _, err := unstructured.NestedSlice(status, "loadBalancer", "ingress")
	require.NoError(t, err)
	assert.ElementsMatch(t, []any{
		map[string]any{"ip": "10.0.0.1"},
		map[string]any{"hostname": "lb.example.com"},
	}, ingress)
	assert.Equal(t, []string{"lb up(synced from cluster-b cluster)"}, conditionField(t, status, "message"))
}

func TestMergeJobStatus(t *testing.T) {
	startA := metav1.NewTime(time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC))
	startB := metav1.NewTime(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
	doneA := metav1.NewTime(time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC))
	doneB := metav1.NewTime(time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC))
	completeConditions := []string{string(batchv1.JobSuccessCriteriaMet), string(batchv1.JobComplete)}

	t.Run("a running job sums pod counts and is not complete", func(t *testing.T) {
		status := mergeStatuses(t, mergerWorkload(mergerJobGVK),
			mergerStatusCM("a", "cluster-a", mergerJobGVK, batchv1.JobStatus{Active: 1, Succeeded: 2}),
			mergerStatusCM("b", "cluster-b", mergerJobGVK, batchv1.JobStatus{Failed: 1}),
		)

		assert.EqualValues(t, 1, status["active"])
		assert.EqualValues(t, 2, status["succeeded"])
		assert.EqualValues(t, 1, status["failed"])
		assert.NotContains(t, status, "completionTime")
		assert.Empty(t, conditionField(t, status, "type"))
	})

	t.Run("a job whose pods all succeeded is complete", func(t *testing.T) {
		status := mergeStatuses(t, mergerWorkload(mergerJobGVK),
			mergerStatusCM("a", "cluster-a", mergerJobGVK, batchv1.JobStatus{Succeeded: 2, StartTime: &startA, CompletionTime: &doneA}),
			mergerStatusCM("b", "cluster-b", mergerJobGVK, batchv1.JobStatus{Succeeded: 1, StartTime: &startB, CompletionTime: &doneB}),
		)

		assert.EqualValues(t, 3, status["succeeded"])
		assert.NotContains(t, status, "active")
		assert.NotContains(t, status, "failed")
		assert.Equal(t, "2026-01-01T10:00:00Z", status["startTime"], "earliest start time")
		assert.Equal(t, "2026-01-01T11:00:00Z", status["completionTime"], "latest completion time")
		assert.ElementsMatch(t, completeConditions, conditionField(t, status, "type"))
	})

	t.Run("a completed job keeps its completion time and conditions", func(t *testing.T) {
		workload := mergerWorkload(mergerJobGVK)
		require.NoError(t, unstructured.SetNestedField(workload.Object, "2026-01-01T09:00:00Z", "status", "completionTime"))

		status := mergeStatuses(t, workload,
			mergerStatusCM("a", "cluster-a", mergerJobGVK, batchv1.JobStatus{
				Succeeded:      1,
				CompletionTime: &doneB,
				Conditions: []batchv1.JobCondition{
					{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
					{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
				},
			}),
		)

		assert.Equal(t, "2026-01-01T09:00:00Z", status["completionTime"])
		assert.ElementsMatch(t, completeConditions, conditionField(t, status, "type"), "conditions are not duplicated")
	})
}

// mergedNIMServiceState returns the merged state of NIMService "web" running in one cluster per state.
func mergedNIMServiceState(t *testing.T, states ...string) string {
	t.Helper()
	cms := make([]*corev1.ConfigMap, 0, len(states))
	for i, state := range states {
		cluster := fmt.Sprintf("cluster-%d", i)
		cms = append(cms, mergerStatusCM(cluster, cluster, mergerNIMServiceGVK, nimv1alpha1.NIMServiceStatus{State: state}))
	}
	status := mergeStatuses(t, mergerWorkload(mergerNIMServiceGVK), cms...)
	state, _, _ := unstructured.NestedString(status, "state")
	return state
}

func TestMergeNIMServiceStatus(t *testing.T) {
	assert.Equal(t, nimv1alpha1.NIMServiceStatusFailed,
		mergedNIMServiceState(t, nimv1alpha1.NIMServiceStatusReady, nimv1alpha1.NIMServiceStatusPending, nimv1alpha1.NIMServiceStatusFailed))
	assert.Equal(t, nimv1alpha1.NIMServiceStatusPending,
		mergedNIMServiceState(t, nimv1alpha1.NIMServiceStatusReady, nimv1alpha1.NIMServiceStatusNotReady, nimv1alpha1.NIMServiceStatusPending))
	assert.Equal(t, nimv1alpha1.NIMServiceStatusNotReady,
		mergedNIMServiceState(t, nimv1alpha1.NIMServiceStatusReady, nimv1alpha1.NIMServiceStatusNotReady))
	assert.Equal(t, nimv1alpha1.NIMServiceStatusReady,
		mergedNIMServiceState(t, nimv1alpha1.NIMServiceStatusReady, nimv1alpha1.NIMServiceStatusReady))
	assert.Equal(t, "", mergedNIMServiceState(t, "SomethingElse"), "unknown states leave the state empty")
}

// mergedNIMCacheState returns the merged state and PVC of NIMCache "web" running in one cluster per
// state; the cluster in the Ready state reports PVC "cache-pvc".
func mergedNIMCacheState(t *testing.T, states ...string) (state, pvc string) {
	t.Helper()
	cms := make([]*corev1.ConfigMap, 0, len(states))
	for i, s := range states {
		cluster := fmt.Sprintf("cluster-%d", i)
		cacheStatus := nimv1alpha1.NIMCacheStatus{State: s}
		if s == nimv1alpha1.NimCacheStatusReady {
			cacheStatus.PVC = "cache-pvc"
		}
		cms = append(cms, mergerStatusCM(cluster, cluster, mergerNIMCacheGVK, cacheStatus))
	}
	status := mergeStatuses(t, mergerWorkload(mergerNIMCacheGVK), cms...)
	state, _, _ = unstructured.NestedString(status, "state")
	pvc, _, _ = unstructured.NestedString(status, "pvc")
	return state, pvc
}

func TestMergeNIMCacheStatus(t *testing.T) {
	// The merged state is the earliest of the states in this order.
	order := []string{
		nimv1alpha1.NimCacheStatusFailed,
		nimv1alpha1.NimCacheStatusPending,
		nimv1alpha1.NimCacheStatusStarted,
		nimv1alpha1.NimCacheStatusInProgress,
		nimv1alpha1.NimCacheStatusPVCCreated,
		nimv1alpha1.NimCacheStatusNotReady,
		nimv1alpha1.NimCacheStatusReady,
	}
	for i := 0; i < len(order)-1; i++ {
		state, pvc := mergedNIMCacheState(t, order[i+1], order[i])
		assert.Equal(t, order[i], state, "%s takes precedence over %s", order[i], order[i+1])
		assert.Empty(t, pvc, "the PVC is reported only when the merged state is Ready")
	}

	state, pvc := mergedNIMCacheState(t, nimv1alpha1.NimCacheStatusReady)
	assert.Equal(t, nimv1alpha1.NimCacheStatusReady, state)
	assert.Equal(t, "cache-pvc", pvc)
}

func TestAddGVKToLabelSelector(t *testing.T) {
	t.Run("matches only the given kind", func(t *testing.T) {
		sel, err := addGVKToLabelSelector(labels.Everything(), mergerDeploymentGVK)

		require.NoError(t, err)
		assert.True(t, sel.Matches(labels.Set{MergeStatusGroupLabel: "apps", MergeStatusVersionLabel: "v1", MergeStatusKindLabel: DeploymentKind}))
		assert.False(t, sel.Matches(labels.Set{MergeStatusGroupLabel: "apps", MergeStatusVersionLabel: "v1", MergeStatusKindLabel: StatefulSetKind}))
	})

	t.Run("rejects values that are not valid label values", func(t *testing.T) {
		_, err := addGVKToLabelSelector(labels.Everything(), schema.GroupVersionKind{Group: "bad/group", Version: "v1", Kind: DeploymentKind})
		assert.Error(t, err)

		_, err = addGVKToLabelSelector(labels.Everything(), schema.GroupVersionKind{Group: "apps", Version: "bad version", Kind: DeploymentKind})
		assert.Error(t, err)

		_, err = addGVKToLabelSelector(labels.Everything(), schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Bad Kind"})
		assert.Error(t, err)
	})
}

// --- Controller tests, using the fake client ---

var errMergerAPI = errors.New("api server unavailable")

func failMergerGet(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errMergerAPI
}

// failMergerGetWorkload fails getting the workload, which the controller reads as unstructured,
// and lets other Gets through.
func failMergerGetWorkload(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*unstructured.Unstructured); ok {
		return errMergerAPI
	}
	return c.Get(ctx, key, obj, opts...)
}

func failMergerList(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
	return errMergerAPI
}

func failMergerStatusUpdate(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
	return errMergerAPI
}

func newMergerTestController(objs ...client.Object) *StatusMergerController {
	c := runtimefake.NewClientBuilder().WithObjects(objs...).WithStatusSubresource(&appsv1.Deployment{}).Build()
	return &StatusMergerController{CPClient: c}
}

// withFailingMergerClient makes the controller's client fail the calls set in funcs.
func withFailingMergerClient(s *StatusMergerController, funcs interceptor.Funcs) *StatusMergerController {
	s.CPClient = interceptor.NewClient(s.CPClient.(client.WithWatch), funcs)
	return s
}

func webDeployment() *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}}
}

func reconcileStatusCM(s *StatusMergerController, name string) (reconcile.Result, error) {
	return s.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Namespace: SpecialNamespaceForStatusCMs, Name: name},
	})
}

func getWebDeployment(t *testing.T, s *StatusMergerController) *appsv1.Deployment {
	t.Helper()
	d := &appsv1.Deployment{}
	require.NoError(t, s.CPClient.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "web"}, d))
	return d
}

func statusCMNames(t *testing.T, s *StatusMergerController) []string {
	t.Helper()
	list := &corev1.ConfigMapList{}
	require.NoError(t, s.CPClient.List(context.Background(), list, client.InNamespace(SpecialNamespaceForStatusCMs)))
	names := make([]string, 0, len(list.Items))
	for _, cm := range list.Items {
		names = append(names, cm.Name)
	}
	return names
}

func TestStatusMergerReconcile(t *testing.T) {
	t.Run("merges the status of all clusters into the workload", func(t *testing.T) {
		s := newMergerTestController(
			webDeployment(),
			mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 2}),
			mergerStatusCM("web-b", "cluster-b", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 3, ReadyReplicas: 1}),
		)

		_, err := reconcileStatusCM(s, "web-a")

		require.NoError(t, err)
		assert.EqualValues(t, 5, getWebDeployment(t, s).Status.Replicas)
		assert.EqualValues(t, 3, getWebDeployment(t, s).Status.ReadyReplicas)
	})

	t.Run("drops a cluster whose workload was deleted", func(t *testing.T) {
		deleting := mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 2})
		deleting.Finalizers = []string{SchedulerFinalizer}
		deleting.DeletionTimestamp = ptr.To(metav1.Now())
		s := newMergerTestController(
			webDeployment(),
			deleting,
			mergerStatusCM("web-b", "cluster-b", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 3}),
		)

		_, err := reconcileStatusCM(s, "web-a")

		require.NoError(t, err)
		assert.EqualValues(t, 3, getWebDeployment(t, s).Status.Replicas)
		assert.Equal(t, []string{"web-b"}, statusCMNames(t, s), "the finalizer is released so the ConfigMap is deleted")
	})

	// Without the workload, all of its status ConfigMaps are deleted. A ConfigMap holding the scheduler
	// finalizer is only marked for deletion on the first pass, because removeSchedulerFinalizer acts only
	// on ConfigMaps already being deleted; marking it triggers a second pass that releases it.
	t.Run("deletes all status ConfigMaps once the workload is deleted", func(t *testing.T) {
		withFinalizer := mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{})
		withFinalizer.Finalizers = []string{SchedulerFinalizer}
		otherWorkload := mergerStatusCM("api-a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{})
		otherWorkload.Labels[MergeStatusLabelObjectName] = "api"
		s := newMergerTestController(
			withFinalizer,
			mergerStatusCM("web-b", "cluster-b", mergerDeploymentGVK, appsv1.DeploymentStatus{}),
			otherWorkload,
		)

		_, err := reconcileStatusCM(s, "web-a")
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"web-a", "api-a"}, statusCMNames(t, s))

		_, err = reconcileStatusCM(s, "web-a")
		require.NoError(t, err)
		assert.Equal(t, []string{"api-a"}, statusCMNames(t, s))
	})

	t.Run("does nothing when the status ConfigMap is gone", func(t *testing.T) {
		s := newMergerTestController()

		res, err := reconcileStatusCM(s, "missing")

		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)
	})

	t.Run("does nothing for a kind without a merge handler", func(t *testing.T) {
		configMapGVK := schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}
		webConfigMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"}}
		s := newMergerTestController(webConfigMap, mergerStatusCM("web-a", "cluster-a", configMapGVK, map[string]any{}))

		_, err := reconcileStatusCM(s, "web-a")

		assert.NoError(t, err)
		assert.Equal(t, []string{"web-a"}, statusCMNames(t, s))
	})

	t.Run("drops the event when listing status ConfigMaps fails", func(t *testing.T) {
		s := withFailingMergerClient(
			newMergerTestController(webDeployment(), mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{})),
			interceptor.Funcs{List: failMergerList},
		)

		_, err := reconcileStatusCM(s, "web-a")

		assert.NoError(t, err)
	})
}

func TestStatusMergerReconcileReturnsAPIErrors(t *testing.T) {
	statusCM := func() *corev1.ConfigMap {
		return mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, appsv1.DeploymentStatus{Replicas: 2})
	}

	t.Run("getting the status ConfigMap", func(t *testing.T) {
		s := withFailingMergerClient(newMergerTestController(statusCM()), interceptor.Funcs{Get: failMergerGet})

		_, err := reconcileStatusCM(s, "web-a")

		assert.ErrorIs(t, err, errMergerAPI)
	})

	t.Run("getting the workload", func(t *testing.T) {
		s := withFailingMergerClient(newMergerTestController(webDeployment(), statusCM()), interceptor.Funcs{Get: failMergerGetWorkload})

		_, err := reconcileStatusCM(s, "web-a")

		assert.ErrorIs(t, err, errMergerAPI)
	})

	t.Run("updating the merged status", func(t *testing.T) {
		s := withFailingMergerClient(newMergerTestController(webDeployment(), statusCM()), interceptor.Funcs{SubResourceUpdate: failMergerStatusUpdate})

		_, err := reconcileStatusCM(s, "web-a")

		assert.ErrorIs(t, err, errMergerAPI)
	})

	t.Run("cleaning up after the workload is deleted", func(t *testing.T) {
		s := withFailingMergerClient(newMergerTestController(statusCM()), interceptor.Funcs{List: failMergerList})

		_, err := reconcileStatusCM(s, "web-a")

		assert.ErrorIs(t, err, errMergerAPI)
	})
}

func TestRemoveSchedulerFinalizer(t *testing.T) {
	ctx := context.Background()
	finalizersAfterRemove := func(t *testing.T, cm *corev1.ConfigMap) []string {
		t.Helper()
		s := newMergerTestController(cm)
		require.NoError(t, s.removeSchedulerFinalizer(ctx, cm.Name, cm.Namespace))
		got := &corev1.ConfigMap{}
		require.NoError(t, s.CPClient.Get(ctx, client.ObjectKeyFromObject(cm), got))
		return got.Finalizers
	}

	t.Run("keeps the finalizer while the ConfigMap is not being deleted", func(t *testing.T) {
		cm := mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, map[string]any{})
		cm.Finalizers = []string{SchedulerFinalizer}

		assert.Equal(t, []string{SchedulerFinalizer}, finalizersAfterRemove(t, cm))
	})

	t.Run("removes only the scheduler finalizer from a ConfigMap being deleted", func(t *testing.T) {
		cm := mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, map[string]any{})
		cm.Finalizers = []string{SchedulerFinalizer, "example.com/other"}
		cm.DeletionTimestamp = ptr.To(metav1.Now())

		assert.Equal(t, []string{"example.com/other"}, finalizersAfterRemove(t, cm))
	})

	t.Run("leaves other finalizers on a ConfigMap being deleted", func(t *testing.T) {
		cm := mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, map[string]any{})
		cm.Finalizers = []string{"example.com/other"}
		cm.DeletionTimestamp = ptr.To(metav1.Now())

		assert.Equal(t, []string{"example.com/other"}, finalizersAfterRemove(t, cm))
	})

	t.Run("returns NotFound for a missing ConfigMap", func(t *testing.T) {
		s := newMergerTestController()

		err := s.removeSchedulerFinalizer(ctx, "missing", SpecialNamespaceForStatusCMs)

		assert.True(t, apierrors.IsNotFound(err), "expected NotFound, got %v", err)
	})
}

func TestListStatusConfigMapsForObject(t *testing.T) {
	ctx := context.Background()
	s := newMergerTestController(
		mergerStatusCM("web-a", "cluster-a", mergerDeploymentGVK, map[string]any{}),
		mergerStatusCM("web-b", "cluster-b", mergerDeploymentGVK, map[string]any{}),
		mergerStatusCM("web-sts", "cluster-a", mergerStatefulSetGVK, map[string]any{}),
	)

	t.Run("returns the workload's ConfigMaps of the given kind", func(t *testing.T) {
		list, err := s.listStatusConfigMapsForObject(ctx, "web", mergerDeploymentGVK)

		require.NoError(t, err)
		require.Len(t, list.Items, 2)
		assert.ElementsMatch(t, []string{"web-a", "web-b"}, []string{list.Items[0].Name, list.Items[1].Name})
	})

	t.Run("returns an error when there are none", func(t *testing.T) {
		_, err := s.listStatusConfigMapsForObject(ctx, "other", mergerDeploymentGVK)

		assert.ErrorContains(t, err, "no status items")
	})

	t.Run("returns an error for a name that is not a valid label value", func(t *testing.T) {
		_, err := s.listStatusConfigMapsForObject(ctx, "bad name/with slash", mergerDeploymentGVK)

		assert.ErrorContains(t, err, "label selector")
	})
}
