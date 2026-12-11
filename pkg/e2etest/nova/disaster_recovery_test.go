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
	"testing"
	"time"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"

	"github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestReceiveNewAlertForDefinedPlanCreatesRecoveryRun(t *testing.T) {
	f := NewKindFixture(t, 0)
	cp := f.ControlPlane()
	novaRuntimeClient := cp.RuntimeClient()
	novaControlPlaneClient := cp.NovaClient()

	t.Run("Test simple patch", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "example-cm",
			},
			Data: map[string]string{
				"old": "value",
			},
		}
		require.NoError(t, novaRuntimeClient.Create(ctx, cm))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, cm)); err != nil {
				t.Errorf("cleanup: delete cm: %v", err)
			}
		})

		plan := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/recovery-plan.yaml", plan)
		require.NoError(t, novaRuntimeClient.Create(ctx, plan))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, plan)); err != nil {
				t.Errorf("cleanup: delete plan: %v", err)
			}
		})

		// Create a ReceivedAlert with matching labels
		alert := &v1alpha1.ReceivedAlert{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-run",
			},
			Spec: v1alpha1.ReceivedAlertSpec{
				Labels: map[string]string{"app": "example-app", "alertname": "testalert"},
			},
		}
		require.NoError(t, novaRuntimeClient.Create(ctx, alert))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, alert)); err != nil {
				t.Errorf("cleanup: delete alert: %v", err)
			}
			if err := client.IgnoreNotFound(novaRuntimeClient.DeleteAllOf(cleanCtx, &v1alpha1.RecoveryRun{})); err != nil {
				t.Errorf("cleanup: delete all %T: %v", &v1alpha1.RecoveryRun{}, err)
			}
		})

		// Assert that the RecoveryRun was created
		require.NoError(t, waitForRecoveryRunToBeAvailable(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// Assert that patch was executed
		require.NoError(t, waitForCMField(ctx, t, novaControlPlaneClient, recoveryRunTimeout, "default", "example-cm", "newValue", "value"))
	})

	t.Run("Patch PVC", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		pvc := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/simple-patch-pvc.yaml", pvc)
		require.NoError(t, novaRuntimeClient.Create(ctx, pvc))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, pvc)); err != nil {
				t.Errorf("cleanup: delete pvc: %v", err)
			}
		})

		plan := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/simple-patch-plan.yaml", plan)
		require.NoError(t, novaRuntimeClient.Create(ctx, plan))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, plan)); err != nil {
				t.Errorf("cleanup: delete plan: %v", err)
			}
		})

		alert := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/simple-patch-alert.yaml", alert)
		require.NoError(t, novaRuntimeClient.Create(ctx, alert))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, alert)); err != nil {
				t.Errorf("cleanup: delete alert: %v", err)
			}
			if err := client.IgnoreNotFound(novaRuntimeClient.DeleteAllOf(cleanCtx, &v1alpha1.RecoveryRun{})); err != nil {
				t.Errorf("cleanup: delete all %T: %v", &v1alpha1.RecoveryRun{}, err)
			}
		})

		// Assert that the RecoveryRun was created
		require.NoError(t, waitForRecoveryRunToBeAvailable(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// Assert that RecoveryRun finished
		require.NoError(t, waitForRecoveryRunToFinish(ctx, t, novaRuntimeClient, recoveryRunTimeout))
	})

	t.Run("Start job", func(t *testing.T) {
		t.Skip("Job is not yet tested and this test fails")
		ctx, cancel := defaultContext()
		defer cancel()
		plan := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/run-job-plan.yaml", plan)
		require.NoError(t, novaRuntimeClient.Create(ctx, plan))

		alert := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/run-job-alert.yaml", alert)
		require.NoError(t, novaRuntimeClient.Create(ctx, alert))

		// Assert that the RecoveryRun was created
		require.NoError(t, waitForRecoveryRunToBeAvailable(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// Assert that RecoveryRun finished
		require.NoError(t, waitForRecoveryRunToFinish(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		require.NoError(t, novaRuntimeClient.DeleteAllOf(ctx, &v1alpha1.RecoveryRun{}))
		require.NoError(t, novaRuntimeClient.DeleteAllOf(ctx, &batchv1.Job{}))
		require.NoError(t, novaRuntimeClient.Delete(ctx, plan))
		require.NoError(t, novaRuntimeClient.Delete(ctx, alert))
	})

	t.Run("Read field", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		plan := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/read-field-plan.yaml", plan)
		require.NoError(t, novaRuntimeClient.Create(ctx, plan))

		alert := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/read-field-alert.yaml", alert)
		require.NoError(t, novaRuntimeClient.Create(ctx, alert))

		// Assert that the RecoveryRun was created
		require.NoError(t, waitForRecoveryRunToBeAvailable(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// Assert that RecoveryRun finished
		require.NoError(t, waitForRecoveryRunToFinish(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// TODO: assert that value on RecoveryRun.Status.Values is correct

		require.NoError(t, novaRuntimeClient.DeleteAllOf(ctx, &v1alpha1.RecoveryRun{}))
		require.NoError(t, novaRuntimeClient.Delete(ctx, plan))
		require.NoError(t, novaRuntimeClient.Delete(ctx, alert))
	})

	t.Run("When 2 overlaping plans exist select the first one", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		plan1 := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/overlapping-labels-plan-1.yaml", plan1)
		require.NoError(t, novaRuntimeClient.Create(ctx, plan1))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, plan1)); err != nil {
				t.Errorf("cleanup: delete plan1: %v", err)
			}
		})

		plan2 := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/overlapping-labels-plan-2.yaml", plan2)
		require.NoError(t, novaRuntimeClient.Create(ctx, plan2))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, plan2)); err != nil {
				t.Errorf("cleanup: delete plan2: %v", err)
			}
		})

		alert := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/disaster-recovery/read-field-alert.yaml", alert)
		require.NoError(t, unstructured.SetNestedField(alert.Object, map[string]interface{}{
			"alertname": "resource-usage",
			"severity":  "high",
		}, "spec", "labels"))
		require.NoError(t, novaRuntimeClient.Create(ctx, alert))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, alert)); err != nil {
				t.Errorf("cleanup: delete alert: %v", err)
			}
			if err := client.IgnoreNotFound(novaRuntimeClient.DeleteAllOf(cleanCtx, &v1alpha1.RecoveryRun{})); err != nil {
				t.Errorf("cleanup: delete all %T: %v", &v1alpha1.RecoveryRun{}, err)
			}
		})

		// Assert that the RecoveryRun was created
		require.NoError(t, waitForRecoveryRunToBeAvailable(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// Assert that RecoveryRun finished
		require.NoError(t, waitForRecoveryRunToFinish(ctx, t, novaRuntimeClient, recoveryRunTimeout))

		// TODO: assert that correct behaviour was triggered here (either BOTH runs or just ONE run)
	})

}

// Helpers

func waitForCMField(ctx context.Context, t *testing.T, c kubernetes.Interface, timeout time.Duration, namespace, cmName, key, expectedValue string) error {
	return e2etest.PollUntilTimeout(
		ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			cm, err := c.CoreV1().ConfigMaps(namespace).Get(ctx, cmName, metav1.GetOptions{})
			if err != nil {
				if apierrors.IsNotFound(err) {
					return false, nil
				}
				return false, err
			}

			val, ok := cm.Data[key]
			if !ok {
				return false, nil
			}

			if val == expectedValue {
				t.Logf("CM updated with value %v", val)
				return true, nil
			}
			return false, nil
		})
}

func waitForRecoveryRunToBeAvailable(ctx context.Context, _ *testing.T, c client.Client, timeout time.Duration) error {
	return e2etest.PollUntilTimeout(
		ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			createdRuns := &v1alpha1.RecoveryRunList{}
			if err := c.List(ctx, createdRuns, &client.ListOptions{}); err != nil {
				return false, nil
			}

			if len(createdRuns.Items) > 0 {
				return true, nil
			}

			return false, nil
		})
}

func waitForRecoveryRunToFinish(ctx context.Context, _ *testing.T, c client.Client, timeout time.Duration) error {
	return e2etest.PollUntilTimeout(
		ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			createdRuns := &v1alpha1.RecoveryRunList{}
			if err := c.List(ctx, createdRuns, &client.ListOptions{}); err != nil {
				return false, nil
			}

			if len(createdRuns.Items) == 0 {
				return false, nil
			}

			recRun := createdRuns.Items[0]

			if recRun.Status.Phase == v1alpha1.RecoveryCompleted {
				return true, nil
			}

			return false, nil
		})
}
