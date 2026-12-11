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
	"testing"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestApplyObjectSpreadMutationsFromYaml(t *testing.T) {
	t.Run("deployment", func(t *testing.T) {
		deploy := newEmptyUnstructured(schema.GroupVersionKind{
			Group:   appsv1.GroupName,
			Version: appsv1.SchemeGroupVersion.Version,
			Kind:    DeploymentKind,
		})

		elotlk8s.LoadResourceFromYaml(t, "testdata/deployment_spread.yaml", deploy)
		cluster := "kind-workload-1"
		applyObjectSpreadMutations(deploy, cluster, map[string]int64{"kind-workload-1": 2})
		copyDeploy := &appsv1.Deployment{}

		assert.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(deploy.UnstructuredContent(), copyDeploy))
		expected := int32(2)
		assert.Equal(t, expected, *copyDeploy.Spec.Replicas)
		checkLabelAndAnnotation(t, copyDeploy)
	})

	t.Run("replicaset", func(t *testing.T) {
		replicaset := newEmptyUnstructured(schema.GroupVersionKind{
			Group:   appsv1.GroupName,
			Version: "v1",
			Kind:    "ReplicaSet",
		})

		elotlk8s.LoadResourceFromYaml(t, "testdata/replicaset_spread.yaml", replicaset)
		cluster := "kind-workload-1"
		applyObjectSpreadMutations(replicaset, cluster, map[string]int64{"kind-workload-1": 5})
		copyRS := &appsv1.ReplicaSet{}

		assert.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(replicaset.UnstructuredContent(), copyRS))
		expected := int32(5)
		assert.Equal(t, expected, *copyRS.Spec.Replicas)
		checkLabelAndAnnotation(t, copyRS)
	})

	t.Run("job", func(t *testing.T) {
		job := newEmptyUnstructured(schema.GroupVersionKind{
			Group:   batchv1.GroupName,
			Version: "v1",
			Kind:    "Job",
		})

		elotlk8s.LoadResourceFromYaml(t, "testdata/job_spread.yaml", job)
		cluster := "kind-workload-1"
		applyObjectSpreadMutations(job, cluster, map[string]int64{"kind-workload-1": 1})
		copyJob := &batchv1.Job{}

		assert.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(job.UnstructuredContent(), copyJob))
		expected := int32(1)
		assert.Equal(t, expected, *copyJob.Spec.Parallelism)
		checkLabelAndAnnotation(t, copyJob)
	})

}

func checkLabelAndAnnotation(t *testing.T, obj client.Object) {
	assert.NotEmpty(t, obj.GetLabels()[SpreadProductLabel])
	assert.NotEmpty(t, obj.GetAnnotations()[MergeStatusTrialAnnotation])
}

// The tests below use one workload: Deployment "web" in namespace "default", as seen by the
// agent of cluster "workload-1". Its control plane copy is named "web-original".

var errStatusCMAPI = errors.New("api server unavailable")

func failStatusCMList(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
	return errStatusCMAPI
}

func failStatusCMCreate(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
	return errStatusCMAPI
}

func failStatusCMUpdate(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
	return errStatusCMAPI
}

// statusCMTestLabels are the labels of the status ConfigMap for the test workload.
func statusCMTestLabels() map[string]string {
	return map[string]string{
		MergeStatusLabelNamespace:  "default",
		MergeStatusLabelObjectName: "web-original",
		MergeStatusLabelOrigin:     elotlk8s.ComputeHashFromString("web"),
		MergeStatusClusterOrigin:   "workload-1",
		MergeStatusGroupLabel:      "apps",
		MergeStatusKindLabel:       DeploymentKind,
		MergeStatusVersionLabel:    "v1",
	}
}

// newTestStatusController returns a Deployment StatusController for cluster "workload-1" whose
// control plane client is a fake client holding objs.
func newTestStatusController(objs ...client.Object) *StatusController {
	return &StatusController{
		cpClient:    runtimefake.NewClientBuilder().WithObjects(objs...).Build(),
		gvk:         schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: DeploymentKind},
		clusterName: "workload-1",
	}
}

// withFailingClient makes the controller's control plane client fail the calls set in funcs.
func withFailingClient(s *StatusController, funcs interceptor.Funcs) *StatusController {
	s.cpClient = interceptor.NewClient(s.cpClient.(client.WithWatch), funcs)
	return s
}

// newTestStatusWorkload returns the test workload with the given status.
func newTestStatusWorkload(status map[string]any) *unstructured.Unstructured {
	u := newEmptyUnstructured(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: DeploymentKind})
	u.SetName("web")
	u.SetNamespace("default")
	u.SetAnnotations(map[string]string{MergeStatusTrialAnnotation: "web-original"})
	u.Object["status"] = status
	return u
}

// newTestStatusCM returns a status ConfigMap for the test workload holding status {"replicas": 1}.
func newTestStatusCM(name string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: SpecialNamespaceForStatusCMs,
			Labels:    statusCMTestLabels(),
		},
		Data: map[string]string{"status": base64.StdEncoding.EncodeToString([]byte(`{"replicas":1}`))},
	}
}

func decodeStatusCM(t *testing.T, cm corev1.ConfigMap) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(cm.Data["status"])
	require.NoError(t, err)
	var status map[string]any
	require.NoError(t, json.Unmarshal(raw, &status))
	return status
}

func listStatusCMs(t *testing.T, s *StatusController) []corev1.ConfigMap {
	t.Helper()
	list := &corev1.ConfigMapList{}
	require.NoError(t, s.cpClient.List(context.Background(), list, client.InNamespace(SpecialNamespaceForStatusCMs)))
	return list.Items
}

func TestGetStatusCmLabels(t *testing.T) {
	s := newTestStatusController()

	labels := s.getStatusCmLabels("web", newTestStatusWorkload(nil))

	assert.Equal(t, statusCMTestLabels(), labels)
}

func TestFindStatusCMForObject(t *testing.T) {
	ctx := context.Background()
	workload := newTestStatusWorkload(nil)

	t.Run("returns the ConfigMap of this cluster", func(t *testing.T) {
		otherCluster := newTestStatusCM("web-workload-2")
		otherCluster.Labels[MergeStatusClusterOrigin] = "workload-2"
		s := newTestStatusController(newTestStatusCM("web-workload-1"), otherCluster)

		cm, err := s.findStatusCMForObject(ctx, "web", workload)

		require.NoError(t, err)
		assert.Equal(t, "web-workload-1", cm.Name)
	})

	t.Run("returns NotFound when there is none", func(t *testing.T) {
		otherCluster := newTestStatusCM("web-workload-2")
		otherCluster.Labels[MergeStatusClusterOrigin] = "workload-2"
		s := newTestStatusController(otherCluster)

		_, err := s.findStatusCMForObject(ctx, "web", workload)

		assert.True(t, apierrors.IsNotFound(err), "expected NotFound, got %v", err)
	})

	t.Run("returns an error when more than one matches", func(t *testing.T) {
		s := newTestStatusController(newTestStatusCM("a"), newTestStatusCM("b"))

		_, err := s.findStatusCMForObject(ctx, "web", workload)

		assert.ErrorContains(t, err, "expected 1 object matching selector")
	})

	t.Run("returns List errors", func(t *testing.T) {
		s := withFailingClient(newTestStatusController(), interceptor.Funcs{List: failStatusCMList})

		_, err := s.findStatusCMForObject(ctx, "web", workload)

		assert.ErrorIs(t, err, errStatusCMAPI)
	})
}

func TestCreateOrUpdateStatusCM(t *testing.T) {
	ctx := context.Background()

	t.Run("creates the ConfigMap", func(t *testing.T) {
		s := newTestStatusController()

		err := s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(map[string]any{"replicas": int64(3)}))

		require.NoError(t, err)
		cms := listStatusCMs(t, s)
		require.Len(t, cms, 1)
		assert.Equal(t, "web-default-workload-1", cms[0].Name)
		assert.Equal(t, statusCMTestLabels(), cms[0].Labels)
		assert.Equal(t, []string{SchedulerFinalizer}, cms[0].Finalizers)
		assert.Equal(t, map[string]any{"replicas": float64(3)}, decodeStatusCM(t, cms[0]))
	})

	t.Run("creates the ConfigMap for every supported kind", func(t *testing.T) {
		for _, kind := range []string{DeploymentKind, StatefulSetKind, ReplicaSetKind, JobKind, ServiceKind, NIMServiceKind, NIMCacheKind} {
			s := newTestStatusController()
			s.gvk.Kind = kind

			require.NoError(t, s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(nil)), kind)

			assert.Len(t, listStatusCMs(t, s), 1, kind)
		}
	})

	t.Run("updates the existing ConfigMap", func(t *testing.T) {
		s := newTestStatusController(newTestStatusCM("existing"))

		err := s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(map[string]any{"replicas": int64(5)}))

		require.NoError(t, err)
		cms := listStatusCMs(t, s)
		require.Len(t, cms, 1)
		assert.Equal(t, "existing", cms[0].Name)
		assert.Equal(t, map[string]any{"replicas": float64(5)}, decodeStatusCM(t, cms[0]))
	})

	t.Run("updates an existing ConfigMap that has no data", func(t *testing.T) {
		existing := newTestStatusCM("existing")
		existing.Data = nil
		s := newTestStatusController(existing)

		err := s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(map[string]any{"replicas": int64(5)}))

		require.NoError(t, err)
		cms := listStatusCMs(t, s)
		require.Len(t, cms, 1)
		assert.Equal(t, map[string]any{"replicas": float64(5)}, decodeStatusCM(t, cms[0]))
	})

	t.Run("does nothing for unsupported kinds", func(t *testing.T) {
		s := newTestStatusController()
		s.gvk = schema.GroupVersionKind{Version: "v1", Kind: PodKind}

		err := s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(nil))

		require.NoError(t, err)
		assert.Empty(t, listStatusCMs(t, s))
	})

	t.Run("returns an error when the status is not an object", func(t *testing.T) {
		s := newTestStatusController()
		workload := newTestStatusWorkload(nil)
		workload.Object["status"] = "not-an-object"

		err := s.createOrUpdateStatusCM(ctx, "web", workload)

		assert.Error(t, err)
	})

	t.Run("returns an error when more than one ConfigMap matches", func(t *testing.T) {
		s := newTestStatusController(newTestStatusCM("a"), newTestStatusCM("b"))

		err := s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(nil))

		assert.ErrorContains(t, err, "expected 1 object matching selector")
	})

	t.Run("returns List errors", func(t *testing.T) {
		s := withFailingClient(newTestStatusController(), interceptor.Funcs{List: failStatusCMList})

		assert.ErrorIs(t, s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(nil)), errStatusCMAPI)
	})

	t.Run("returns Create errors", func(t *testing.T) {
		s := withFailingClient(newTestStatusController(), interceptor.Funcs{Create: failStatusCMCreate})

		assert.ErrorIs(t, s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(nil)), errStatusCMAPI)
	})

	t.Run("returns Update errors", func(t *testing.T) {
		s := withFailingClient(newTestStatusController(newTestStatusCM("existing")), interceptor.Funcs{Update: failStatusCMUpdate})

		assert.ErrorIs(t, s.createOrUpdateStatusCM(ctx, "web", newTestStatusWorkload(nil)), errStatusCMAPI)
	})
}
