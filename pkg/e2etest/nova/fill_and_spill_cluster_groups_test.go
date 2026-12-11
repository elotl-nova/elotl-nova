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
	"github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
)

// setClusterCRLabel sets key=value in the labels of the Cluster CR
// with the given name, retrying on conflict.  The previous label is
// restored when the test ends, for clusters shared between tests.
func setClusterCRLabel(
	ctx context.Context,
	t *testing.T,
	c *versioned.Clientset,
	clusterName, key, value string,
) {
	t.Helper()
	oldValue, hadLabel, err := updateClusterCRLabel(ctx, c, clusterName, key, &value)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		var restore *string // nil removes the label again
		if hadLabel {
			restore = &oldValue
		}
		if _, _, err := updateClusterCRLabel(cleanCtx, c, clusterName, key, restore); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("cleanup: restore label %s on cluster %s: %v", key, clusterName, err)
		}
	})
}

// updateClusterCRLabel sets label key to *value, or removes it if value
// is nil, and returns the label's previous value and whether it was set.
func updateClusterCRLabel(
	ctx context.Context,
	c *versioned.Clientset,
	clusterName, key string,
	value *string,
) (oldValue string, hadLabel bool, err error) {
	err = retry.OnError(
		retry.DefaultRetry,
		apierrors.IsConflict,
		func() error {
			cluster, err := c.ClusterV1alpha1().Clusters().Get(
				ctx, clusterName, metav1.GetOptions{})
			if err != nil {
				return err
			}
			labels := cluster.GetLabels()
			if labels == nil {
				labels = map[string]string{}
			}
			oldValue, hadLabel = labels[key]
			if value == nil {
				delete(labels, key)
			} else {
				labels[key] = *value
			}
			cluster.SetLabels(labels)
			_, err = c.ClusterV1alpha1().Clusters().Update(
				ctx, cluster, metav1.UpdateOptions{})
			return err
		},
	)
	return oldValue, hadLabel, err
}

func TestFillAndSpillProviderLabelOnCluster(t *testing.T) {
	f := NewKindFixture(t, 2)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	clusterCRDClient := f.ControlPlane().ClusterCRDClient()
	novaClient := f.ControlPlane().RuntimeClient()
	ctx := t.Context()

	// The kind provider label set at registration is overridden so
	// the policies can prioritize by provider: cluster1 acts as aws,
	// cluster2 as gke.
	setClusterCRLabel(ctx, t, clusterCRDClient, cluster1.ClusterName(),
		"nova.elotl.co/cluster.provider", "aws")
	setClusterCRLabel(ctx, t, clusterCRDClient, cluster2.ClusterName(),
		"nova.elotl.co/cluster.provider", "gke")

	policy := &unstructured.Unstructured{}
	t.Log("create the schedule policy")
	elotlk8s.LoadResourceFromYaml(t, "testdata/fillandspill/fill_and_spill_policy_cluster_grp_provider.yaml", policy)
	require.NoError(t, novaClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, novaClient, policy.GetName())
	t.Cleanup(deleteObject(novaClient, policy))

	testDesc := "testing pod with policy with one match expression using provider, fill and spill should be enabled"
	t.Log(testDesc)

	t.Log("create the pod")
	t.Run(testDesc, func(t *testing.T) {
		pod := loadPodfilename(t, "testdata/pod_with_cluster_labels.yaml")
		t.Cleanup(deletePodFromCluster(cluster1.Cluster(), pod))
		t.Cleanup(deletePodFromCluster(cluster2.Cluster(), pod))
		t.Cleanup(deleteObject(novaClient, pod))

		require.NoError(t, novaClient.Create(ctx, pod))

		// cluster1 is aws, cluster2 is gke; the policy prioritizes gke
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx,
			time.Second,
			objectCreationPollTimeoutInSecs*time.Second,
			false,
			isObjectSynced(t, cluster2.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
		)

		require.NoError(t, novaClient.Delete(ctx, pod))
		require.NoError(t,
			waitForObjectDeletion(
				ctx,
				t,
				cluster2.Runtime(),
				pod.GetNamespace(),
				pod.GetName(),
				schema.GroupVersionKind{Group: "", Version: "v1", Kind: "pod"},
				objectDeletionPollTimeoutInSecs*time.Second,
			),
		)
	})

	t.Log("delete policy and ensure no error occurs")
	require.NoError(t, novaClient.Delete(ctx, policy))
}

func TestFillAndSpillUserLabelOnCluster(t *testing.T) {
	f := NewKindFixture(t, 2)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	clusterCRDClient := f.ControlPlane().ClusterCRDClient()
	novaClient := f.ControlPlane().RuntimeClient()
	ctx := t.Context()

	// A user-added label is used to prioritize clusters: cluster1 is
	// labeled env=cloud, cluster2 env=on-prem.
	setClusterCRLabel(ctx, t, clusterCRDClient, cluster1.ClusterName(), "env", "cloud")
	setClusterCRLabel(ctx, t, clusterCRDClient, cluster2.ClusterName(), "env", "on-prem")

	policy := &unstructured.Unstructured{}
	t.Log("create the schedule policy")
	elotlk8s.LoadResourceFromYaml(t, "testdata/fillandspill/fill_and_spill_policy_cluster_grp_labels.yaml", policy)
	require.NoError(t, novaClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, novaClient, policy.GetName())
	t.Cleanup(deleteObject(novaClient, policy))

	testDesc := "testing pod with policy with one match expression using user-added cluster label, fill and spill should be enabled"
	t.Log(testDesc)

	t.Log("create the pod")
	t.Run(testDesc, func(t *testing.T) {
		// the policy prioritizes the cluster labeled env: on-prem
		createSyncAndDeletePod(ctx, t, novaClient,
			"testdata/pod_with_cluster_labels.yaml",
			cluster2, cluster1, cluster2)
	})

	t.Log("delete policy and ensure no error occurs")
	require.NoError(t, novaClient.Delete(ctx, policy))
}
