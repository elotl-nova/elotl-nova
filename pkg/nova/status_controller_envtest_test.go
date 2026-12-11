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

//go:build envtest

package nova

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var controllerNameCounter atomic.Int32

// uniqueControllerName returns a controller name.
func uniqueControllerName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, controllerNameCounter.Add(1))
}

// spyReconciler counts how many times Reconcile was invoked.
type spyReconciler struct {
	count atomic.Int32
}

func (s *spyReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	s.count.Add(1)
	return reconcile.Result{}, nil
}

func (s *spyReconciler) Count() int {
	return int(s.count.Load())
}

// addStatusControllerSpy wires the StatusController predicates into a real controller manager
// but swaps the reconciler for a spy so we can verify that events are filtered correctly.
// NOTE: This must be kept in sync with StatusController.WithControllerManager().
func addStatusControllerSpy(mgr controllerruntime.Manager, gvk schema.GroupVersionKind, spy reconcile.Reconciler, name string) error {
	return controllerruntime.NewControllerManagedBy(mgr).
		For(newEmptyUnstructured(gvk)).
		Named(name).
		WithEventFilter(predicate.NewPredicateFuncs(isObjectScheduled)).
		WithEventFilter(predicate.Funcs{
			UpdateFunc: func(event event.UpdateEvent) bool {
				oldObject, _ := toUnstructured(event.ObjectOld)
				newObject, _ := toUnstructured(event.ObjectNew)
				return hasStatusChanged(oldObject, newObject) ||
					(!IsRayMultiClusterSpreadObject(oldObject) && IsRayMultiClusterSpreadObject(newObject))
			},
			CreateFunc: func(event event.CreateEvent) bool {
				obj, _ := toUnstructured(event.Object)
				return isRayMultiClusterSpreadWorker(obj) || isRayMultiClusterSpreadHeadService(obj) ||
					isLunaNoNodeAddRqstEvent(obj) || isNIMServiceGlobalService(obj)
			},
			DeleteFunc: func(event event.DeleteEvent) bool {
				obj, _ := toUnstructured(event.Object)
				_, ok := obj.GetLabels()[SpreadProductLabel]
				return ok
			},
		}).
		Complete(spy)
}

// startManagerWithSpy starts a manager with a status-controller spy registered for gvk.
func startManagerWithSpy(t *testing.T, cfg *rest.Config, gvk schema.GroupVersionKind, name string) (context.Context, client.Client, *spyReconciler) {
	t.Helper()

	mgr, err := controllerruntime.NewManager(cfg, controllerruntime.Options{Scheme: NewEnvtestScheme()})
	require.NoError(t, err)

	spy := &spyReconciler{}
	require.NoError(t, addStatusControllerSpy(mgr, gvk, spy, name))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		if err := mgr.Start(ctx); err != nil {
			t.Errorf("manager exited with error: %v", err)
		}
	}()

	syncCtx, syncCancel := context.WithTimeout(ctx, cacheSyncTimeout)
	defer syncCancel()
	require.True(t, mgr.GetCache().WaitForCacheSync(syncCtx), "cache failed to sync within %s", cacheSyncTimeout)

	cl := mgr.GetClient()
	ensureDefaultNamespace(ctx, t, cl)

	return ctx, cl, spy
}

func newTestPod(name string, labels map[string]string, annotations map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   envtestDefaultNamespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "test", Image: "nginx"},
			},
		},
	}
}

var podGVK = schema.GroupVersionKind{Version: "v1", Kind: "Pod"}

func TestEnvtest_StatusController_BaseFilter(t *testing.T) {
	_, cfg := StartEnvTest(t, crdDirectory)

	ctx, cl, spy := startManagerWithSpy(t, cfg, podGVK, uniqueControllerName("status-base-filter"))

	t.Run("isObjectScheduled returns true for objects with ScheduleLabelKey", func(t *testing.T) {
		pod := newTestPod("scheduled-pod", map[string]string{ScheduleLabelKey: "true"}, nil)
		require.True(t, isObjectScheduled(pod))
	})

	t.Run("isObjectScheduled returns true for objects with ClusterAnnotationKey", func(t *testing.T) {
		pod := newTestPod("annotated-pod", nil, map[string]string{ClusterAnnotationKey: "cluster-1"})
		require.True(t, isObjectScheduled(pod))
	})

	t.Run("isObjectScheduled returns false for regular unscheduled objects", func(t *testing.T) {
		pod := newTestPod("regular-pod", nil, nil)
		require.False(t, isObjectScheduled(pod))
	})

	t.Run("create regular pod does not trigger reconcile (isObjectScheduled filters it)", func(t *testing.T) {
		before := spy.Count()
		pod := newTestPod("regular-pod-2", nil, nil)
		require.NoError(t, cl.Create(ctx, pod))

		require.Eventually(t, func() bool {
			return spy.Count() == before
		}, eventuallyTimeout, eventuallyTick, "regular pod create should not trigger reconcile")
	})

	t.Run("create scheduled pod does not trigger reconcile via CreateFunc", func(t *testing.T) {
		before := spy.Count()
		pod := newTestPod("scheduled-create-pod", map[string]string{ScheduleLabelKey: "true"}, nil)
		require.NoError(t, cl.Create(ctx, pod))

		// isObjectScheduled returns true (base filter passes), but CreateFunc
		// returns false for regular scheduled pods (not Ray/Luna/NIM).
		require.Eventually(t, func() bool {
			return spy.Count() == before
		}, eventuallyTimeout, eventuallyTick, "scheduled pod create should not trigger reconcile via CreateFunc")
	})

	t.Run("update pod status triggers reconcile (hasStatusChanged)", func(t *testing.T) {
		pod := newTestPod("status-update-pod", map[string]string{ScheduleLabelKey: "true"}, nil)
		require.NoError(t, cl.Create(ctx, pod))

		before := spy.Count()

		freshPod := &corev1.Pod{}
		require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: pod.Name, Namespace: envtestDefaultNamespace}, freshPod))
		freshPod.Status.Phase = corev1.PodRunning
		require.NoError(t, cl.Status().Update(ctx, freshPod))

		require.Eventually(t, func() bool {
			return spy.Count() > before
		}, eventuallyTimeout, eventuallyTick, "status update should trigger reconcile")
	})

	t.Run("delete pod with SpreadProductLabel triggers reconcile", func(t *testing.T) {
		pod := newTestPod("spread-product-pod", map[string]string{
			ScheduleLabelKey:   "true",
			SpreadProductLabel: "true",
		}, nil)
		require.NoError(t, cl.Create(ctx, pod))
		createCount := spy.Count()

		require.NoError(t, cl.Delete(ctx, pod))

		require.Eventually(t, func() bool {
			return spy.Count() > createCount
		}, eventuallyTimeout, eventuallyTick, "delete of spread product should trigger reconcile")
	})
}

func TestEnvtest_StatusController_Registration(t *testing.T) {
	_, cfg := StartEnvTest(t, crdDirectory)

	startManagerWithSpy(t, cfg, podGVK, uniqueControllerName("status-registration"))
}
