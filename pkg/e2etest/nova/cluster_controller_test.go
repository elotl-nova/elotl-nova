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
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	"github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Shared between the nova-jit-helper process and the patched nova-scheduler
// deployment.
const jitHelperToken = "nova-jit-helper-e2e-token"

// jitHelperAddrs returns the address the nova-scheduler uses to reach the
// nova-jit-helper (KIND_HOST_ADDRESS) and the address the helper listens on.
// On linux the helper binds to the docker bridge address so containers in the
// kind control plane cluster can reach it. On macOS the docker bridge lives
// inside the Docker Desktop VM, so 172.17.0.1 is neither bindable on the host
// nor routed to it; Docker Desktop instead forwards host.docker.internal to
// the host's loopback.
func jitHelperAddrs() (kindHostAddress, listenAddr string) {
	if runtime.GOOS == "darwin" {
		return "host.docker.internal", "127.0.0.1:10000"
	}
	return "172.17.0.1", "172.17.0.1:10000"
}

func TestDisconnectingAndStandbyCluster(t *testing.T) {
	skipJit(t)

	t.Log("ensuring that clusters are ready for E2E tests...")
	clients := getKubeClients(t)
	ctx, cancel := defaultContext()
	defer cancel()

	patchSchedulerForJIT(t, ctx, clients.hostClient, "")

	// scale workload agent replicas to 0
	t.Log("scaling down nova-agent...")
	ShutDownAgent(t, clients.workload1ClusterClient)

	var waitTimeout = 160 * time.Second
	t.Logf(
		"waiting %s for cluster 1 to be not ready and cluster 2 to enter standby...",
		waitTimeout,
	)
	err := e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (bool, error) {
			cluster1, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-1", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster2, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-2", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster1NotReady := nova.IsClusterMarkedAsNotReady(cluster1)
			cluster2Standby := nova.IsClusterStandby(cluster2)
			t.Logf("cluster1NotReady=%v, cluster2Standby=%v", cluster1NotReady, cluster2Standby)
			return cluster1NotReady && cluster2Standby, nil
		})
	require.NoError(t, err)

	// scale back agent replicas to 1 on cluster 1
	t.Log("scaling nova-agent back to 1 replica")
	RestartAgent(t, clients.workload1ClusterClient)

	// ensure that cluster 1 initial state was recovered
	ensureWorkloadClusterIsReady(ctx, t, clients.novaControlPlaneClusterCRDClient, "kind-workload-1")

	// request placement on standby cluster 2
	t.Log("requesting placement on a cluster 2 in standby...")
	job2 := &batchv1.Job{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/pi_job2.yaml", job2)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, job2))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, job2)); err != nil {
			t.Errorf("cleanup: delete job2: %v", err)
		}
	})

	// wait up to 30 seconds for cluster 2 to exit standby
	t.Log("waiting 30 secs for cluster 2 to exit standby...")
	err = e2etest.PollUntilTimeout(
		ctx, time.Second*5, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			cluster2, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-2", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			return !nova.IsClusterStandby(cluster2), nil
		})
	require.NoError(t, err)

	// cleanup job placed on cluster 2 to force standby exit
	t.Log("deleting job placed on cluster 2 to trigger exit standby...")
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, job2))
	jobGVK := schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"}
	require.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, job2.GetNamespace(), job2.GetName(), jobGVK, 60*time.Second))
}

func TestDeleteStandbyCluster(t *testing.T) {
	skipJit(t)

	t.Log("ensuring that clusters are ready for E2E tests...")
	clients := getKubeClients(t)
	ctx, cancel := defaultContext()
	defer cancel()

	kindHostAddress, jitHelperListenAddr := jitHelperAddrs()
	patchSchedulerForJIT(
		t,
		ctx,
		clients.hostClient,
		" --delete-standby-cluster=true",
		corev1.EnvVar{Name: "KIND_HOST_ADDRESS", Value: kindHostAddress},
		corev1.EnvVar{Name: "HOST_EXECUTE_AUTH_TOKEN", Value: jitHelperToken},
	)

	// start host service to handle executing nova-scheduler KIND cluster delete/create operations
	hostServiceCmd := fmt.Sprintf(
		"HOST_EXECUTE_AUTH_TOKEN=%s HOST_EXECUTE_LISTEN_ADDR=%s go run %s/cmd/host-execute/main.go",
		jitHelperToken, jitHelperListenAddr, os.Getenv("REPO_ROOT"),
	)
	t.Logf("starting hostService: %s...", hostServiceCmd)
	hostService := exec.Command("/bin/bash", "-c", hostServiceCmd)
	hostService.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, hostService.Start())

	var waitTimeout = 300 * time.Second
	t.Logf(
		"waiting %s for cluster 1 and cluster 2 to enter standby and become not ready...",
		waitTimeout,
	)
	err := e2etest.PollUntilTimeout(
		ctx,
		time.Second*5,
		waitTimeout,
		true,
		func(ctx context.Context) (bool, error) {
			cluster1, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-1", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster2, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-2", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster1Standby := nova.IsClusterStandby(cluster1)
			cluster2Standby := nova.IsClusterStandby(cluster2)
			cluster1NotReady := nova.IsClusterMarkedAsNotReady(cluster1)
			cluster2NotReady := nova.IsClusterMarkedAsNotReady(cluster2)
			t.Logf("entering cluster1Standby=%v, cluster2Standby=%v, cluster1NotReady=%v, cluster2NotReady=%v", cluster1Standby, cluster2Standby, cluster1NotReady, cluster2NotReady)
			return cluster1Standby && cluster2Standby && cluster1NotReady && cluster2NotReady, nil
		})
	require.NoError(t, err)

	// validate that kind cp cluster is running and workload clusters were removed
	t.Log("validating that kind cp cluster is running and workload clusters were removed...")
	clusterCheckCmd := "kind get clusters | grep ^cp$"
	cmd := exec.Command("/bin/bash", "-c", clusterCheckCmd)
	output, _ := cmd.CombinedOutput()
	require.Equal(t, string(output), "cp\n")
	clusterCheckCmd = "kind get clusters | grep ^workload-1$"
	cmd = exec.Command("/bin/bash", "-c", clusterCheckCmd)
	output, _ = cmd.CombinedOutput()
	require.NotEqual(t, string(output), "workload-1\n")
	clusterCheckCmd = "kind get clusters | grep ^workload-2$"
	cmd = exec.Command("/bin/bash", "-c", clusterCheckCmd)
	output, _ = cmd.CombinedOutput()
	require.NotEqual(t, string(output), "workload-2\n")

	// request placement on standby cluster 1
	t.Log("requesting placement on a cluster 1 in standby...")
	job1 := &batchv1.Job{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/pi_job.yaml", job1)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, job1))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, job1)); err != nil {
			t.Errorf("cleanup: delete job1: %v", err)
		}
	})

	// request placement on standby cluster 2
	t.Log("requesting placement on a cluster 2 in standby...")
	job2 := &batchv1.Job{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/pi_job2.yaml", job2)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, job2))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, job2)); err != nil {
			t.Errorf("cleanup: delete job2: %v", err)
		}
	})

	// wait up to 300 seconds for cluster 1 and cluster 2 to exit standby and become ready
	t.Log("waiting 300 secs for cluster 1 and cluster 2 to exit standby and become ready...")
	err = e2etest.PollUntilTimeout(
		ctx, time.Second*5, 300*time.Second, true, func(ctx context.Context) (bool, error) {
			cluster1, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-1", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster2, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-2", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster1Standby := nova.IsClusterStandby(cluster1)
			cluster2Standby := nova.IsClusterStandby(cluster2)
			cluster1NotReady := nova.IsClusterMarkedAsNotReady(cluster1)
			cluster2NotReady := nova.IsClusterMarkedAsNotReady(cluster2)
			t.Logf("exiting cluster1Standby=%v, cluster2Standby=%v, cluster1NotReady=%v, cluster2NotReady=%v", cluster1Standby, cluster2Standby, cluster1NotReady, cluster2NotReady)
			return !cluster1Standby && !cluster2Standby && !cluster1NotReady && !cluster2NotReady, nil
		})
	require.NoError(t, err)

	// stop the hostService
	t.Log("stopping the hostService...")
	pgid, err := syscall.Getpgid(hostService.Process.Pid)
	if err == nil {
		require.NoError(t, syscall.Kill(-pgid, 15))
	}
}

func TestCreateCluster(t *testing.T) {
	skipJit(t)

	t.Log("ensuring that clusters are ready for E2E tests...")
	clients := getKubeClients(t)
	ctx, cancel := defaultContext()
	defer cancel()

	kindHostAddress, jitHelperListenAddr := jitHelperAddrs()
	patchSchedulerForJIT(
		t,
		ctx,
		clients.hostClient,
		" --delete-standby-cluster=true --create-clusters=true",
		corev1.EnvVar{Name: "KIND_HOST_ADDRESS", Value: kindHostAddress},
		corev1.EnvVar{Name: "HOST_EXECUTE_AUTH_TOKEN", Value: jitHelperToken},
	)

	// start host service to handle executing nova-scheduler KIND cluster delete/create operations
	hostServiceCmd := fmt.Sprintf(
		"HOST_EXECUTE_AUTH_TOKEN=%s HOST_EXECUTE_LISTEN_ADDR=%s go run %s/cmd/host-execute/main.go",
		jitHelperToken, jitHelperListenAddr, os.Getenv("REPO_ROOT"),
	)
	t.Logf("starting hostService: %s...", hostServiceCmd)
	hostService := exec.Command("/bin/bash", "-c", hostServiceCmd)
	hostService.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, hostService.Start())

	// deploy policy targeting non-existing cluster kind-workload-3 that needs to be created
	policy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_policy_create.yaml", policy)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, clients.novaRuntimeClient, policy.GetName())
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
			t.Errorf("cleanup: delete policy: %v", err)
		}
	})

	// place pod that complies with policy targeting non-existing cluster kind-workload-3 that needs to be created
	t.Log("requesting placement using policy targeting non-existing cluster kind-workload-3 that needs to be created...")
	pod := &corev1.Pod{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/pod_with_cluster_labels.yaml", pod)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, pod))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, pod)); err != nil {
			t.Errorf("cleanup: delete pod: %v", err)
		}
	})

	var waitTimeout = 120 * time.Second
	t.Logf(
		"waiting %s for cluster 3 to be created and become ready...",
		waitTimeout,
	)
	err := e2etest.PollUntilTimeout(
		ctx,
		time.Second*5,
		waitTimeout,
		true,
		func(ctx context.Context) (bool, error) {
			clusterCheckCmd := "kind get clusters | grep ^workload-3$"
			cmd := exec.Command("/bin/bash", "-c", clusterCheckCmd)
			output, _ := cmd.CombinedOutput()
			if string(output) != "workload-3\n" {
				return false, nil
			}
			cluster3, getErr := clients.novaControlPlaneClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, "kind-workload-3", metav1.GetOptions{})
			if getErr != nil {
				return false, getErr
			}
			cluster3Ready := !nova.IsClusterMarkedAsNotReady(cluster3)
			return cluster3Ready, nil
		})
	require.NoError(t, err)

	// stop the hostService
	t.Log("stopping the hostService...")
	pgid, err := syscall.Getpgid(hostService.Process.Pid)
	if err == nil {
		require.NoError(t, syscall.Kill(-pgid, 15))
	}
}

func IsAvailMemBelowThreshold(t *testing.T, novaCPClusterCRDClient *versioned.Clientset, clusterName, clusterNodeName string, threshold resource.Quantity) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		cluster, err := novaCPClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		rs, ok := cluster.Status.AvailableResources[clusterNodeName]
		require.True(t, ok)
		require.Equal(t, 4, len(rs)) // cpu, memory, nvidia.com/gpu, amd.com/gpu

		rsMem := rs[corev1.ResourceMemory]
		if rsMem.Cmp(threshold) == -1 { // there's less than threshold of Memory available
			return true, nil
		}
		return false, nil
	}
}

func IsAvailMemAboveThreshold(t *testing.T, novaCPClusterCRDClient *versioned.Clientset, clusterName, clusterNodeName string, threshold resource.Quantity) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		cluster, err := novaCPClusterCRDClient.ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		rs, ok := cluster.Status.AvailableResources[clusterNodeName]
		require.True(t, ok)
		require.Equal(t, 4, len(rs)) // cpu, memory, nvidia.com/gpu, amd.com/gpu

		rsMem := rs[corev1.ResourceMemory]
		if rsMem.Cmp(threshold) >= 0 { // there's at least threshold of Memory available
			return true, nil
		}
		return false, nil
	}
}

func TestTTLSecondsAfterFinished(t *testing.T) {
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	ctx, cancel := defaultContext()
	defer cancel()

	// request job placement
	t.Log("placing job with ttl on agent cluster...")
	job1 := &batchv1.Job{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/pi_job_ttl.yaml", job1)
	// The testdata targets kind-workload-1 from the old fixed
	// three-cluster topology; retarget it to the leased agent.
	annotations := job1.GetAnnotations()
	annotations[nova.ClusterAnnotationKey] = agent.ClusterName()
	job1.SetAnnotations(annotations)

	// On failure mid-test, remove the job from the Nova API and the
	// workload cluster before the fixture uninstalls the agents, so
	// the released pool cluster is left clean.
	t.Cleanup(deleteObject(cp.RuntimeClient(), job1))
	t.Cleanup(deleteObject(agent.Runtime(), job1))
	require.NoError(t, cp.RuntimeClient().Create(ctx, job1))

	// wait for job completion in workload cluster and nova control plane
	t.Log("waiting for job with ttl on agent cluster to complete...")
	require.NoError(t, waitForJobCompletion(ctx, t, agent.Cluster(), job1.GetNamespace(), job1.GetName(), 1, 60*time.Second))
	require.NoError(t, waitForJobCompletion(ctx, t, cp.NovaClient(), job1.GetNamespace(), job1.GetName(), 1, 75*time.Second))

	// wait for job pod to be automatically deleted after ttl expires
	t.Log("waiting for job with ttl on agent cluster to be deleted...")
	jobGVK := schema.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"}
	require.NoError(t, waitForObjectDeletion(ctx, t, agent.Runtime(), job1.GetNamespace(), job1.GetName(), jobGVK, 60*time.Second))
	require.NoError(t, waitForObjectDeletion(ctx, t, cp.RuntimeClient(), job1.GetNamespace(), job1.GetName(), jobGVK, 75*time.Second))
}

// nolint:cyclop
func TestAgentReportingResourcesAndTaints(t *testing.T) {
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	clusterName := agent.ClusterName()

	// ensure that cluster available resources are reported
	t.Run("nova-agent reports cluster resources", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		cluster, err := cp.ClusterCRDClient().ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
		require.NoError(t, err)
		for _, rs := range cluster.Status.AvailableResources {
			require.Equal(t, 4, len(rs)) // cpu, memory, nvidia.com/gpu, amd.com/gpu
			rsCpu := rs[corev1.ResourceCPU]
			require.Equal(t, 1, rsCpu.Cmp(resource.MustParse("100m"))) // there's more than 1000m of CPU available
			rsMem := rs[corev1.ResourceMemory]
			require.Equal(t, 1, rsMem.Cmp(resource.MustParse("500Mi"))) // there's more than 500M of Memory available
			rsGpuNvidia := rs[elotlk8s.NvidiaGPULabel]
			require.Equal(t, int64(0), rsGpuNvidia.Value())
			rsGpuAmd := rs[elotlk8s.AmdGPULabel]
			require.Equal(t, int64(0), rsGpuAmd.Value())
		}
	})

	t.Run("nova-agent reports cluster's node taints", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		// taint nodes and see if the taints are added to cluster.status.NodeTaints
		t.Logf("tainting all nodes of cluster %s with taint key=value-1 effect:PreferNoSchedule", clusterName)
		nodesResponse, err := agent.Cluster().CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		nodes := nodesResponse.Items
		require.Greater(t, len(nodes), 0)

		// un-taint on failure too, so the leased pool cluster isn't
		// handed back to the pool with leftover taints
		t.Cleanup(func() {
			for _, node := range nodes {
				require.NoError(t, unTaintNode(t, agent.Cluster(), node.Name))
			}
		})

		for _, node := range nodes {
			require.NoError(t, taintNode(t, agent.Cluster(), node.Name))
		}

		// wait a bit until agent will populate taint to the Cluster.status
		err = e2etest.PollUntilTimeout(
			ctx, time.Second, time.Second*30, false, func(ctx context.Context) (done bool, err error) {
				c, err := cp.ClusterCRDClient().ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				for _, node := range nodes {
					taints, ok := c.Status.NodeTaints[node.Name]
					if !ok {
						return false, nil
					}
					require.Len(t, taints, 1)
					taint := taints[0]
					require.Equal(t, "key", taint.Key)
					require.Equal(t, "value-1", taint.Value)
					require.Equal(t, corev1.TaintEffectPreferNoSchedule, taint.Effect)
					t.Logf("%v taint successfully added by agent to cluster.status.NodeTaints", node.Name)
				}
				return true, nil
			})
		require.NoError(t, err)

		// remove taint
		for _, node := range nodes {
			require.NoError(t, unTaintNode(t, agent.Cluster(), node.Name), "cannot un-taint node %s", node.Name)
		}

		// wait until agent will remove taint in Cluster.status
		err = e2etest.PollUntilTimeout(
			ctx, time.Second, time.Second*30, false, func(ctx context.Context) (done bool, err error) {
				c, err := cp.ClusterCRDClient().ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				for _, node := range nodes {
					_, ok := c.Status.NodeTaints[node.Name]
					if ok {
						return false, nil
					}
					t.Logf("%v taint successfully removed by agent from cluster.status.NodeTaints", node.Name)
				}
				return true, nil
			})
		require.NoError(t, err, "cannot remove a taint from %s nodes", clusterName)
	})

	t.Run("nova-agent reports cluster's node labels", func(t *testing.T) {
		ctx, cancel := defaultContext()
		defer cancel()
		// label nodes and see if the labels are added to cluster.status.NodeLabels
		t.Logf("labeling all nodes of cluster %s with label key=value-1", clusterName)
		nodesResponse, err := agent.Cluster().CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		nodes := nodesResponse.Items
		require.Greater(t, len(nodes), 0)

		// un-label on failure too, so the leased pool cluster isn't
		// handed back to the pool with leftover labels
		t.Cleanup(func() {
			for _, node := range nodes {
				require.NoError(t, unLabelNode(t, agent.Cluster(), node.Name))
			}
		})

		for _, node := range nodes {
			require.NoError(t, labelNode(t, agent.Cluster(), node.Name))
		}

		// wait a bit until agent will populate label to the Cluster.status
		err = e2etest.PollUntilTimeout(
			ctx, time.Second, time.Second*30, false, func(ctx context.Context) (done bool, err error) {
				c, err := cp.ClusterCRDClient().ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				for _, node := range nodes {
					nodeLabels, ok := c.Status.NodeLabels[node.Name]
					if !ok {
						return false, nil
					}
					nodeValue, ok := nodeLabels["key"]
					if !ok {
						return false, nil
					}
					require.Equal(t, nodeValue, "value-1")
					t.Logf("%v label successfully added by agent to cluster.status.NodeLabels", node.Name)
				}
				return true, nil
			})
		require.NoError(t, err)

		// remove label
		for _, node := range nodes {
			require.NoError(t, unLabelNode(t, agent.Cluster(), node.Name), "cannot un-label node %s", node.Name)
		}

		// wait until agent will remove label in Cluster.status
		err = e2etest.PollUntilTimeout(
			ctx, time.Second, time.Second*30, false, func(ctx context.Context) (done bool, err error) {
				c, err := cp.ClusterCRDClient().ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				for _, node := range nodes {
					nodeLabels, ok := c.Status.NodeLabels[node.Name]
					if ok {
						_, nodeOk := nodeLabels["key"]
						if nodeOk {
							return false, nil
						}
					}
					t.Logf("%v label successfully removed by agent from cluster.status.NodeLabels", node.Name)
				}
				return true, nil
			})
		require.NoError(t, err, "cannot remove a label from %s nodes", clusterName)
	})
}
