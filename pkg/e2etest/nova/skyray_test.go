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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	quota "k8s.io/apiserver/pkg/quota/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestSkyRay(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	// Deferred calls run before the t.Cleanup functions below (also after a
	// require failure), so the Ray resources are still there to inspect.
	defer func() {
		if t.Failed() {
			dumpSkyRayDiagnostics(t, f)
		}
	}()
	cp := f.ControlPlane()
	novaRuntimeClient := cp.RuntimeClient()
	novaCPClusterCRDClient := cp.ClusterCRDClient()
	agents := []*AgentClient{f.Agent(1), f.Agent(2)}
	ctx, cancel := defaultContext()
	defer cancel()
	resourcesUpdateTimeout := 420 * time.Second
	clusterReadyTimeout := 360 * time.Second

	// resolve each agent's Nova Cluster CR name and its kubernetes
	// node name: the Cluster CR status keys AvailableResources by
	// the agent's kubernetes node names
	// (reportClusterNodesResourcesAndTaints in pkg/nova keys status
	// by node.GetName()), which on the pool clusters are
	// <pool-cluster>-control-plane, not the legacy
	// workload-N-control-plane
	type agentTargets struct {
		clusterName string
		nodeName    string
	}
	targets := make([]agentTargets, len(agents))
	for i, agent := range agents {
		nodes, err := agent.Cluster().CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		require.NoError(t, err, "listing nodes on agent %d", i+1)
		require.Equal(t, 1, len(nodes.Items), "agent %d: expected exactly one node", i+1)
		targets[i] = agentTargets{
			clusterName: agent.ClusterName(),
			nodeName:    nodes.Items[0].GetName(),
		}
	}

	// getAgentAvailableResources returns the current available
	// resources of one of the fixture agents, keyed by its real
	// node name.  Shared by the test body and the capacity-wait
	// helpers.
	getAgentAvailableResources := func(t *testing.T, ctx context.Context, agentIdx int) corev1.ResourceList {
		t.Helper()
		cluster, err := novaCPClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, targets[agentIdx].clusterName, metav1.GetOptions{})
		require.NoError(t, err)

		rs, ok := cluster.Status.AvailableResources[targets[agentIdx].nodeName]
		require.True(t, ok)
		require.Equal(t, 4, len(rs)) // cpu, memory, nvidia.com/gpu, amd.com/gpu

		return rs
	}

	// the pool reuses clusters across leases: a raycluster left
	// over from a previous lease would consume capacity and skew
	// the worker-count math, and a namespace stuck in Terminating
	// would break the namespace Creates below
	leftoverNamespaces := []string{"namespace1", "namespace2", "namespace3"}
	t.Log("removing leftover namespaces from previous leases...")
	for _, ns := range leftoverNamespaces {
		deleteNamespaceByName(t, novaRuntimeClient, ns)
		for _, agent := range agents {
			deleteNamespaceByName(t, agent.Runtime(), ns)
		}
	}

	t.Log("Create kuberay operator spread/duplicate schedule policy")
	krpolicy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/krpolicy.yaml", krpolicy)
	require.NoError(t, novaRuntimeClient.Create(ctx, krpolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = novaRuntimeClient.Delete(cleanCtx, krpolicy)
	})

	t.Log("Create kuberay operator CRDs spread/duplicate schedule policy")
	crdpolicy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/crdpolicy.yaml", crdpolicy)
	require.NoError(t, novaRuntimeClient.Create(ctx, crdpolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = novaRuntimeClient.Delete(cleanCtx, crdpolicy)
	})

	// Install kuberay operator and its CRDs; label CRDs labeled so crdpolicy will place them.
	koHelmInstallCmd := fmt.Sprintf("helm install kuberay-operator testdata/skyray/kuberay-operator-1.5.1.tgz --kubeconfig %s", f.NovaKubeconfig())
	t.Logf("Helm install kuberay operator and its CRDs: %s", koHelmInstallCmd)
	runBashCmd(t, koHelmInstallCmd)
	kubeconfigEnvVar := fmt.Sprintf("KUBECONFIG=%s", f.NovaKubeconfig())
	// cleanup in reverse of execution order: rayclusters are
	// uninstalled first (sweeping their resources), then the
	// kuberay operator, then the ray CRDs, then the namespaces
	// holding the raycluster resources
	t.Cleanup(func() {
		for _, ns := range leftoverNamespaces {
			deleteNamespaceByName(t, novaRuntimeClient, ns)
		}
	})
	t.Cleanup(func() {
		kubectlDeleteObj(t, kubeconfigEnvVar, "crd/rayclusters.ray.io")
		kubectlDeleteObj(t, kubeconfigEnvVar, "crd/rayjobs.ray.io")
		kubectlDeleteObj(t, kubeconfigEnvVar, "crd/rayservices.ray.io")
	})
	t.Cleanup(func() {
		runBashCmd(t, fmt.Sprintf("helm uninstall kuberay-operator --kubeconfig %s", f.NovaKubeconfig()))
	})
	t.Cleanup(func() {
		for _, ns := range leftoverNamespaces {
			// the test body already uninstalled the rayclusters;
			// ignore a missing release so cleanup tolerates both a
			// completed body and a mid-test failure
			uninstallRayclusterIfExists(t, ns, f.NovaKubeconfig())
		}
	})
	kubectlLabel(t, kubeconfigEnvVar, "crd/rayclusters.ray.io", "default", "app.kubernetes.io/component=kuberay-operator")
	kubectlLabel(t, kubeconfigEnvVar, "crd/rayjobs.ray.io", "default", "app.kubernetes.io/component=kuberay-operator")
	kubectlLabel(t, kubeconfigEnvVar, "crd/rayservices.ray.io", "default", "app.kubernetes.io/component=kuberay-operator")
	assert.NoError(t, waitForDeploymentRunning(ctx, t, cp.NovaClient(), "default", "kuberay-operator", 2, spreadTimeout))

	t.Log("Create namespace spread/duplicate schedule policy")
	nspolicy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/nspolicy.yaml", nspolicy)
	require.NoError(t, novaRuntimeClient.Create(ctx, nspolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = novaRuntimeClient.Delete(cleanCtx, nspolicy)
	})

	t.Log("Create namespace1")
	namespaceName1 := "namespace1"
	namespace1 := &corev1.Namespace{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/namespace.yaml", namespace1)
	namespace1.SetName(namespaceName1)
	require.NoError(t, novaRuntimeClient.Create(ctx, namespace1))

	t.Log("Create namespace2")
	namespaceName2 := "namespace2"
	namespace2 := &corev1.Namespace{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/namespace.yaml", namespace2)
	namespace2.SetName(namespaceName2)
	require.NoError(t, novaRuntimeClient.Create(ctx, namespace2))

	t.Log("Create namespace3")
	namespaceName3 := "namespace3"
	namespace3 := &corev1.Namespace{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/namespace.yaml", namespace3)
	namespace3.SetName(namespaceName3)
	require.NoError(t, novaRuntimeClient.Create(ctx, namespace3))

	t.Log("Create raycluster sufficient capacity schedule policy")
	rayclustercappolicy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/skyray/rayclustercapacitypolicy.yaml", rayclustercappolicy)
	require.NoError(t, novaRuntimeClient.Create(ctx, rayclustercappolicy))
	waitForPolicyGrouping(ctx, t, novaRuntimeClient, rayclustercappolicy.GetName())
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = novaRuntimeClient.Delete(cleanCtx, rayclustercappolicy)
	})

	// Wait for Nova to update available resources (freed from previous tests) to reflect that basic raycluster should fit on both workload clusters
	headResourceList := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("2G"),
		elotlk8s.NvidiaGPULabel: resource.MustParse("0"), elotlk8s.AmdGPULabel: resource.MustParse("0")}
	workerResourceList := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1G"),
		elotlk8s.NvidiaGPULabel: resource.MustParse("0"), elotlk8s.AmdGPULabel: resource.MustParse("0")}
	basicRayClusterResourceList := quota.Add(headResourceList, workerResourceList)
	assert.NoError(t, waitForNotFitOnWorkloadClusters(ctx, t, 0, basicRayClusterResourceList, resourcesUpdateTimeout, getAgentAvailableResources))

	t.Log("Get workload cluster available resources and determine worker count needed to only allow 1 raycluster to fit")
	workloadClusterAvailableResources := getAgentAvailableResources(t, ctx, 0)
	t.Logf("workloadClusterAvailableResources = %+v\n", workloadClusterAvailableResources)
	remainingResources := quota.Subtract(workloadClusterAvailableResources, basicRayClusterResourceList)
	numWorkers := 1
	for {
		// Add workers until the basic raycluster will not fit
		resourcesAfterBasicRayClusterPlacement := quota.Subtract(remainingResources, basicRayClusterResourceList)
		if len(quota.IsNegative(resourcesAfterBasicRayClusterPlacement)) > 0 {
			break
		}
		remainingResources = quota.Subtract(remainingResources, workerResourceList)
		numWorkers += 1
	}

	// Install raycluster in namespace1 namespace on workload cluster, assume that either has sufficient capacity,
	// with raycluster workers set so that another raycluster instance won't fit on the same workload cluster.
	installRaycluster(t, namespaceName1, numWorkers, f.NovaKubeconfig())
	assert.NoError(t, waitForRayClusterReady(ctx, t, novaRuntimeClient, namespaceName1, "raycluster-kuberay", clusterReadyTimeout))

	// Wait for Nova to update available resources to reflect that raycluster will not fit on 1 target workload cluster
	assert.NoError(t, waitForNotFitOnWorkloadClusters(ctx, t, 1, basicRayClusterResourceList, resourcesUpdateTimeout, getAgentAvailableResources))

	// Install raycluster in namespace2 namespace on remaining workload cluster which should have sufficient available capacity,
	// with raycluster workers set so that another raycluster instance won't fit on the same workload cluster.
	installRaycluster(t, namespaceName2, numWorkers, f.NovaKubeconfig())
	assert.NoError(t, waitForRayClusterReady(ctx, t, novaRuntimeClient, namespaceName2, "raycluster-kuberay", clusterReadyTimeout))

	// Wait for Nova to update available resources to reflect that raycluster will not fit on 2 target workload clusters
	assert.NoError(t, waitForNotFitOnWorkloadClusters(ctx, t, 2, basicRayClusterResourceList, resourcesUpdateTimeout, getAgentAvailableResources))

	// Try to install raycluster in namespace3 namespace; no workload cluster should have sufficient available capacity
	installRaycluster(t, namespaceName3, numWorkers, f.NovaKubeconfig())
	assert.NoError(t, waitForRayClusterNotSchedulable(ctx, t, novaRuntimeClient, namespaceName3, "raycluster-kuberay", clusterReadyTimeout))

	// Delete a namespace1/raycluster, which should allow namespace3/raycluster to be placed
	uninstallRaycluster(t, namespaceName1, f.NovaKubeconfig())

	// Wait for Nova to update available resources to reflect that raycluster will not fit on 1 target workload cluster
	assert.NoError(t, waitForNotFitOnWorkloadClusters(ctx, t, 1, basicRayClusterResourceList, resourcesUpdateTimeout, getAgentAvailableResources))

	// Observe that Nova now placed namespace3/raycluster
	assert.NoError(t, waitForRayClusterReady(ctx, t, novaRuntimeClient, namespaceName3, "raycluster-kuberay", clusterReadyTimeout))
}

// getAgentAvailableResourcesFunc is the signature shared by the
// capacity-wait helpers: it returns the current available resources
// of one of the fixture agents, keyed by its real node name.
type getAgentAvailableResourcesFunc func(t *testing.T, ctx context.Context, agentIdx int) corev1.ResourceList

// waitForNotFitOnWorkloadClusters waits until basic raycluster
// resources do not fit on the requested number of fixture agents.
func waitForNotFitOnWorkloadClusters(ctx context.Context, t *testing.T, numWorkloadClusters int, numResources corev1.ResourceList, timeout time.Duration, getAvail getAgentAvailableResourcesFunc) error {
	t.Logf("waiting for %d workload clusters to have numResources %v not fit for %s", numWorkloadClusters, numResources, timeout)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			numDoesNotFit := 0
			for agentIdx := 0; agentIdx < numWorkloadClusters; agentIdx++ {
				clusterAvailable := getAvail(t, ctx, agentIdx)
				clusterLeft := quota.Subtract(clusterAvailable, numResources)
				if len(quota.IsNegative(clusterLeft)) > 0 {
					numDoesNotFit += 1
				}
			}
			return numDoesNotFit == numWorkloadClusters, nil
		})
}

// waitForRayClusterState waits for the raycluster in the given
// namespace to satisfy the typed condition check.
func waitForRayClusterState(ctx context.Context, t *testing.T, c client.Client, namespace, rayClusterName string, timeout time.Duration, isSatisfied func(*rayv1.RayCluster) (bool, error)) error {
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			rayCluster := &rayv1.RayCluster{}
			err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: rayClusterName}, rayCluster)
			if err != nil {
				if apierrors.IsNotFound(err) {
					return false, nil
				}
				return false, err
			}
			return isSatisfied(rayCluster)
		})
}

func waitForRayClusterReady(ctx context.Context, t *testing.T, c client.Client, namespace, rayClusterName string, timeout time.Duration) error {
	t.Logf("waiting for %s/%s reaching ready for %s", namespace, rayClusterName, timeout)
	return waitForRayClusterState(ctx, t, c, namespace, rayClusterName, timeout,
		func(rayCluster *rayv1.RayCluster) (bool, error) {
			state := getRayClusterState(rayCluster)
			switch state {
			case "ready":
				t.Logf("RayCluster %s/%s available", namespace, rayClusterName)
				return true, nil
			case "failed":
				return false, fmt.Errorf("RayCluster %s/%s entered Failed state", namespace, rayClusterName)
			}
			return false, nil
		})
}

func waitForRayClusterNotSchedulable(ctx context.Context, t *testing.T, c client.Client, namespace, rayClusterName string, timeout time.Duration) error {
	t.Logf("waiting for %s/%s to be unschedulable for %s", namespace, rayClusterName, timeout)
	startTime := time.Now()
	minWaitTime := 30 * time.Second // Wait at least 30s to confirm it's stuck
	return waitForRayClusterState(ctx, t, c, namespace, rayClusterName, timeout,
		func(rayCluster *rayv1.RayCluster) (bool, error) {
			state := getRayClusterState(rayCluster)
			if state == "failed" || state == "unknown" {
				t.Logf("RayCluster %s/%s is in failed state: %s", namespace, rayClusterName, state)
				return true, nil
			}
			// Only consider pending/empty state as unschedulable after minimum wait
			if time.Since(startTime) > minWaitTime {
				if state == "" || state == "pending" {
					t.Logf("RayCluster %s/%s stuck in state: %s for >%s", namespace, rayClusterName, state, minWaitTime)
					return true, nil
				}
			}
			t.Logf("RayCluster %s/%s current state: %s", namespace, rayClusterName, state)
			return false, nil
		})
}

// getRayClusterState extracts the state from RayCluster conditions
// This replaces the deprecated State field
func getRayClusterState(rayCluster *rayv1.RayCluster) string {
	hasUnknown := false

	for _, condition := range rayCluster.Status.Conditions {
		switch condition.Type {
		case "RayClusterProvisioned":
			if condition.Status == metav1.ConditionTrue {
				return "ready"
			}
		case "RayClusterReplicaFailure":
			if condition.Status == metav1.ConditionTrue {
				return "failed"
			}
		case "HeadPodReady":
			// HeadPodReady being true is a good sign, but we need RayClusterProvisioned for full readiness
			if condition.Status == metav1.ConditionFalse {
				// If head pod is not ready, we're not ready
				return ""
			}
		}

		if condition.Status == metav1.ConditionUnknown {
			hasUnknown = true
		}
	}

	if hasUnknown {
		return "unknown"
	}

	// Return "pending" instead of empty string for better logging
	return "pending"
}

func runBashCmd(t *testing.T, bashCmd string) {
	t.Helper()
	cmd := exec.Command("/bin/bash", "-c", bashCmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("error running command (%s) out=%v, err=%v\n", bashCmd, string(out), err)
		require.NoError(t, err)
	}
}

func installRaycluster(t *testing.T, namespace string, numWorkers int, novaKubeconfig string) {
	rcHelmInstallCmd := fmt.Sprintf("helm install raycluster testdata/skyray/ray-cluster-1.5.1.tgz --namespace %s --kubeconfig %s", namespace, novaKubeconfig)
	// Fix rayStartParams validation issue - properly format params to avoid --0= error
	rcHelmInstallCmd += " --set head.rayStartParams.num-cpus=1 --set worker.rayStartParams.num-cpus=1"
	if numWorkers > 1 {
		rcHelmInstallCmd += fmt.Sprintf(" --set worker.replicas=%d", numWorkers)
		if numWorkers > 3 {
			rcHelmInstallCmd += fmt.Sprintf(" --set worker.maxReplicas=%d", numWorkers)
		}
	}
	t.Logf("Helm install raycluster: %s", rcHelmInstallCmd)
	runBashCmd(t, rcHelmInstallCmd)
}

func uninstallRaycluster(t *testing.T, namespace string, novaKubeconfig string) {
	t.Helper()
	rcHelmUninstallCmd := fmt.Sprintf("helm uninstall raycluster --namespace %s --kubeconfig %s", namespace, novaKubeconfig)
	t.Logf("Helm uninstall raycluster: %s", rcHelmUninstallCmd)
	runBashCmd(t, rcHelmUninstallCmd)
}

// uninstallRayclusterIfExists uninstalls the raycluster release but
// tolerates a missing release (exit status 1 with "release: not
// found"), which happens when the test body already uninstalled it
// before the cleanup phase runs.
func uninstallRayclusterIfExists(t *testing.T, namespace string, novaKubeconfig string) {
	t.Helper()
	cmd := exec.Command("/bin/bash", "-c", fmt.Sprintf(
		"helm uninstall raycluster --namespace %s --kubeconfig %s", namespace, novaKubeconfig))
	out, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(out), "release: not found") {
		t.Logf("helm uninstall raycluster --namespace %s failed: %v\n%s",
			namespace, err, out)
	}
}

// dumpSkyRayDiagnostics logs the state of the clusters when TestSkyRay fails,
// to show whether Ray's pods could not be scheduled or were slow to start: the
// RayClusters on the Nova control plane, and on each workload cluster the pods
// (with their node), recent events and the nodes' allocated resources.
func dumpSkyRayDiagnostics(t *testing.T, f *KindFixture) {
	t.Helper()
	run := func(kubeconfig, what string, args ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "kubectl", args...)
		cmd.Env = f.envWithKubeconfig(kubeconfig)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("diagnostics: %s (%s) failed: %v\n%s", what, filepath.Base(kubeconfig), err, out)
			return
		}
		t.Logf("diagnostics: %s (%s):\n%s", what, filepath.Base(kubeconfig), out)
	}
	run(f.NovaKubeconfig(), "RayClusters on the Nova control plane", "get", "rayclusters", "-A", "-o", "wide")
	for _, kc := range f.WorkloadKubeconfigs() {
		run(kc, "pods", "get", "pods", "-A", "-o", "wide")
		run(kc, "events", "get", "events", "-A", "--sort-by=.lastTimestamp")
		run(kc, "nodes", "describe", "nodes")
	}
}
