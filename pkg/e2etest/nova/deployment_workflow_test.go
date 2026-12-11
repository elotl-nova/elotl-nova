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
	"encoding/json"
	"testing"
	"time"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// printDebuggingInfo dumps pods in the host cluster's elotl namespace
// and deployments (default and elotl namespaces) from the Nova control
// plane and each workload cluster to aid debugging failed e2e tests.
func printDebuggingInfo(t *testing.T, hostClient, novaClient kubernetes.Interface, workloadClients ...kubernetes.Interface) {
	t.Helper()
	ctx, cancel := defaultContext()
	defer cancel()
	pods, err := hostClient.CoreV1().Pods("elotl").List(ctx, metav1.ListOptions{})
	assert.NoError(t, err, "nova host cluster unreachable")
	t.Log("--- DEBUGGING INFO: ---")
	t.Log("host cluster pods in elotl namespace:")
	t.Log("-------------------------------------")
	t.Log("--- NAME | NAMESPACE | STATUS ---")
	for _, pod := range pods.Items {
		t.Logf("%s | %s | %s", pod.GetName(), pod.GetNamespace(), pod.Status.Phase)
	}
	t.Log("-------------------------------------")
	deploys, err := novaClient.AppsV1().Deployments("default").List(ctx, metav1.ListOptions{})
	assert.NoError(t, err, "nova control plane unreachable")
	t.Log("--- Nova Control plane deployments: ---")
	t.Log("--- NAME | NAMESPACE | AVAILABLE REPLICAS / REPLICAS ---")
	for _, deploy := range deploys.Items {
		t.Logf("%s | %s | %v/%v", deploy.GetName(), deploy.GetNamespace(), deploy.Status.AvailableReplicas, deploy.Status.Replicas)
	}
	t.Log("-------------------------------------")

	for i, workloadClient := range workloadClients {
		for _, namespace := range []string{"default", "elotl"} {
			deploys, err = workloadClient.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
			assert.NoError(t, err, "workload cluster unreachable")
			t.Logf("--- Workload cluster %d %s namespace deployments: ---", i+1, namespace)
			t.Log("--- NAME | NAMESPACE | AVAILABLE REPLICAS / REPLICAS ---")
			for _, deploy := range deploys.Items {
				t.Logf("%s | %s | %v/%v", deploy.GetName(), deploy.GetNamespace(), deploy.Status.AvailableReplicas, deploy.Status.Replicas)
			}
			t.Log("-------------------------------------")
		}
	}
}

func TestPopulatingDeployment(t *testing.T) {
	f := NewKindFixture(t, 2)
	cp := f.ControlPlane()
	cluster1, cluster2 := f.Agent(1), f.Agent(2)

	novaDeploy := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/nginx_deployment.yaml", novaDeploy)
	// The testdata targets kind-workload-1 from the old fixed
	// three-cluster topology; retarget it to the leased agent.
	annotations := novaDeploy.GetAnnotations()
	annotations[nova.ClusterAnnotationKey] = cluster1.ClusterName()
	novaDeploy.SetAnnotations(annotations)
	objectNamespace := novaDeploy.GetNamespace()
	objectName := novaDeploy.GetName()

	// On failure mid-test, remove the deployment from the Nova API and
	// both workload clusters before the fixture uninstalls the agents,
	// so the released pool clusters are left clean.
	t.Cleanup(deleteDeploymentAndWait(t, cp.RuntimeClient(), cluster1.Runtime(), novaDeploy))
	t.Cleanup(deleteDeploymentAndWait(t, cp.RuntimeClient(), cluster2.Runtime(), novaDeploy))

	t.Run("creating deployment in nova control plane should result in deployment in workload cluster", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		_, err := cp.NovaClient().
			AppsV1().
			Deployments(objectNamespace).
			Create(ctx, novaDeploy, metav1.CreateOptions{})
		require.NoError(t, err, "creating deployment in nova control plane failed")

		err = waitForDeploymentRunning(ctx, t, cp.NovaClient(), objectNamespace, objectName, int32(1), deploymentReadyTimeout)
		if err != nil {
			printDebuggingInfo(t, cp.HostClient(), cp.NovaClient(), cluster1.Cluster(), cluster2.Cluster())
		}
		require.NoError(t, err)

		workloadDeploy, err := cluster1.Cluster().
			AppsV1().
			Deployments(objectNamespace).
			Get(ctx, objectName, metav1.GetOptions{})
		require.NoError(t, err)

		require.Equal(t, int32(1), workloadDeploy.Status.AvailableReplicas)
	})

	t.Run("status of deployment in workload cluster should be synced to nova control plane", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		syncedNovaDeploy, err := cp.NovaClient().
			AppsV1().
			Deployments(objectNamespace).
			Get(ctx, objectName, metav1.GetOptions{})
		require.NoError(t, err)

		require.Equal(t, int32(1), syncedNovaDeploy.Status.AvailableReplicas)
	})

	t.Run("changing replicas of deployment in nova control plane should result in updated deployment in workload cluster", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		scale, err := cp.NovaClient().
			AppsV1().
			Deployments(objectNamespace).
			GetScale(ctx, objectName, metav1.GetOptions{})
		require.NoError(t, err)

		scale.Spec.Replicas = 2
		_, err = cp.NovaClient().
			AppsV1().
			Deployments(objectNamespace).
			UpdateScale(ctx, objectName, scale, metav1.UpdateOptions{})
		require.NoError(t, err)

		err = waitForDeploymentRunning(ctx, t, cluster1.Cluster(), objectNamespace, objectName, scale.Spec.Replicas, deploymentScaleTimeout)

		require.NoError(t, err)
	})

	t.Run("updating target cluster annotation should move deployment from old cluster to new cluster", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()

		patch, err := json.Marshal(map[string]interface{}{
			"metadata": map[string]interface{}{
				"annotations": map[string]string{
					nova.ClusterAnnotationKey: cluster2.ClusterName(),
				},
			},
		})
		require.NoError(t, err)

		_, err = cp.NovaClient().AppsV1().Deployments(objectNamespace).Patch(ctx, objectName, types.MergePatchType, patch, metav1.PatchOptions{})
		require.NoError(t, err)

		// deployment should be deleted in the first workload cluster
		err = waitForObjectDeletion(ctx, t, cluster1.Runtime(), objectNamespace, objectName, novaDeploy.GroupVersionKind(), 30*time.Second)
		require.NoError(t, err)

		// deployment should now run in the second workload cluster
		err = waitForDeploymentRunning(ctx, t, cluster2.Cluster(), objectNamespace, objectName, 2, deploymentReadyTimeout)
		require.NoError(t, err)

	})

	// delete
	t.Run("delete deployment in nova control plane should result in deployment deletion in workload cluster", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		err := cp.NovaClient().
			AppsV1().
			Deployments(objectNamespace).
			Delete(ctx, objectName, metav1.DeleteOptions{})
		require.NoError(t, err)

		err = waitForObjectDeletion(ctx, t, cp.RuntimeClient(), objectNamespace, objectName, novaDeploy.GroupVersionKind(), 15*time.Second)
		require.NoError(t, err)

		err = waitForObjectDeletion(ctx, t, cluster1.Runtime(), objectNamespace, objectName, novaDeploy.GroupVersionKind(), 2*time.Second)
		require.NoError(t, err)

		err = waitForObjectDeletion(ctx, t, cluster2.Runtime(), objectNamespace, objectName, novaDeploy.GroupVersionKind(), 2*time.Second)
		require.NoError(t, err)
	})

}
