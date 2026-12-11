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
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// deleteYBDemoNamespace removes the yb-demo namespace using
// deleteNamespaceByName (see knative_test.go).
func deleteYBDemoNamespace(t *testing.T, c client.Client) {
	t.Helper()
	deleteNamespaceByName(t, c, "yb-demo")
}

func TestYugabyteStack(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	novaRuntimeClient := cp.RuntimeClient()
	ctx, cancel := defaultContext()
	defer cancel()

	// remove a leftover yb-demo namespace (Terminating on a reused
	// pool cluster would break the Creates below)
	deleteYBDemoNamespace(t, novaRuntimeClient)
	deleteYBDemoNamespace(t, agent.Runtime())

	// create namespaces
	ns := &v1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "yb-demo",
		},
	}
	require.NoError(t, novaRuntimeClient.Create(ctx, ns))
	ns.SetResourceVersion("")

	require.NoError(t, agent.Runtime().Create(ctx, ns))

	// Load schedule policy
	yugabytePolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/yugabyte-policy.yaml", yugabytePolicy)
	// The testdata targets kind-workload-1 from the old fixed
	// three-cluster topology; retarget it to the leased agent.
	yugabytePolicy.Spec.ClusterSelector.MatchLabels["kubernetes.io/metadata.name"] = agent.ClusterName()
	require.NoError(t, novaRuntimeClient.Create(ctx, yugabytePolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = novaRuntimeClient.Delete(cleanCtx, yugabytePolicy)
	})
	waitForPolicyGrouping(ctx, t, novaRuntimeClient, yugabytePolicy.GetName())

	// TODO: do not use exec.Cmd, find a way to load a manifests with multiple resources
	kubeconfigEnvVar := fmt.Sprintf("KUBECONFIG=%s", f.NovaKubeconfig())
	workloadKubeconfigEnvVar := fmt.Sprintf("KUBECONFIG=%s", agent.kubeconfig)

	// create yugabyte stack
	kubectlApply(t, "testdata/yugabyte.yaml", kubeconfigEnvVar)
	t.Cleanup(func() {
		kubectlDelete(t, "testdata/yugabyte.yaml", kubeconfigEnvVar)
	})
	t.Cleanup(func() {
		deleteYBDemoNamespace(t, novaRuntimeClient)
		deleteYBDemoNamespace(t, agent.Runtime())
	})

	// check if yugabyte is working
	require.NoError(t, e2etest.PollUntilTimeout(ctx, 3*time.Second, waitTimeout, true, func(ctx context.Context) (bool, error) {
		// let's verify if all stateful sets are running at the same time.
		list, err := agent.Cluster().
			AppsV1().
			StatefulSets("yb-demo").
			List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=yb-demo"})

		if err != nil {
			return true, err
		}
		if len(list.Items) == 0 {
			return false, nil
		}

		for _, statefulSet := range list.Items {
			if statefulSet.Status.AvailableReplicas != statefulSet.Status.Replicas {
				return false, err
			}
		}
		t.Logf("all %d yb-demo stateful sets are running", len(list.Items))
		return true, nil
	}))

	// create job running a test
	kubectlApply(t, "testdata/test-job.yaml", workloadKubeconfigEnvVar)
	t.Cleanup(func() {
		kubectlDelete(t, "testdata/test-job.yaml", workloadKubeconfigEnvVar)
	})

	// check if job succeeded
	require.NoError(
		t,
		e2etest.WaitForJobComplete(ctx, t, agent.Cluster(), "default", "test-ysqlsh-job", waitTimeout),
		"job did not succeed in %s", waitTimeout,
	)
}
