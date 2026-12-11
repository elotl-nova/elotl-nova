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

	"github.com/stretchr/testify/require"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

const agentNamespace = "elotl"
const agentDeploymentName = "nova-agent"
const delegatedTestTimeout = 90 * time.Second

// patchAgentWithFlags adds extra command-line flags to the nova-agent container command
// and returns the original command so it can be restored later.
func patchAgentWithFlags(t *testing.T, c *kubernetes.Clientset, extraFlags ...string) []string {
	t.Helper()
	ctx, cancel := defaultContext()
	defer cancel()

	deploy, err := c.AppsV1().Deployments(agentNamespace).Get(ctx, agentDeploymentName, metav1.GetOptions{})
	require.NoError(t, err, "get nova-agent deployment")

	originalCmd := deploy.Spec.Template.Spec.Containers[0].Command
	newCmd := make([]string, len(originalCmd), len(originalCmd)+len(extraFlags))
	copy(newCmd, originalCmd)
	newCmd = append(newCmd, extraFlags...)

	updated := deploy.DeepCopy()
	updated.Spec.Template.Spec.Containers[0].Command = newCmd
	_, err = c.AppsV1().Deployments(agentNamespace).Update(ctx, updated, metav1.UpdateOptions{})
	require.NoError(t, err, "update nova-agent deployment")
	return originalCmd
}

// restoreAgentCommand sets the nova-agent command back to cmd and waits for the rollout.
func restoreAgentCommand(t *testing.T, c *kubernetes.Clientset, cmd []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		deploy, err := c.AppsV1().Deployments(agentNamespace).Get(ctx, agentDeploymentName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		deploy.Spec.Template.Spec.Containers[0].Command = cmd
		_, err = c.AppsV1().Deployments(agentNamespace).Update(ctx, deploy, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		t.Errorf("cleanup: restore nova-agent command: %v", err)
		return
	}
	if err := e2etest.WaitForDeploymentRunning(
		ctx, t, c, agentNamespace, agentDeploymentName, 1, 5*time.Minute,
	); err != nil {
		t.Errorf("cleanup: nova-agent not running after restore: %v", err)
	}
}

// scheduleConfigMapName returns the name of the Schedule ConfigMap for a given pod.
func scheduleConfigMapName(podNamespace, podName string) string {
	return fmt.Sprintf("pod-%s-%s", podNamespace, podName)
}

// isScheduleConfigMapStatus returns a polling condition that is true when the Schedule ConfigMap
// for the given pod has the expected status value.
func isScheduleConfigMapStatus(t *testing.T, c *kubernetes.Clientset, clusterName, podNamespace, podName, expectedStatus string) wait.ConditionWithContextFunc {
	cmNamespace := scheduleNamespace(clusterName)
	cmName := scheduleConfigMapName(podNamespace, podName)
	return func(ctx context.Context) (bool, error) {
		cm, err := c.CoreV1().ConfigMaps(cmNamespace).Get(ctx, cmName, metav1.GetOptions{})
		if err != nil {
			if errors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		status := cm.Data["status"]
		t.Logf("schedule configmap %s/%s status: %q (want %q)", cmNamespace, cmName, status, expectedStatus)
		return status == expectedStatus, nil
	}
}

// TestOrchestrationDisabled verifies that when a nova-agent is configured with
// --orchestration-enabled=false and --rescheduling-enabled=false:
//   - A pod matching a SchedulePolicy targeting that cluster does NOT get placed there.
//   - The Schedule ConfigMap status is set to "delegated" instead of "applied".
func TestOrchestrationDisabled(t *testing.T) {
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	ctx, cancel := defaultContext()
	defer cancel()

	// Patch the agent to disable orchestration and rescheduling.
	// Leased Kind clusters are uninstalled after the test; shared
	// clusters are reused, so restore the agent's flags there.
	originalCmd := patchAgentWithFlags(t, agent.Cluster(),
		"--orchestration-enabled=false",
		"--rescheduling-enabled=false",
	)
	if f.ExistingClusters() {
		t.Cleanup(func() { restoreAgentCommand(t, agent.Cluster(), originalCmd) })
	}

	// Bounce the agent so it picks up the new flags.
	ShutDownAgent(t, agent.Cluster())
	RestartAgent(t, agent.Cluster())
	require.NoError(t, e2etest.WaitForDeploymentRunning(
		ctx, t, agent.Cluster(),
		agentNamespace, agentDeploymentName, 1, 5*time.Minute,
	))

	// Create a SchedulePolicy that pins pods with label=value in namespace default to the workload cluster.
	policy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_policy_delegated.yaml", policy)
	// Target the leased workload cluster; the pool cluster name is
	// only known at runtime.
	require.NoError(t, unstructured.SetNestedField(
		policy.Object, agent.ClusterName(),
		"spec", "clusterSelector", "matchLabels", "kubernetes.io/metadata.name"))
	require.NoError(t, cp.RuntimeClient().Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, cp.RuntimeClient(), policy.GetName())
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = cp.RuntimeClient().Delete(cleanCtx, policy)
	})

	// Create a pod that matches the policy.
	pod := loadPodfilename(t, "testdata/pod_delegated.yaml")
	require.NoError(t, cp.RuntimeClient().Create(ctx, pod))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = cp.RuntimeClient().Delete(cleanCtx, pod)
	})

	// Wait for the Schedule ConfigMap in the CP cluster to reach "delegated" status.
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		delegatedTestTimeout,
		true,
		isScheduleConfigMapStatus(
			t,
			cp.NovaClient(),
			agent.ClusterName(),
			pod.GetNamespace(),
			pod.GetName(),
			nova.ScheduleDelegated,
		),
	), "schedule configmap status never reached %q", nova.ScheduleDelegated)

	// The pod must NOT have been placed on the workload cluster.
	require.Error(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		podCreationWaitTime*time.Second,
		true,
		isObjectSynced(t, agent.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
		"pod should not be present in the workload cluster when orchestration is disabled",
	)

}
