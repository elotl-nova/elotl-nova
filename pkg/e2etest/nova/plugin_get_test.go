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
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestPluginGetClusters(t *testing.T) {
	f := NewKindFixture(t, 2)

	cmdArgs := []string{"nova", "get", "clusters"}
	resp, err := runKubectlNova(t, f.NovaKubeconfig(), cmdArgs)
	require.NoError(t, err)

	require.Contains(t, resp, f.Agent(1).ClusterName())
	require.Contains(t, resp, f.Agent(2).ClusterName())
}

func TestPluginGetDeployments(t *testing.T) {
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	ctx := t.Context()

	novaDeploy := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/nginx_deployment_plugin.yaml", novaDeploy)
	// The testdata targets kind-workload-1 from the old fixed
	// three-cluster topology; retarget it to the leased agent.
	clusterName := f.Agent(1).ClusterName()
	annotations := novaDeploy.GetAnnotations()
	annotations[nova.ClusterAnnotationKey] = clusterName
	novaDeploy.SetAnnotations(annotations)
	objectNamespace := novaDeploy.GetNamespace()
	objectName := novaDeploy.GetName()

	_, err := cp.NovaClient().
		AppsV1().
		Deployments(objectNamespace).
		Create(ctx, novaDeploy, metav1.CreateOptions{})
	require.NoError(t, err, "creating deployment in nova control plane failed")
	t.Cleanup(deleteDeploymentAndWait(t, cp.RuntimeClient(), f.Agent(1).Runtime(), novaDeploy))

	require.NoError(t,
		waitForDeploymentRunning(ctx, t, cp.NovaClient(), objectNamespace, objectName, int32(1), deploymentReadyTimeout))

	cmdArgs := []string{"nova", "get", "deployments", "-n", objectNamespace}
	resp, err := runKubectlNova(t, f.NovaKubeconfig(), cmdArgs)
	require.NoError(t, err)

	require.Contains(t, resp, objectName)
	require.Contains(t, resp, clusterName, "CLUSTER column should list the target cluster")
}

func TestPluginGetSchedulegroups(t *testing.T) {
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	ctx := t.Context()

	groupPolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_policy_plugin.yaml", groupPolicy)
	// The testdata targets kind-workload-1 from the old fixed
	// three-cluster topology; retarget it to the leased agent.
	groupPolicy.Spec.ClusterSelector.MatchLabels["kubernetes.io/metadata.name"] = agent.ClusterName()
	require.NoError(t, cp.RuntimeClient().Create(ctx, groupPolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(cp.RuntimeClient().Delete(cleanCtx, groupPolicy)); err != nil {
			t.Errorf("cleanup: delete groupPolicy: %v", err)
		}
	})
	deploy := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_plugin.yaml", deploy)
	deploy.SetNamespace(apiv1.NamespaceDefault)
	require.NoError(t, cp.RuntimeClient().Create(ctx, deploy))
	t.Cleanup(deleteDeploymentAndWait(t, cp.RuntimeClient(), agent.Runtime(), deploy))

	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		agent.Cluster(),
		deploy.GetNamespace(),
		deploy.GetName(),
		1,
		deploymentReadyTimeout,
	), "deploy %s should be running in workload cluster", deploy.GetName())

	cmdArgs := []string{"nova", "get", "schedulegroups"}
	resp, err := runKubectlNova(t, f.NovaKubeconfig(), cmdArgs)
	require.NoError(t, err)

	require.Contains(t, resp, "NOVA POLICY NAME")
	require.Contains(t, resp, "test-schedule-policy-plugin")
	require.Contains(t, resp, agent.ClusterName(), "NOVA WORKLOAD CLUSTER column should list the assigned cluster")
}

// deleteDeploymentAndWait deletes deploy from the Nova API and waits
// for the agent to remove its copy from the workload cluster.  It is
// meant to be passed to t.Cleanup: without the wait, the fixture's
// agent uninstall (registered as an earlier, hence later-running,
// cleanup) could kill the agent mid-deletion and orphan the
// deployment in the workload cluster, leaving the released pool
// cluster dirty for its next lease.
func deleteDeploymentAndWait(t *testing.T, novaClient, workloadClient client.Client, deploy *appsv1.Deployment) func() {
	return func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, deploy)); err != nil {
			t.Errorf("cleanup: delete deployment: %v", err)
			return
		}
		if err := waitForObjectDeletion(cleanCtx, t, workloadClient, deploy.GetNamespace(), deploy.GetName(), deployGvk, cleanupTimeout); err != nil {
			t.Errorf("cleanup: deployment not removed from workload cluster: %v", err)
		}
	}
}

// pluginCmdTimeout bounds a single kubectl-nova plugin invocation.
const pluginCmdTimeout = 2 * time.Minute

// runKubectlNova runs "kubectl nova <cmdArgs>" against the cluster
// reachable via the given kubeconfig, returning its combined output.
func runKubectlNova(t *testing.T, kubeconfig string, cmdArgs []string) (string, error) {
	// Bound the invocation: a hung kubectl would otherwise stall the
	// test until the whole go test run times out.
	ctx, cancel := context.WithTimeout(t.Context(), pluginCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", cmdArgs...)
	// Replace any ambient KUBECONFIG instead of appending it: with
	// duplicate entries the first one wins, so an appended value is
	// ignored when KUBECONFIG is already set (the fixture deduplicates
	// for the same reason, see envWithKubeconfig).
	environ := os.Environ()
	env := make([]string, 0, len(environ)+1)
	for _, e := range environ {
		if !strings.HasPrefix(e, "KUBECONFIG=") {
			env = append(env, e)
		}
	}
	env = append(env, "KUBECONFIG="+kubeconfig)
	cmd.Env = env

	buf := new(bytes.Buffer)
	cmd.Stdout = buf
	cmd.Stderr = buf
	if err := cmd.Run(); err != nil {
		return buf.String(), fmt.Errorf("kubectl %s: %w\n%s",
			strings.Join(cmdArgs, " "), err, buf.String())
	}
	return buf.String(), nil
}
