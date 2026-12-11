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
	"strings"
	"testing"
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova/webhook"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	objectCreationPollTimeoutInSecs = 90
	objectDeletionPollTimeoutInSecs = 90
	admissionWebhookErrMsg          = "admission webhook \"schedulepolicy.nova.co\" denied the request: spec.OrderedClusterSelector: Forbidden: "
)

// loadFillAndSpillPolicy loads a fill-and-spill policy from YAML and
// retargets its ordered cluster selector to the given clusters, in
// priority order.  The testdata files list the legacy
// kind-workload-1/2 cluster names, which do not exist in the Kind
// pool.
func loadFillAndSpillPolicy(
	t *testing.T,
	path, preferredCluster, nextCluster string,
) *policyv1alpha1.SchedulePolicy {
	t.Helper()
	policy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, path, policy)
	exprs := policy.Spec.OrderedClusterSelector.MatchExpressions
	if len(exprs) != 1 {
		t.Fatalf("expected exactly one orderedClusterSelector"+
			" match expression in %s, got %d", path, len(exprs))
	}
	exprs[0].Values = []string{preferredCluster, nextCluster}
	return policy
}

// deletePodFromCluster deletes the pod directly on the given
// workload cluster so a failed test cannot leave it behind when the
// lease is released.  Tests register it for every workload cluster,
// since a failure may have scheduled the pod to the unexpected one.
func deletePodFromCluster(
	c kubernetes.Interface,
	pod *unstructured.Unstructured,
) func() {
	return func() {
		cleanCtx, cancel := context.WithTimeout(
			context.Background(), cleanupTimeout)
		defer cancel()
		_ = c.CoreV1().Pods(pod.GetNamespace()).Delete(
			cleanCtx, pod.GetName(), metav1.DeleteOptions{})
	}
}

// createSyncAndDeletePod creates the pod from podFile via the Nova
// API, waits for it to appear on the target cluster, then deletes it
// and waits for its removal from that cluster.  Cleanup deletes the
// pod from every given workload cluster so a failed test cannot
// leave a leased cluster dirty.
func createSyncAndDeletePod(
	ctx context.Context,
	t *testing.T,
	novaClient client.Client,
	podFile string,
	target *AgentClient,
	workloadClusters ...*AgentClient,
) {
	pod := loadPodfilename(t, podFile)
	for _, c := range workloadClusters {
		t.Cleanup(deletePodFromCluster(c.Cluster(), pod))
	}
	t.Cleanup(deleteObject(novaClient, pod))

	require.NoError(t, novaClient.Create(ctx, pod))
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		objectCreationPollTimeoutInSecs*time.Second,
		false,
		isObjectSynced(t, target.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
	)

	require.NoError(t, novaClient.Delete(ctx, pod))
	require.NoError(t,
		waitForObjectDeletion(
			ctx,
			t,
			target.Runtime(),
			pod.GetNamespace(),
			pod.GetName(),
			schema.GroupVersionKind{Group: "", Version: "v1", Kind: "pod"},
			objectDeletionPollTimeoutInSecs*time.Second,
		),
	)
}

func TestFillAndSpillSingleMatchExpressionsSingleExp(t *testing.T) {
	f := NewKindFixture(t, 2)
	novaClient := f.ControlPlane().RuntimeClient()
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	ctx := t.Context()

	policy := loadFillAndSpillPolicy(t,
		"testdata/fillandspill/fill_and_spill_policy_single_expr.yaml",
		cluster1.ClusterName(), cluster2.ClusterName())
	require.NoError(t, novaClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, novaClient, policy.GetName())
	t.Cleanup(deleteObject(novaClient, policy))

	testDesc := "testing pod with policy with one match expression and IN operator, fill and spill should be enabled"
	t.Run(testDesc, func(t *testing.T) {
		createSyncAndDeletePod(ctx, t, novaClient,
			"testdata/fillandspill/pod_with_labels_fillandspill.yaml",
			cluster1, cluster1, cluster2)
	})

	t.Log("delete policy and ensure no error occurs")
	require.NoError(t, novaClient.Delete(ctx, policy))
}

func TestFillAndSpillSingleMatchExpressionsReverseAlpha(t *testing.T) {
	f := NewKindFixture(t, 2)
	novaClient := f.ControlPlane().RuntimeClient()
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	ctx := t.Context()

	test2Desc := "testing pod with policy with 1 matchExpression and cluster list in reverse alphabetical order and IN operator, fill and spill enabled"
	t.Log(test2Desc)

	policy := loadFillAndSpillPolicy(t,
		"testdata/fillandspill/fill_and_spill_policy_single_expr_reverse.yaml",
		cluster2.ClusterName(), cluster1.ClusterName())
	require.NoError(t, novaClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, novaClient, policy.GetName())
	t.Cleanup(deleteObject(novaClient, policy))

	// create the pod
	t.Run(test2Desc, func(t *testing.T) {
		createSyncAndDeletePod(ctx, t, novaClient,
			"testdata/fillandspill/pod_with_labels_fillandspill.yaml",
			cluster2, cluster1, cluster2)
	})
	// delete policy and ensure no error occurs
	require.NoError(t, novaClient.Delete(ctx, policy))
}

func fillAndSpillPolicyExceptsError(
	novaClient client.Client,
	name string,
	errorMessage string,
) func(t *testing.T) {
	var (
		policyPath = fmt.Sprintf(
			"testdata/fillandspill/fill_and_spill_policy_%s.yaml",
			name,
		)
		expectedError = admissionWebhookErrMsg + errorMessage
	)

	return func(t *testing.T) {
		policy := &unstructured.Unstructured{}
		elotlk8s.LoadResourceFromYaml(t, policyPath, policy)

		err := novaClient.Create(t.Context(), policy)
		require.EqualError(t, err, expectedError)
	}
}

func TestFillAndSpillPolicyErrors(t *testing.T) {
	f := NewKindFixture(t, 0)
	novaClient := f.ControlPlane().RuntimeClient()

	t.Run(
		"Schedule policy with single label",
		fillAndSpillPolicyExceptsError(
			novaClient,
			"single_label",
			webhook.OrderedSelectorOneExprErrMsg,
		),
	)

	t.Run(
		"Schedule policy with multiple labels",
		fillAndSpillPolicyExceptsError(
			novaClient,
			"multiple_labels",
			webhook.OrderedSelectorOneExprErrMsg,
		),
	)

	for _, name := range []string{"NotIn", "DoesNotExist", "Exists"} {
		t.Run(
			fmt.Sprintf("Schedule policy with %s operator must error", name),
			fillAndSpillPolicyExceptsError(
				novaClient,
				strings.ToLower(name),
				webhook.OrderedSelectorInOperatorErrMsg,
			),
		)
	}
}
