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
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/prometheus/client_golang/prometheus"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned/scheme"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/managedfields"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/stretchr/testify/assert"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func NewFakeAgentMetrics() *AgentMetrics {
	return &AgentMetrics{
		WorkloadActions: &prometheus.CounterVec{
			MetricVec: &prometheus.MetricVec{},
		},
		RescheduleActions: &prometheus.CounterVec{
			MetricVec: &prometheus.MetricVec{},
		},
	}
}

var FakeAgentMetrics = NewAgentMetrics()

func TestShouldTrigger(t *testing.T) {
	deletionTimestamp := metav1.NewTime(time.Now())
	clusterName := "test"
	cases := []struct {
		name          string
		schedule      *corev1.ConfigMap
		shouldTrigger bool
	}{
		{
			name: SchedulePending,
			schedule: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: clusterNamespace(clusterName),
				},
				Data: map[string]string{
					"status": SchedulePending,
				},
			},
			shouldTrigger: true,
		},
		{
			name: "marked for deletion",
			schedule: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp: &deletionTimestamp,
					Namespace:         clusterNamespace(clusterName),
				},
				Data: nil,
			},
			shouldTrigger: true,
		},
		{
			name: "schedule belongs to a different cluster",
			schedule: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp: &deletionTimestamp,
					Namespace:         clusterNamespace("different_cluster"),
				},
				Data: nil,
			},
			shouldTrigger: false,
		},
		{
			name: "not pending, not marked for deletion",
			schedule: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: clusterNamespace(clusterName),
				},
				Data: nil,
			},
			shouldTrigger: false,
		},
		{
			name: "pending and marked for deletion",
			schedule: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:         clusterNamespace(clusterName),
					DeletionTimestamp: &deletionTimestamp,
				},
				Data: map[string]string{
					"status": SchedulePending,
				},
			},
			shouldTrigger: true,
		},
		{
			name: ScheduleDelegated,
			schedule: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: clusterNamespace(clusterName),
				},
				Data: map[string]string{
					"status": ScheduleDelegated,
				},
			},
			shouldTrigger: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.shouldTrigger, shouldTrigger(tc.schedule, clusterName))
		})
	}
}

type fakeClientWrapper struct {
	throwError error
	fakeClient client.WithWatch
}

func (f *fakeClientWrapper) GroupVersionKindFor(obj runtime.Object) (schema.GroupVersionKind, error) {
	return f.fakeClient.GroupVersionKindFor(obj)
}

func (f *fakeClientWrapper) IsObjectNamespaced(obj runtime.Object) (bool, error) {
	return f.fakeClient.IsObjectNamespaced(obj)
}

func (f *fakeClientWrapper) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return f.fakeClient.Get(ctx, key, obj, opts...)
}

func (f *fakeClientWrapper) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return f.fakeClient.List(ctx, list, opts...)
}

func (f *fakeClientWrapper) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if f.throwError != nil {
		return f.throwError
	} else {
		return f.fakeClient.Create(ctx, obj, opts...)
	}
}

func (f *fakeClientWrapper) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	return f.fakeClient.Delete(ctx, obj, opts...)
}

func (f *fakeClientWrapper) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	return f.fakeClient.Update(ctx, obj, opts...)
}

func (f *fakeClientWrapper) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	return f.fakeClient.Patch(ctx, obj, patch, opts...)
}

func (f *fakeClientWrapper) DeleteAllOf(ctx context.Context, obj client.Object, opts ...client.DeleteAllOfOption) error {
	return f.fakeClient.DeleteAllOf(ctx, obj, opts...)
}

func (f *fakeClientWrapper) Status() client.SubResourceWriter {
	return f.fakeClient.Status()
}

func (f *fakeClientWrapper) SubResource(subResource string) client.SubResourceClient {
	return f.fakeClient.SubResource(subResource)
}

func (f *fakeClientWrapper) Apply(ctx context.Context, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
	return f.fakeClient.Apply(ctx, obj, opts...)
}

func (f *fakeClientWrapper) Scheme() *runtime.Scheme {
	return f.fakeClient.Scheme()
}

func (f *fakeClientWrapper) RESTMapper() meta.RESTMapper {
	return f.fakeClient.RESTMapper()
}

func (f *fakeClientWrapper) Watch(ctx context.Context, obj client.ObjectList, opts ...client.ListOption) (watch.Interface, error) {
	return f.fakeClient.Watch(ctx, obj, opts...)
}

func TestScheduleController_Reconcile(t *testing.T) {
	ctx := context.TODO()

	podId := types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}
	scheduleId := types.NamespacedName{
		Namespace: "elotl-cluster-kind-kind",
		Name:      "pod-default-nginx",
	}
	{
		// pod creation
		t.Run("pod creation", func(t *testing.T) {
			fakeClientCP := runtimefake.NewClientBuilder().Build()
			fakeClientWorkload := runtimefake.NewClientBuilder().Build()
			scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
				newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)
			schedule := &corev1.ConfigMap{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_cm_pod_nginx_pending.yaml", schedule)

			// here we create schedule ConfigMap (normally this is done by nova-scheduler
			err := fakeClientCP.Create(ctx, schedule)
			assert.NoError(t, err)

			res, err := scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			// reconcile should create pod in workload cluster
			pod := &corev1.Pod{}
			err = fakeClientWorkload.Get(ctx, podId, pod)
			assert.NoError(t, err)

			// ... and update schedule ConfigMap.Data['status'] to applied
			scheduleApplied := &corev1.ConfigMap{}
			err = fakeClientCP.Get(ctx, scheduleId, scheduleApplied)
			assert.NoError(t, err)

			// also, finalizer is added
			assert.Equal(t, ScheduleApplied, scheduleApplied.Data["status"])
			controllerutil.ContainsFinalizer(scheduleApplied, ScheduleFinalizer)

			err = fakeClientCP.DeleteAllOf(ctx, &corev1.ConfigMap{})
			assert.NoError(t, err)
			err = fakeClientCP.DeleteAllOf(ctx, &corev1.Pod{})
			assert.NoError(t, err)

			err = fakeClientWorkload.DeleteAllOf(ctx, &corev1.ConfigMap{})
			assert.NoError(t, err)
			err = fakeClientWorkload.DeleteAllOf(ctx, &corev1.Pod{})
			assert.NoError(t, err)
		})

	}
	{
		t.Run("pod deletion", func(t *testing.T) {
			fakeClientCP := runtimefake.NewClientBuilder().Build()
			fakeClientWorkload := runtimefake.NewClientBuilder().Build()
			scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
				newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)
			schedule := &corev1.ConfigMap{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_cm_pod_nginx_pending.yaml", schedule)

			// here we create schedule ConfigMap (normally this is done by nova-scheduler)
			err := fakeClientCP.Create(ctx, schedule)
			assert.NoError(t, err)

			res, err := scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			// reconcile should create pod in workload cluster
			pod := &corev1.Pod{}
			err = fakeClientWorkload.Get(ctx, podId, pod)
			assert.NoError(t, err)

			// ... and update schedule ConfigMap.Data['status'] to applied
			scheduleApplied := &corev1.ConfigMap{}
			err = fakeClientCP.Get(ctx, scheduleId, scheduleApplied)
			assert.NoError(t, err)

			// also, finalizer is added
			assert.Equal(t, ScheduleApplied, scheduleApplied.Data["status"])
			assert.True(t, controllerutil.ContainsFinalizer(scheduleApplied, ScheduleFinalizer))

			// normally, status controller will sync pod statuses in clusters.
			// let's do it here manually
			pod.SetResourceVersion("")
			err = fakeClientCP.Create(ctx, pod)
			assert.NoError(t, err)

			// now, let's imitate user deleting pod in CP cluster
			// nova-scheduler will kick in and update schedule ConfigMap
			err = fakeClientCP.Delete(ctx, scheduleApplied)
			assert.NoError(t, err)

			// now reconcile should detect change in schedule configmap
			// and delete a pod in workload cluster
			_, err = scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
			assert.NoError(t, err)

			err = fakeClientWorkload.Get(ctx, podId, &corev1.Pod{})
			assert.True(t, apierrors.IsNotFound(err))

			// in CP cluster, schedule finalizer should be removed and schedule will be deleted
			err = fakeClientCP.Get(ctx, scheduleId, &corev1.Pod{})
			assert.True(t, apierrors.IsNotFound(err))

			err = fakeClientWorkload.DeleteAllOf(ctx, &corev1.ConfigMap{})
			assert.NoError(t, err)
			err = fakeClientWorkload.DeleteAllOf(ctx, &corev1.Pod{})
			assert.NoError(t, err)
		})
	}
	{
		t.Run("schedule deletion once pod already deleted", func(t *testing.T) {
			fakeClientCP := runtimefake.NewClientBuilder().Build()
			fakeClientWorkload := runtimefake.NewClientBuilder().Build()
			scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
				newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)

			// create a schedule with a deleted timestamp without creating a pod
			schedule := &corev1.ConfigMap{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_cm_pod_nginx_deleted.yaml", schedule)
			err := fakeClientCP.Create(ctx, schedule)
			assert.NoError(t, err)

			// reconcile should delete the schedule, despite not having an associated pod
			res, err := scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			// check that schedule was deleted
			err = fakeClientWorkload.Get(ctx, scheduleId, &corev1.Pod{})
			assert.True(t, apierrors.IsNotFound(err))

			// clean up
			assert.NoError(t, fakeClientWorkload.DeleteAllOf(ctx, &corev1.ConfigMap{}))
			assert.NoError(t, fakeClientWorkload.DeleteAllOf(ctx, &corev1.Pod{}))
		})
	}
	{
		t.Run("[edge case] CR deletion but schedule is pending", func(t *testing.T) {
			fakeClientCP := runtimefake.NewClientBuilder().Build()
			fakeClientWorkload := runtimefake.NewClientBuilder().Build()
			_ = scheme.AddToScheme(fakeClientCP.Scheme())
			_ = scheme.AddToScheme(fakeClientWorkload.Scheme())
			scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
				newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)
			schedule := &corev1.ConfigMap{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_cm_cr_countdown_pending_and_deleting.yaml", schedule)

			crdDef := &unstructured.Unstructured{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/countdown_crd.yaml", crdDef)

			// create CRD in both clusters
			err := fakeClientCP.Create(ctx, crdDef)
			assert.NoError(t, err)
			crdDef.SetResourceVersion("")
			err = fakeClientWorkload.Create(ctx, crdDef)
			assert.NoError(t, err)

			cr := &unstructured.Unstructured{}
			cr.SetGroupVersionKind(crdDef.GroupVersionKind())
			elotlk8s.LoadResourceFromYaml(t, "testdata/cr_countdown_status_controller_test_edge.yaml", cr)

			// create CR (object) in workload cluster, don't create in CP cluster
			err = fakeClientWorkload.Create(ctx, cr)
			assert.NoError(t, err)

			err = fakeClientCP.Create(ctx, schedule)
			assert.NoError(t, err)

			// reconcile should delete CR in workload cluster
			res, err := scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			// let's verify that pod does not exist in workload cluster
			wCR := &unstructured.Unstructured{}
			wCR.SetGroupVersionKind(crdDef.GroupVersionKind())
			err = fakeClientWorkload.Get(ctx, types.NamespacedName{Name: "doomsday", Namespace: "default"}, wCR)
			assert.True(t, apierrors.IsNotFound(err), "err: %s", err)

			// cleanup
			cr = &unstructured.Unstructured{}
			cr.SetGroupVersionKind(crdDef.GroupVersionKind())

			err = fakeClientCP.DeleteAllOf(ctx, &corev1.ConfigMap{})
			assert.NoError(t, err)

			err = fakeClientWorkload.DeleteAllOf(ctx, &corev1.ConfigMap{})
			assert.NoError(t, err)
		})

		t.Run("namespace and deployment creation", func(t *testing.T) {
			namespace := &unstructured.Unstructured{}
			deployment := &unstructured.Unstructured{}
			policy := &policyv1alpha1.SchedulePolicy{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/namespace.yaml", namespace)
			elotlk8s.LoadResourceFromYaml(t, "testdata/redis_deployment.yaml", deployment)
			elotlk8s.LoadResourceFromYaml(t, "testdata/guestbook_policy.yaml", policy)
			nsSchedule, err := newScheduleForWorkload("my-workload-cluster-1", namespace, policy, nil)
			assert.NoError(t, err)
			deploySchedule, err := newScheduleForWorkload("my-workload-cluster-1", deployment, policy, nil)
			assert.NoError(t, err)
			fakeClientCP := runtimefake.NewClientBuilder().Build()
			fakeClientWorkload := &fakeClientWrapper{fakeClient: runtimefake.NewClientBuilder().Build()}
			_ = scheme.AddToScheme(fakeClientCP.Scheme())
			_ = scheme.AddToScheme(fakeClientWorkload.Scheme())
			assert.NoError(t, fakeClientCP.Create(ctx, namespace))
			assert.NoError(t, fakeClientCP.Create(ctx, deployment))
			assert.NoError(t, fakeClientCP.Create(ctx, policy))
			assert.NoError(t, fakeClientCP.Create(ctx, nsSchedule))
			assert.NoError(t, fakeClientCP.Create(ctx, deploySchedule))

			scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "my-workload-cluster-1",
				newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)
			fakeClientWorkload.throwError = errors.New("Error from server (NotFound): error when creating \"testdata/redis_deployment.yaml\": namespaces \"guestbook\" not found")
			_, err = scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: deploySchedule.GetNamespace(), Name: deploySchedule.GetName()}})

			// namespace does not exist in the workload cluster
			assert.Error(t, err)

			// let's reconcile namespace
			fakeClientWorkload.throwError = nil
			res, err := scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: nsSchedule.GetNamespace(), Name: nsSchedule.GetName()}})
			assert.NoError(t, err)
			assert.Equal(t, time.Duration(0), res.RequeueAfter)

			// let's retry reconciling deployment now
			res, err = scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: deploySchedule.GetNamespace(), Name: deploySchedule.GetName()}})
			assert.NoError(t, err)
			assert.Equal(t, time.Duration(0), res.RequeueAfter)
		})

		t.Run("namespace and deployment schedules", func(t *testing.T) {
			nsSchedule := &corev1.ConfigMap{}
			deploySchedule := &corev1.ConfigMap{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_namespace.yaml", nsSchedule)
			elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_redis_deployment.yaml", deploySchedule)

			fakeClientCP := runtimefake.NewClientBuilder().Build()
			fakeClientWorkload := runtimefake.NewClientBuilder().Build()
			_ = scheme.AddToScheme(fakeClientCP.Scheme())
			_ = scheme.AddToScheme(fakeClientWorkload.Scheme())
			assert.NoError(t, fakeClientCP.Create(ctx, nsSchedule))
			assert.NoError(t, fakeClientCP.Create(ctx, deploySchedule))

			scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "my-workload-cluster-1",
				newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)
			res, err := scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: nsSchedule.GetNamespace(), Name: nsSchedule.GetName()}})
			assert.NoError(t, err)
			assert.Equal(t, time.Duration(0), res.RequeueAfter)

			res, err = scheduleController.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: deploySchedule.GetNamespace(), Name: deploySchedule.GetName()}})
			assert.NoError(t, err)
			assert.Equal(t, time.Duration(0), res.RequeueAfter)

		})
	}
}

func TestScheduleController_DeleteWorkloadAndSchedule_NamespaceTerminating(t *testing.T) {
	ctx := context.TODO()

	newPodWorkload := func(namespace string) *unstructured.Unstructured {
		workload := &unstructured.Unstructured{}
		workload.SetAPIVersion("v1")
		workload.SetKind("Pod")
		workload.SetNamespace(namespace)
		workload.SetName("nginx")
		return workload
	}

	newSchedule := func() *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "elotl-cluster-kind-kind",
				Name:      "pod-default-nginx",
			},
		}
	}

	t.Run("emits event when namespace is active", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()
		assert.NoError(t, fakeClientWorkload.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}))

		recorder := &eventRecorderMock{}
		scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), recorder, FakeAgentMetrics, nil, true, false)

		schedule := newSchedule()
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))
		_, err := scheduleController.DeleteWorkloadAndSchedule(ctx, schedule, newPodWorkload("default"))
		assert.NoError(t, err)
		assert.Len(t, recorder.events, 1)
		assert.Equal(t, EventReasonWorkloadScheduleDeleted, recorder.events[0].reason)
	})

	t.Run("skips event when namespace is terminating", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default", Finalizers: []string{"kubernetes"}}}
		assert.NoError(t, fakeClientWorkload.Create(ctx, ns))
		// Delete leaves the namespace with a DeletionTimestamp set (rather than removing
		// it outright) because it still has a finalizer, mirroring real namespace teardown.
		assert.NoError(t, fakeClientWorkload.Delete(ctx, ns))

		recorder := &eventRecorderMock{}
		scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), recorder, FakeAgentMetrics, nil, true, false)

		schedule := newSchedule()
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))
		_, err := scheduleController.DeleteWorkloadAndSchedule(ctx, schedule, newPodWorkload("default"))
		assert.NoError(t, err)
		assert.Empty(t, recorder.events)
	})

	t.Run("skips event when namespace is already gone", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()

		recorder := &eventRecorderMock{}
		scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), recorder, FakeAgentMetrics, nil, true, false)

		schedule := newSchedule()
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))
		_, err := scheduleController.DeleteWorkloadAndSchedule(ctx, schedule, newPodWorkload("default"))
		assert.NoError(t, err)
		assert.Empty(t, recorder.events)
	})

	t.Run("emits event for cluster-scoped workload regardless of namespace state", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()

		recorder := &eventRecorderMock{}
		scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), recorder, FakeAgentMetrics, nil, true, false)

		schedule := newSchedule()
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))
		clusterScopedWorkload := &unstructured.Unstructured{}
		clusterScopedWorkload.SetAPIVersion("v1")
		clusterScopedWorkload.SetKind("Namespace")
		clusterScopedWorkload.SetName("default")
		_, err := scheduleController.DeleteWorkloadAndSchedule(ctx, schedule, clusterScopedWorkload)
		assert.NoError(t, err)
		assert.Len(t, recorder.events, 1)
	})
}

func TestIsNamespaceMissingError(t *testing.T) {
	assert.True(t, isNamespaceMissingError(
		apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "jobset-system"), "jobset-system"))

	// Cluster-scoped workload: no namespace to check.
	assert.False(t, isNamespaceMissingError(
		apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "jobset-system"), ""))

	// A NotFound for something other than the namespace itself shouldn't match.
	assert.False(t, isNamespaceMissingError(
		apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "nginx"), "jobset-system"))

	// A non-StatusError, non-NotFound error shouldn't match.
	assert.False(t, isNamespaceMissingError(errors.New("boom"), "jobset-system"))

	// A Forbidden error from the namespace-lifecycle admission plugin, raised
	// while the namespace exists but is terminating, should match too.
	terminatingErr := apierrors.NewForbidden(
		schema.GroupResource{Resource: "events"}, "jobset-controller-manager.abc",
		errors.New("unable to create new content in namespace jobset-system because it is being terminated"))
	terminatingErr.ErrStatus.Details.Causes = append(terminatingErr.ErrStatus.Details.Causes, metav1.StatusCause{
		Type:    corev1.NamespaceTerminatingCause,
		Message: "namespace jobset-system is being terminated",
		Field:   "metadata.namespace",
	})
	assert.True(t, isNamespaceMissingError(terminatingErr, "jobset-system"))

	// Cluster-scoped workload: no namespace to check, even with the cause present.
	assert.False(t, isNamespaceMissingError(terminatingErr, ""))
}

func TestScheduleController_ApplyWorkloadAndSchedule_NamespaceNotFound(t *testing.T) {
	ctx := context.TODO()

	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{Kind: PodKind, APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "jobset-system",
		},
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	assert.NoError(t, err)
	u := &unstructured.Unstructured{Object: obj}
	u.SetAPIVersion("v1")
	u.SetKind("Pod")

	newSchedule := func() *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "pod-jobset-system-nginx",
				Namespace: "elotl-cluster-kind-kind",
			},
			Data: map[string]string{},
		}
	}

	t.Run("ApplyWorkloadAndSchedule requeues quietly instead of erroring", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := &fakeClientWrapper{fakeClient: runtimefake.NewClientBuilder().Build()}
		fakeClientWorkload.throwError = apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "jobset-system")

		recorder := &eventRecorderMock{}
		scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), recorder, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)

		schedule := newSchedule()
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))

		result, err := scheduleController.ApplyWorkloadAndSchedule(ctx, schedule, u)
		assert.NoError(t, err)
		assert.Equal(t, NamespaceNotReadyRequeueInterval, result.RequeueAfter)
		// No WorkloadSchedulingFailed (or any) event should have been recorded for
		// this expected, transient condition.
		assert.Empty(t, recorder.events)

		// The schedule shouldn't be marked applied since the workload wasn't placed.
		updatedSchedule := &corev1.ConfigMap{}
		assert.NoError(t, fakeClientCP.Get(ctx, types.NamespacedName{
			Name: schedule.Name, Namespace: schedule.Namespace,
		}, updatedSchedule))
		assert.NotEqual(t, ScheduleApplied, updatedSchedule.Data["status"])
	})

	t.Run("Reconcile propagates the quiet requeue without erroring", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := &fakeClientWrapper{fakeClient: runtimefake.NewClientBuilder().Build()}
		fakeClientWorkload.throwError = apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "jobset-system")

		recorder := &eventRecorderMock{}
		scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), recorder, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)

		schedule := newSchedule()
		manifest, err := u.MarshalJSON()
		assert.NoError(t, err)
		schedule.Data["manifest"] = base64.StdEncoding.EncodeToString(manifest)
		schedule.Data["group"] = ""
		schedule.Data["version"] = "v1"
		schedule.Data["kind"] = PodKind
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))

		result, err := scheduleController.Reconcile(ctx, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: schedule.Namespace, Name: schedule.Name},
		})
		assert.NoError(t, err)
		assert.Equal(t, NamespaceNotReadyRequeueInterval, result.RequeueAfter)
		assert.Empty(t, recorder.events)
	})
}

func TestScheduleController_OrchestrationDisabled(t *testing.T) {
	ctx := context.TODO()
	scheduleId := types.NamespacedName{
		Namespace: "elotl-cluster-kind-kind",
		Name:      "pod-default-nginx",
	}
	podId := types.NamespacedName{Namespace: "default", Name: "nginx"}

	t.Run("sets status to delegated and does not create workload", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()
		factory := newFakeControllerFactory()
		sc := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			factory, &eventRecorderMock{}, FakeAgentMetrics, nil, false, false)

		schedule := &corev1.ConfigMap{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_cm_pod_nginx_pending.yaml", schedule)
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))

		res, err := sc.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)

		// workload must NOT have been applied to the workload cluster
		err = fakeClientWorkload.Get(ctx, podId, &corev1.Pod{})
		assert.True(t, apierrors.IsNotFound(err), "pod should not exist in workload cluster when orchestration is disabled")

		// schedule status must be "delegated"
		updated := &corev1.ConfigMap{}
		assert.NoError(t, fakeClientCP.Get(ctx, scheduleId, updated))
		assert.Equal(t, ScheduleDelegated, updated.Data["status"])

		// status controller must have been registered for the Pod GVK
		podGVK := schema.GroupVersionKind{Group: "", Version: "v1", Kind: PodKind}
		assert.True(t, factory.DoesControllerExistForGvk(podGVK), "status controller should be registered for Pod GVK")
	})

	t.Run("delete path runs even when orchestration is disabled", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()
		sc := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, nil, false, false)

		// Create a schedule with the finalizer already present.
		// The fake client strips deletionTimestamp on Create, so we trigger it via Delete instead.
		schedule := &corev1.ConfigMap{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_cm_pod_nginx_pending.yaml", schedule)
		schedule.Finalizers = []string{ScheduleFinalizer}
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))

		// Delete sets DeletionTimestamp on the fake client (object has finalizer, so it is not immediately removed)
		assert.NoError(t, fakeClientCP.Delete(ctx, schedule))

		res, err := sc.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)

		// The fake client GCs the ConfigMap once the last finalizer is removed and DeletionTimestamp is set.
		err = fakeClientCP.Get(ctx, scheduleId, &corev1.ConfigMap{})
		assert.True(t, apierrors.IsNotFound(err), "schedule configmap should be gone after finalizer removed by delete path")
	})

	t.Run("deleting malformed schedule removes finalizers", func(t *testing.T) {
		fakeClientCP := runtimefake.NewClientBuilder().Build()
		fakeClientWorkload := runtimefake.NewClientBuilder().Build()
		sc := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
			newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, nil, false, false)

		schedule := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:       scheduleId.Name,
				Namespace:  scheduleId.Namespace,
				Finalizers: []string{ScheduleFinalizer, "example.com/cleanup"},
			},
		}
		assert.NoError(t, fakeClientCP.Create(ctx, schedule))
		assert.NoError(t, fakeClientCP.Delete(ctx, schedule))

		res, err := sc.Reconcile(ctx, reconcile.Request{NamespacedName: scheduleId})
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)

		// The fake client GCs the ConfigMap once all finalizers are cleared.
		err = fakeClientCP.Get(ctx, scheduleId, &corev1.ConfigMap{})
		assert.True(t, apierrors.IsNotFound(err), "schedule configmap should be gone after all finalizers removed")
	})
}

func TestScheduleController_ApplyWorkloadAndSchedule(t *testing.T) {
	fakeClientCP := runtimefake.NewClientBuilder().Build()
	fakeClientWorkload := runtimefake.NewClientBuilder().Build()

	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			Kind:       PodKind,
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels: map[string]string{
				ScheduleLabelKey: "true",
			},
			Annotations: map[string]string{
				"annotation-1": "val",
			},
		},
		Spec: corev1.PodSpec{
			Tolerations: []corev1.Toleration{
				{
					Key:      "key1",
					Operator: corev1.TolerationOpEqual,
					Value:    "value1",
					Effect:   corev1.TaintEffectNoSchedule,
				},
			},
		},
	}
	err := fakeClientWorkload.Create(context.TODO(), pod)
	assert.NoError(t, err)

	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	assert.NoError(t, err)
	u := &unstructured.Unstructured{Object: obj}
	u.SetAPIVersion("v1")
	u.SetKind("Pod")
	// Update tolerations (a mutable field for Pods)
	u.Object["spec"].(map[string]interface{})["tolerations"] = []interface{}{
		map[string]interface{}{
			"key":      "key1",
			"operator": "Equal",
			"value":    "value2",
			"effect":   "NoSchedule",
		},
	}

	scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)

	schedule := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			Kind:       "",
			APIVersion: "",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod-default-nginx",
			Namespace: "elotl-cluster-minikube",
		},
		Data: make(map[string]string),
	}
	err = fakeClientCP.Create(context.TODO(), schedule)
	assert.NoError(t, err)

	_, err = scheduleController.ApplyWorkloadAndSchedule(context.TODO(), schedule, u)
	assert.NoError(t, err)

	// pod updated in workload cluster
	updatedPod := &corev1.Pod{}
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}, updatedPod)
	assert.NoError(t, err)

	// Check that tolerations were updated
	assert.Len(t, updatedPod.Spec.Tolerations, 1)
	assert.Equal(t, "value2", updatedPod.Spec.Tolerations[0].Value)

	updatedSchedule := &corev1.ConfigMap{}
	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{
		Name:      "pod-default-nginx",
		Namespace: "elotl-cluster-minikube",
	}, updatedSchedule)
	assert.NoError(t, err)
	assert.Equal(t, ScheduleApplied, updatedSchedule.Data["status"])

}

func TestScheduleController_ApplyWorkloadAndScheduleAdopt(t *testing.T) {
	fakeClientCP := runtimefake.NewClientBuilder().Build()
	fakeClientWorkload := runtimefake.NewClientBuilder().Build()

	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			Kind:       PodKind,
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels:    make(map[string]string),
			Annotations: map[string]string{
				"annotation-1": "val",
			},
		},
	}
	err := fakeClientWorkload.Create(context.TODO(), pod)
	assert.NoError(t, err)

	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	assert.NoError(t, err)
	u := &unstructured.Unstructured{Object: obj}
	u.SetAPIVersion("v1")
	u.SetKind("Pod")
	u.SetAnnotations(map[string]string{
		"annotation-1": "val",
	})
	u.SetLabels(map[string]string{
		ScheduleLabelKey: "true",
	})

	scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, false)

	schedule := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			Kind:       "",
			APIVersion: "",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod-default-nginx",
			Namespace: "elotl-cluster-minikube",
		},
		Data: make(map[string]string),
	}
	err = fakeClientCP.Create(context.TODO(), schedule)
	assert.NoError(t, err)

	_, err = scheduleController.ApplyWorkloadAndSchedule(context.TODO(), schedule, u)
	assert.NoError(t, err)

	// pod updated in workload cluster
	updatedPod := &corev1.Pod{}
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}, updatedPod)
	assert.NoError(t, err)

	assert.Equal(t, "true", updatedPod.Labels[ScheduleLabelKey])

	updatedSchedule := &corev1.ConfigMap{}
	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{
		Name:      "pod-default-nginx",
		Namespace: "elotl-cluster-minikube",
	}, updatedSchedule)
	assert.NoError(t, err)
	assert.Equal(t, ScheduleApplied, updatedSchedule.Data["status"])

}

func TestScheduleController_ApplyWorkloadAndSchedule_NvidiaRuntimeClass(t *testing.T) {
	fakeClientCP := runtimefake.NewClientBuilder().Build()
	fakeClientWorkload := runtimefake.NewClientBuilder().Build()
	scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, true)

	terminationGracePeriodSeconds := int64(30)
	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			Kind:       PodKind,
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels: map[string]string{
				ScheduleLabelKey: "true",
			},
			Annotations: map[string]string{
				"annotation-1": "val",
			},
		},
		Spec: corev1.PodSpec{
			TerminationGracePeriodSeconds: &terminationGracePeriodSeconds,
			Containers: []corev1.Container{{
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("10Gi"),
						"nvidia.com/gpu":      resource.MustParse("1"),
					},
				},
			}},
		},
	}

	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	assert.NoError(t, err)
	u := &unstructured.Unstructured{Object: obj}
	u.SetAPIVersion("v1")
	u.SetKind("Pod")

	schedule := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			Kind:       "",
			APIVersion: "",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod-default-nginx",
			Namespace: "elotl-cluster-minikube",
		},
		Data: make(map[string]string),
	}
	err = fakeClientCP.Create(context.TODO(), schedule)
	assert.NoError(t, err)

	// Apply the schedule
	_, err = scheduleController.ApplyWorkloadAndSchedule(context.TODO(), schedule, u)
	assert.NoError(t, err)

	// Check that the pod in workload cluster has the runtimeClassName:nvidia field set
	workloadPod := &corev1.Pod{}
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}, workloadPod)
	assert.NoError(t, err)
	assert.Equal(t, *workloadPod.Spec.RuntimeClassName, "nvidia")

	// Validate that the schedule is marked applied.
	updatedSchedule := &corev1.ConfigMap{}
	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{
		Name:      "pod-default-nginx",
		Namespace: "elotl-cluster-minikube",
	}, updatedSchedule)
	assert.NoError(t, err)
	assert.Equal(t, ScheduleApplied, updatedSchedule.Data["status"])

	// Modify a modifiable field in the scheduled pod.
	newTerminationGracePeriodSeconds := int64(60)
	pod.Spec.TerminationGracePeriodSeconds = &newTerminationGracePeriodSeconds
	newobj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	assert.NoError(t, err)
	newu := &unstructured.Unstructured{Object: newobj}
	newu.SetAPIVersion("v1")
	newu.SetKind("Pod")

	// Reset the schedule back to pending
	updatedSchedule.Data["status"] = SchedulePending
	err = fakeClientCP.Update(context.TODO(), updatedSchedule)
	assert.NoError(t, err)

	// Apply the schedule
	_, err = scheduleController.ApplyWorkloadAndSchedule(context.TODO(), schedule, newu)
	assert.NoError(t, err)

	// Check pod in workload cluster has updated field and continues to have the runtimeClassName:nvidia field set
	newWorkloadPod := &corev1.Pod{}
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}, newWorkloadPod)
	assert.NoError(t, err)
	assert.Equal(t, *newWorkloadPod.Spec.TerminationGracePeriodSeconds, int64(60))
	assert.Equal(t, *newWorkloadPod.Spec.RuntimeClassName, "nvidia")

	// Validate that the schedule is marked applied.
	newUpdatedSchedule := &corev1.ConfigMap{}
	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{
		Name:      "pod-default-nginx",
		Namespace: "elotl-cluster-minikube",
	}, newUpdatedSchedule)
	assert.NoError(t, err)
	assert.Equal(t, ScheduleApplied, newUpdatedSchedule.Data["status"])
}

func TestScheduleController_ApplyWorkloadAndSchedule_NvidiaRuntimeClass_Job(t *testing.T) {
	fakeClientCP := runtimefake.NewClientBuilder().Build()
	fakeClientWorkload := runtimefake.NewClientBuilder().Build()
	scheduleController := NewScheduleController(fakeClientWorkload, fakeClientCP, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, newFakeClusterLister(fakeClientCP), true, true)

	ttlSecondsAfterFinished := int32(300)
	job := &batchv1.Job{
		TypeMeta: metav1.TypeMeta{
			Kind:       JobKind,
			APIVersion: "batch/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nginx",
			Namespace: "default",
			Labels: map[string]string{
				ScheduleLabelKey: "true",
			},
			Annotations: map[string]string{
				"annotation-1": "val",
			},
		},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: &ttlSecondsAfterFinished,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("2"),
								corev1.ResourceMemory: resource.MustParse("10Gi"),
								"nvidia.com/gpu":      resource.MustParse("1"),
							},
						},
					}},
				},
			},
		},
	}

	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(job)
	assert.NoError(t, err)
	u := &unstructured.Unstructured{Object: obj}
	u.SetAPIVersion("batch/v1")
	u.SetKind("Job")

	schedule := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			Kind:       "",
			APIVersion: "",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "job-default-nginx",
			Namespace: "elotl-cluster-minikube",
		},
		Data: make(map[string]string),
	}
	err = fakeClientCP.Create(context.TODO(), schedule)
	assert.NoError(t, err)

	// Apply the schedule
	_, err = scheduleController.ApplyWorkloadAndSchedule(context.TODO(), schedule, u)
	assert.NoError(t, err)

	// Check that the job in workload cluster has the runtimeClassName:nvidia field set
	workloadJob := &batchv1.Job{}
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}, workloadJob)
	assert.NoError(t, err)
	assert.Equal(t, *workloadJob.Spec.Template.Spec.RuntimeClassName, "nvidia")

	// Validate that the schedule is marked applied.
	updatedSchedule := &corev1.ConfigMap{}
	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{
		Name:      "job-default-nginx",
		Namespace: "elotl-cluster-minikube",
	}, updatedSchedule)
	assert.NoError(t, err)
	assert.Equal(t, ScheduleApplied, updatedSchedule.Data["status"])

	// Modify a modifiable field in the scheduled job.
	newttlSecondsAfterFinished := int32(600)
	job.Spec.TTLSecondsAfterFinished = &newttlSecondsAfterFinished
	newobj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(job)
	assert.NoError(t, err)
	newu := &unstructured.Unstructured{Object: newobj}
	newu.SetAPIVersion("batch/v1")
	newu.SetKind("Job")

	// Reset the schedule back to pending
	updatedSchedule.Data["status"] = SchedulePending
	err = fakeClientCP.Update(context.TODO(), updatedSchedule)
	assert.NoError(t, err)

	// Apply the schedule
	_, err = scheduleController.ApplyWorkloadAndSchedule(context.TODO(), schedule, newu)
	assert.NoError(t, err)

	// Check job in workload cluster has updated field and continues to have the runtimeClassName:nvidia field set
	newWorkloadJob := &batchv1.Job{}
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "nginx",
	}, newWorkloadJob)
	assert.NoError(t, err)
	assert.Equal(t, *newWorkloadJob.Spec.TTLSecondsAfterFinished, int32(600))
	assert.Equal(t, *newWorkloadJob.Spec.Template.Spec.RuntimeClassName, "nvidia")

	// Validate that the schedule is marked applied.
	newUpdatedSchedule := &corev1.ConfigMap{}
	err = fakeClientCP.Get(context.TODO(), types.NamespacedName{
		Name:      "job-default-nginx",
		Namespace: "elotl-cluster-minikube",
	}, newUpdatedSchedule)
	assert.NoError(t, err)
	assert.Equal(t, ScheduleApplied, newUpdatedSchedule.Data["status"])
}

func TestScheduleController_UpdatePVCSpec(t *testing.T) {
	fakeClientWorkload := runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).Build()

	// Create an existing PVC with VolumeName and StorageClassName set (immutable fields)
	existingPVC := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "PersistentVolumeClaim",
			"metadata": map[string]interface{}{
				"name":      "task-pv-claim",
				"namespace": "default",
			},
			"spec": map[string]interface{}{
				"accessModes":      []interface{}{"ReadWriteOnce"},
				"volumeName":       "pvc-e76bb3f6-fc23-4354-94db-8008c586fa24",
				"storageClassName": "standard",
				"resources": map[string]interface{}{
					"requests": map[string]interface{}{
						"storage": "20Mi",
					},
				},
				"volumeMode": "Filesystem",
			},
		},
	}
	existingPVC.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "PersistentVolumeClaim"})
	err := fakeClientWorkload.Create(context.TODO(), existingPVC)
	assert.NoError(t, err)

	// Create a new PVC with updated mutable fields (volumeAttributesClassName and resources.requests)
	// but with empty/nil immutable fields (VolumeName and StorageClassName)
	newPVC := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "PersistentVolumeClaim",
			"metadata": map[string]interface{}{
				"name":      "task-pv-claim",
				"namespace": "default",
			},
			"spec": map[string]interface{}{
				"accessModes":      []interface{}{"ReadWriteOnce"},
				"volumeName":       "",  // empty (immutable field)
				"storageClassName": nil, // null (immutable field)
				"resources": map[string]interface{}{
					"requests": map[string]interface{}{
						"storage": "30Mi", // updated (mutable field)
					},
				},
				"volumeMode":                "Filesystem",
				"volumeAttributesClassName": "fast-ssd", // new mutable field
			},
		},
	}
	newPVC.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "PersistentVolumeClaim"})

	scheduleController := NewScheduleController(fakeClientWorkload, nil, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, nil, true, false)

	// Call updatePVCSpec
	err = scheduleController.updatePVCSpec(context.TODO(), existingPVC, newPVC)
	assert.NoError(t, err)

	// Verify that the PVC was updated correctly
	updatedPVC := &unstructured.Unstructured{}
	updatedPVC.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "PersistentVolumeClaim"})
	err = fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "task-pv-claim",
	}, updatedPVC)
	assert.NoError(t, err)

	// Check that immutable fields were NOT changed
	spec, _, err := unstructured.NestedMap(updatedPVC.Object, "spec")
	assert.NoError(t, err)
	assert.Equal(t, "pvc-e76bb3f6-fc23-4354-94db-8008c586fa24", spec["volumeName"])
	assert.Equal(t, "standard", spec["storageClassName"])

	// Check that mutable fields WERE updated
	assert.Equal(t, "fast-ssd", spec["volumeAttributesClassName"])
	resources, _, _ := unstructured.NestedMap(spec, "resources")
	requests, _, _ := unstructured.NestedMap(resources, "requests")
	assert.Equal(t, "30Mi", requests["storage"])
}

// Regression test for review task P0-3: the mutable-field list for Jobs used to
// say "backOffLimit", but the Job spec field is "backoffLimit", so backoffLimit
// updates were silently dropped and the workload drifted from the manifest.
// Also locks the field names of the other lists: a misspelled field name is
// silently ignored by updateObjSpec (it only copies fields that are found).
func TestScheduleController_UpdateJobSpec(t *testing.T) {
	// WithTypeConverters: the fake client's default apply-configuration type
	// converter reuses a per-GroupVersion merge manager across fake clients, so
	// an earlier unstructured core/v1 object (e.g. the PVC test above) makes a
	// later core/v1 create fail with "expected objects with types from the same
	// schema". The deduced converter keys correctly per kind and is closer to
	// how the real apiserver treats these unstructured manifests.
	fakeClientWorkload := runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).
		WithTypeConverters(managedfields.NewDeducedTypeConverter()).Build()

	existingJob := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "batch/v1",
			"kind":       "Job",
			"metadata": map[string]interface{}{
				"name":      "my-job",
				"namespace": "default",
			},
			"spec": map[string]interface{}{
				"parallelism":             int64(1),
				"completions":             int64(5),
				"backoffLimit":            int64(3),
				"activeDeadlineSeconds":   int64(100),
				"ttlSecondsAfterFinished": int64(100),
			},
		},
	}
	existingJob.SetGroupVersionKind(schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"})
	assert.NoError(t, fakeClientWorkload.Create(context.TODO(), existingJob))

	newJob := existingJob.DeepCopy()
	assert.NoError(t, unstructured.SetNestedField(newJob.Object, int64(2), "spec", "parallelism"))
	assert.NoError(t, unstructured.SetNestedField(newJob.Object, int64(7), "spec", "backoffLimit"))
	assert.NoError(t, unstructured.SetNestedField(newJob.Object, int64(200), "spec", "activeDeadlineSeconds"))
	assert.NoError(t, unstructured.SetNestedField(newJob.Object, int64(200), "spec", "ttlSecondsAfterFinished"))
	assert.NoError(t, unstructured.SetNestedField(newJob.Object, int64(99), "spec", "completions")) // immutable, must not apply

	scheduleController := NewScheduleController(fakeClientWorkload, nil, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, nil, true, false)

	assert.NoError(t, scheduleController.updateJobSpec(context.TODO(), existingJob, newJob))

	updatedJob := &unstructured.Unstructured{}
	updatedJob.SetGroupVersionKind(schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"})
	assert.NoError(t, fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "my-job",
	}, updatedJob))
	spec, _, err := unstructured.NestedMap(updatedJob.Object, "spec")
	assert.NoError(t, err)

	// Mutable fields must be updated.
	assert.Equal(t, int64(2), spec["parallelism"])
	assert.Equal(t, int64(7), spec["backoffLimit"])
	assert.Equal(t, int64(200), spec["activeDeadlineSeconds"])
	assert.Equal(t, int64(200), spec["ttlSecondsAfterFinished"])
	// Immutable fields must be left alone.
	assert.Equal(t, int64(5), spec["completions"])
}

func TestScheduleController_UpdatePodSpec(t *testing.T) {
	// WithTypeConverters for the same reason as TestScheduleController_UpdateJobSpec.
	fakeClientWorkload := runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).
		WithTypeConverters(managedfields.NewDeducedTypeConverter()).Build()

	existingPod := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Pod",
			"metadata": map[string]interface{}{
				"name":      "my-pod",
				"namespace": "default",
			},
			"spec": map[string]interface{}{
				"activeDeadlineSeconds":         int64(100),
				"terminationGracePeriodSeconds": int64(30),
				"restartPolicy":                 "Always",
				"tolerations": []interface{}{
					map[string]interface{}{"key": "old-toleration", "operator": "Exists"},
				},
				"containers": []interface{}{
					map[string]interface{}{"name": "c", "image": "nginx:1.0"},
				},
			},
		},
	}
	existingPod.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"})
	assert.NoError(t, fakeClientWorkload.Create(context.TODO(), existingPod))

	newPod := existingPod.DeepCopy()
	assert.NoError(t, unstructured.SetNestedField(newPod.Object, int64(50), "spec", "activeDeadlineSeconds"))
	assert.NoError(t, unstructured.SetNestedField(newPod.Object, int64(60), "spec", "terminationGracePeriodSeconds"))
	assert.NoError(t, unstructured.SetNestedField(newPod.Object, "Never", "spec", "restartPolicy")) // immutable, must not apply
	assert.NoError(t, unstructured.SetNestedSlice(newPod.Object, []interface{}{
		map[string]interface{}{"key": "old-toleration", "operator": "Exists"},
		map[string]interface{}{"key": "new-toleration", "operator": "Exists"},
	}, "spec", "tolerations"))
	assert.NoError(t, unstructured.SetNestedSlice(newPod.Object, []interface{}{
		map[string]interface{}{"name": "c", "image": "nginx:2.0"},
	}, "spec", "containers"))

	scheduleController := NewScheduleController(fakeClientWorkload, nil, nil, "kind-kind",
		newFakeControllerFactory(), &eventRecorderMock{}, FakeAgentMetrics, nil, true, false)

	assert.NoError(t, scheduleController.updatePodSpec(context.TODO(), existingPod, newPod))

	updatedPod := &unstructured.Unstructured{}
	updatedPod.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"})
	assert.NoError(t, fakeClientWorkload.Get(context.TODO(), types.NamespacedName{
		Namespace: "default",
		Name:      "my-pod",
	}, updatedPod))
	spec, _, err := unstructured.NestedMap(updatedPod.Object, "spec")
	assert.NoError(t, err)

	// Mutable fields must be updated.
	assert.Equal(t, int64(50), spec["activeDeadlineSeconds"])
	assert.Equal(t, int64(60), spec["terminationGracePeriodSeconds"])
	assert.Equal(t, []interface{}{
		map[string]interface{}{"key": "old-toleration", "operator": "Exists"},
		map[string]interface{}{"key": "new-toleration", "operator": "Exists"},
	}, spec["tolerations"])
	containers, _, _ := unstructured.NestedSlice(spec, "containers")
	assert.Equal(t, "nginx:2.0", containers[0].(map[string]interface{})["image"])
	// Immutable fields must be left alone.
	assert.Equal(t, "Always", spec["restartPolicy"])
}
