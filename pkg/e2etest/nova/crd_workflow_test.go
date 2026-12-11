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

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"

	"github.com/stretchr/testify/require"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"time"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"
)

func updateReplica(t *testing.T, crd *unstructured.Unstructured, newReplicas int64, replicasParentKey string) {
	t.Helper()
	parentMap, _, err := unstructured.NestedMap(crd.Object, replicasParentKey)
	require.NoError(t, err)
	if parentMap == nil {
		parentMap = map[string]any{}
	}
	parentMap["replicas"] = newReplicas
	err = unstructured.SetNestedMap(crd.Object, parentMap, replicasParentKey)
	require.NoError(t, err)
}

// getReplica returns the replicas value under replicasParentKey and
// whether it was present.  Callers polling for a sync must treat a
// missing field as "not synced yet" rather than a failure.
func getReplica(t *testing.T, crd *unstructured.Unstructured, replicasParentKey string) (int64, bool) {
	t.Helper()
	value, found, err := unstructured.NestedInt64(crd.Object, replicasParentKey, "replicas")
	require.NoError(t, err)
	return value, found
}

func TestSyncingCRD(t *testing.T) {
	// CRD - Custom Resource Definition
	// CR  - Custom Resource (object)
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	ctx, cancel := defaultContext()
	defer cancel()

	targetCluster := func(obj *unstructured.Unstructured) {
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[nova.ClusterAnnotationKey] = agent.ClusterName()
		obj.SetAnnotations(annotations)
	}

	// cleanupSyncedObject registers a cleanup that deletes obj from
	// the Nova API and waits for the deletion to propagate to the
	// workload cluster.  If propagation stalls, the object is
	// deleted directly so the leased pool clusters are returned
	// clean.
	cleanupSyncedObject := func(namespace, name string, obj *unstructured.Unstructured) {
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := cp.RuntimeClient().Delete(cleanCtx, obj.DeepCopy()); err != nil && !errors.IsNotFound(err) {
				t.Errorf("cleanup: delete %s %s/%s from Nova: %v", obj.GetKind(), namespace, name, err)
			}
			if err := waitForObjectDeletion(cleanCtx, t, agent.Runtime(), namespace, name, obj.GroupVersionKind(), crdSyncTimeout); err != nil {
				if err := agent.Runtime().Delete(cleanCtx, obj.DeepCopy()); err != nil && !errors.IsNotFound(err) {
					t.Logf("cleanup: delete %s %s/%s from workload cluster: %v", obj.GetKind(), namespace, name, err)
				}
			}
		})
	}

	// create CRD in Nova and it will be synced to the workload cluster because it has annotation
	crdDef := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/crontab_crd.yaml", crdDef)
	targetCluster(crdDef)
	cleanupSyncedObject("", "crontabs.stable.example.com", crdDef)

	err := cp.RuntimeClient().Create(ctx, crdDef.DeepCopy())
	require.NoError(t, err)

	crdObj := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/crontab_obj.yaml", crdObj)
	targetCluster(crdObj)
	cleanupSyncedObject("default", "my-crontab", crdObj)

	// wait for CRDs to finish creating
	t.Log("Waiting for CRD creation to complete in Nova")
	err = e2etest.PollUntilTimeout(ctx, time.Second, crdEstablishedTimeout, true, isObjectSynced(t, cp.RuntimeClient(), "", "crontabs.stable.example.com", crdDef))
	require.NoError(t, err, "Unable to sync control plane CRD")

	t.Log("Waiting for CRD creation to complete in workload cluster")
	err = e2etest.PollUntilTimeout(ctx, time.Second, 2*time.Minute, true, isObjectSynced(t, agent.Runtime(), "", "crontabs.stable.example.com", crdDef))
	require.NoError(t, err, "Unable to sync workload cluster CRD")

	// create CR object
	t.Log("Creating CR in Nova should result in a new CR in workload cluster")
	err = cp.RuntimeClient().Create(ctx, crdObj)
	require.NoError(t, err)

	err = e2etest.PollUntilTimeout(ctx, time.Second, 2*time.Minute, true, isObjectSynced(t, agent.Runtime(), "default", "my-crontab", crdObj))
	require.NoError(t, err, "CR not synced")

	t.Log("Updating CR in Nova should result in an updated CR in workload cluster")
	newReplicas := int64(100)
	// update crd obj in nova; the scheduler can update the object
	// (e.g. its target-cluster label) between Get and Update, so
	// retry on conflict with a fresh copy
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		newCrdObj := &unstructured.Unstructured{}
		newCrdObj.SetGroupVersionKind(crdObj.GroupVersionKind())
		if err := cp.RuntimeClient().Get(ctx, types.NamespacedName{
			Namespace: "default",
			Name:      "my-crontab",
		}, newCrdObj); err != nil {
			return err
		}
		updateReplica(t, newCrdObj, newReplicas, "spec")
		return cp.RuntimeClient().Update(ctx, newCrdObj)
	})
	require.NoError(t, err)

	// Poll for spec update to sync to workload cluster
	err = e2etest.PollUntilTimeout(ctx, time.Second, crdSyncTimeout, true, func(ctx context.Context) (bool, error) {
		workloadCrd := &unstructured.Unstructured{}
		workloadCrd.SetGroupVersionKind(crdObj.GroupVersionKind())
		err := agent.Runtime().Get(ctx, types.NamespacedName{
			Namespace: "default",
			Name:      "my-crontab",
		}, workloadCrd)
		if err != nil {
			return false, err
		}
		replicas, found := getReplica(t, workloadCrd, "spec")
		return found && replicas == newReplicas, nil
	})
	require.NoError(t, err, "spec update not synced to workload cluster")

	t.Log("Updating CR status in workload cluster should result in status update in Nova")
	statusReplicas := int64(50)
	// update crd status in workload cluster; the agent can update the
	// object between Get and Update, so retry on conflict with a
	// fresh copy
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		workloadCrd := &unstructured.Unstructured{}
		workloadCrd.SetGroupVersionKind(crdObj.GroupVersionKind())
		if err := agent.Runtime().Get(ctx, types.NamespacedName{
			Namespace: "default",
			Name:      "my-crontab",
		}, workloadCrd); err != nil {
			return err
		}
		updateReplica(t, workloadCrd, statusReplicas, "status")
		return agent.Runtime().Status().Update(ctx, workloadCrd)
	})
	require.NoError(t, err)

	// Poll for status update to sync to Nova control plane
	err = e2etest.PollUntilTimeout(ctx, time.Second, crdSyncTimeout, true, func(ctx context.Context) (bool, error) {
		novaCrd := &unstructured.Unstructured{}
		novaCrd.SetGroupVersionKind(crdObj.GroupVersionKind())
		err := cp.RuntimeClient().Get(ctx, types.NamespacedName{
			Namespace: "default",
			Name:      "my-crontab",
		}, novaCrd)
		if err != nil {
			return false, err
		}
		replicas, found := getReplica(t, novaCrd, "status")
		return found && replicas == statusReplicas, nil
	})
	require.NoError(t, err, "status update not synced to Nova control plane")

	t.Log("Deleting CR in nova should result in deleted CR in workload cluster")
	err = cp.RuntimeClient().Delete(ctx, crdObj)
	require.NoError(t, err)

	err = waitForObjectDeletion(ctx, t, agent.Runtime(), "default", "my-crontab", crdObj.GroupVersionKind(), 10*time.Second)
	require.NoError(t, err, "object should be deleted from workload cluster")
}
