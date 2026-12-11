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
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/log"

	batchv1 "k8s.io/api/batch/v1"

	"github.com/stretchr/testify/require"

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	appsv1 "k8s.io/api/apps/v1"

	corev1 "k8s.io/api/core/v1"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"

	"github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// schemeOnce guards scheme registration. controller-runtime's client.New
// falls back to the global scheme.Scheme singleton when no Scheme is
// provided, so concurrent test goroutines that each call Install/AddToScheme
// race on the shared gvkToType map. Initializing once keeps the singleton
// consistent for every test in the binary.
var schemeOnce sync.Once

const (
	waitTimeout = 6 * time.Minute

	// cleanupTimeout is the deadline given to t.Cleanup delete calls.
	// A single Delete API call should complete well within this window even on a loaded cluster.
	cleanupTimeout = 60 * time.Second

	// jobRescheduleRetryInterval is how often waitForJobToLeaveCluster checks
	// on the Job and repeats the reschedule trigger.
	jobRescheduleRetryInterval = 15 * time.Second

	// deploymentReadyTimeout is the maximum time to wait for a deployment to become available.
	// The value accounts for cold image pulls on CI runners (if image missing).
	deploymentReadyTimeout = 120 * time.Second

	// deploymentScaleTimeout is the maximum time to wait for a deployment to reach the desired
	// replica count after a scale operation. The image is already cached at this point.
	deploymentScaleTimeout = 25 * time.Second

	// crdEstablishedTimeout is the maximum time to wait for a freshly-created CRD to be
	// established in the control plane before creating Custom Resources against it.
	crdEstablishedTimeout = 15 * time.Second

	// crdSyncTimeout is the maximum time to wait for a spec or status change on a CR to
	// propagate to a workload cluster through the Nova sync loop.
	crdSyncTimeout = 30 * time.Second

	// recoveryRunTimeout is the maximum time to wait for a disaster-recovery RecoveryRun to be
	// created by the controller or to reach the Completed phase after an alert fires.
	// The value accounts for the first run on a freshly-installed control plane, where the
	// scheduler is still starting its controllers and syncing caches.
	recoveryRunTimeout = 60 * time.Second

	// clusterRegistrationTimeout is the maximum time to wait for RBAC objects (ServiceAccount,
	// ClusterRoleBinding) to appear or disappear after a Cluster resource is registered or removed.
	clusterRegistrationTimeout = 15 * time.Second
)

type NovaTestClientSet struct {
	hostClient                       *kubernetes.Clientset
	novaControlPlaneClient           *kubernetes.Clientset
	novaControlPlaneClusterCRDClient *versioned.Clientset
	novaRuntimeClient                client.Client
	workload1ClusterClient           *kubernetes.Clientset
	workload1RuntimeClient           client.Client
	workload2ClusterClient           *kubernetes.Clientset
	workload2RuntimeClient           client.Client
}

// deleteNamespaceByName deletes the named namespace and waits for it
// to disappear.  The pool reuses clusters across leases, and a
// namespace stuck in Terminating (e.g. from a previous run's cleanup)
// would make a later namespace Create fail with AlreadyExists.
//
// If the namespace is still present after the initial wait, the
// kubernetes finalizer is cleared via the finalize subresource: the
// content sweep is already done at that point (all NamespaceDeletion*
// conditions report success), but on a loaded kind node the
// kube-controller-manager can lag minutes behind clearing the
// finalizer, which would otherwise make cleanup non-deterministic.
func deleteNamespaceByName(t *testing.T, c client.Client, name string) {
	t.Helper()
	cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	_ = client.IgnoreNotFound(c.Delete(cleanCtx, ns))
	if namespaceRemoved(t, c, name, cleanCtx, 2*time.Minute) {
		return
	}
	finalizeCtx, finalizeCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer finalizeCancel()
	require.NoError(t, c.Get(finalizeCtx, client.ObjectKey{Name: name}, ns),
		"getting namespace %s for finalization", name)
	ns.Spec.Finalizers = nil
	require.NoError(t, c.SubResource("finalize").Update(finalizeCtx, ns),
		"clearing finalizer on namespace %s", name)
	require.NoError(t, e2etest.PollUntilTimeout(
		finalizeCtx, time.Second, 2*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			err := c.Get(ctx, client.ObjectKey{Name: name}, ns)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return false, nil
		}),
		"%s namespace was not fully removed", name)
}

// namespaceRemoved polls until the named namespace is gone, returning
// true if it disappeared before the timeout.
func namespaceRemoved(t *testing.T, c client.Client, name string, ctx context.Context, timeout time.Duration) bool {
	t.Helper()
	err := e2etest.PollUntilTimeout(
		ctx, time.Second, timeout, true,
		func(ctx context.Context) (bool, error) {
			ns := &corev1.Namespace{}
			err := c.Get(ctx, client.ObjectKey{Name: name}, ns)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return false, nil
		})
	return err == nil
}

func getKubeClients(t *testing.T) *NovaTestClientSet {
	t.Helper()
	ctx, cancel := defaultContext()
	defer cancel()
	log.SetLogger(klog.NewKlogr())
	if !*e2eFlag {
		t.Skip("skipping e2etest because -e2etest flag was not set")
	}
	hostClient, err := elotlk8s.CreateKubeClient(os.Getenv("CP_KUBECONFIG"))
	if err != nil {
		t.Fatalf("cannot setup control-plane kube client: %s", err)
	}

	novaClientSet, err := elotlk8s.CreateKubeClient(os.Getenv("NOVA_KUBECONFIG"))
	if err != nil {
		t.Fatalf("cannot setup nova kube client, please set NOVA_KUBECONFIG env to nova kubeconfig path: %s", err)
	}
	novaRuntimeClient, novaConfig, err := elotlk8s.NewClientAndConfig(os.Getenv("NOVA_KUBECONFIG"))
	if err != nil {
		t.Fatalf("cannot setup nova kube client, please set NOVA_KUBECONFIG env to nova kubeconfig path: %s", err)
	}

	schemeOnce.Do(func() {
		if err := policyv1alpha1.Install(novaRuntimeClient.Scheme()); err != nil {
			t.Fatalf("cannot add policy schedule's scheme to client: %s", err)
		}
		if err := recoveryv1alpha1.Install(novaRuntimeClient.Scheme()); err != nil {
			t.Fatalf("cannot add recovery v1alpha1 scheme to client: %s", err)
		}
		if err := rayv1.AddToScheme(novaRuntimeClient.Scheme()); err != nil {
			t.Fatalf("cannot add rayv1 scheme to client: %s", err)
		}
	})

	clusterClientSet, err := versioned.NewForConfig(novaConfig)
	if err != nil {
		t.Fatalf("cannot setup nova kube client, please set NOVA_KUBECONFIG env to nova kubeconfig path: %s", err)
	}

	workload1Client, err := elotlk8s.CreateKubeClient(os.Getenv("WORKLOAD_KUBECONFIG_1"))
	if err != nil {
		t.Fatalf("cannot setup workload-1 kube client, please set WORKLOAD_KUBECONFIG_1 to workload-1 kubeconfig path: %s", err)
	}
	workload1RuntimeClient, _, err := elotlk8s.NewClientAndConfig(os.Getenv("WORKLOAD_KUBECONFIG_1"))
	if err != nil {
		t.Fatalf("cannot setup workload-1 kube client, please set WORKLOAD_KUBECONFIG_1 to workload-1 kubeconfig path: %s", err)
	}
	workload2Client, err := elotlk8s.CreateKubeClient(os.Getenv("WORKLOAD_KUBECONFIG_2"))
	if err != nil {
		t.Fatalf("cannot setup workload-2 kube client, please set WORKLOAD_KUBECONFIG_2 to workload-2 kubeconfig path: %s", err)
	}
	workload2RuntimeClient, _, err := elotlk8s.NewClientAndConfig(os.Getenv("WORKLOAD_KUBECONFIG_2"))
	if err != nil {
		t.Fatalf("cannot setup workload-2 kube client, please set WORKLOAD_KUBECONFIG_2 to workload-2 kubeconfig path: %s", err)
	}

	clientset := &NovaTestClientSet{
		hostClient:                       hostClient,
		novaControlPlaneClient:           novaClientSet,
		novaControlPlaneClusterCRDClient: clusterClientSet,
		novaRuntimeClient:                novaRuntimeClient,
		workload1ClusterClient:           workload1Client,
		workload1RuntimeClient:           workload1RuntimeClient,
		workload2ClusterClient:           workload2Client,
		workload2RuntimeClient:           workload2RuntimeClient,
	}

	ensureClustersReadyForE2ETest(ctx, t, clientset)
	return clientset
}

func ensureNovaSchedulerIsRunning(ctx context.Context, t *testing.T, client *kubernetes.Clientset) {
	t.Helper()
	err := e2etest.WaitForDeploymentRunning(ctx, t, client, "elotl", "nova-scheduler", 1, 30*time.Second)
	if err != nil {
		t.Fatalf("please deploy nova-scheduler to elotl namespace first, err: %s", err)
	}
	t.Log("nova-scheduler is running")
}

func ensureNovaControlPlaneIsAccessible(ctx context.Context, t *testing.T, client *kubernetes.Clientset) {
	t.Helper()
	_, err := client.CoreV1().Services("default").Get(ctx, "kubernetes", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("nova control plane not accesible: %s", err)
	}
	t.Log("nova control plane is running")
}

func ensureWorkloadClusterIsReady(ctx context.Context, t *testing.T, client *versioned.Clientset, clusterName string) {
	t.Helper()
	const timeout = 2 * time.Minute
	if err := waitForClusterReady(ctx, t, client, clusterName, timeout); err != nil {
		t.Fatalf("cluster %s did not become ready: %v", clusterName, err)
	}
}

func waitForClusterReady(ctx context.Context, t *testing.T, client *versioned.Clientset, clusterName string, timeout time.Duration) error {
	t.Logf("waiting for cluster %s to be ready for %s", clusterName, timeout)
	return e2etest.PollUntilTimeout(ctx, 2*time.Second, timeout, false, isClusterReady(ctx, t, client, clusterName))
}

func isClusterReady(ctx context.Context, t *testing.T, client *versioned.Clientset, clusterName string) wait.ConditionWithContextFunc {
	return func(_ context.Context) (bool, error) {
		cluster, err := client.ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		ready := nova.FindClusterCondition(cluster.Status.Conditions, v1alpha1.ClusterReady)
		if ready != nil && ready.Status == metav1.ConditionTrue {
			return true, nil
		}
		t.Logf("cluster %s is not ready", clusterName)
		return false, nil
	}
}

func ensureClustersReadyForE2ETest(ctx context.Context, t *testing.T, c *NovaTestClientSet) {
	t.Helper()
	ensureNovaSchedulerIsRunning(ctx, t, c.hostClient)
	ensureNovaControlPlaneIsAccessible(ctx, t, c.novaControlPlaneClient)
	ensureWorkloadClusterIsReady(ctx, t, c.novaControlPlaneClusterCRDClient, "kind-workload-1")
	ensureWorkloadClusterIsReady(ctx, t, c.novaControlPlaneClusterCRDClient, "kind-workload-2")
}

// return a condition function that indicates whether the given pod is
// currently running
func isDeploymentReplicasAvailable(t *testing.T, c kubernetes.Interface, deployName, namespace string, replicas int32) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		deploy, err := c.AppsV1().Deployments(namespace).Get(ctx, deployName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}

		if deploy.Status.AvailableReplicas == replicas {
			t.Logf("%s/%s available", namespace, deployName)
			return true, nil
		}
		return false, nil
	}
}

func areStatetfulSetReplicasAvailable(t *testing.T, c kubernetes.Interface, stsName, namespace string, replicas int32) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		sts, err := c.AppsV1().StatefulSets(namespace).Get(ctx, stsName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}

		if sts.Status.AvailableReplicas == replicas {
			t.Logf("%s/%s available", namespace, stsName)
			return true, nil
		}
		return false, nil
	}
}

func isJobCompleted(t *testing.T, c kubernetes.Interface, namespace, name string, completions int32) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		job, err := c.BatchV1().Jobs(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		if job.Status.Succeeded == completions {
			t.Logf("job %s/%s succeeded %d times", namespace, name, completions)
			return true, nil
		}
		return false, nil
	}
}

func isObjectDeleted(_ *testing.T, c client.Client, namespace, name string, gvk schema.GroupVersionKind) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, obj)
		switch {
		case err == nil:
			return false, nil
		case apierrors.IsNotFound(err):
			return true, nil
		default:
			return false, err
		}
	}
}

func isObjectSynced(t *testing.T, c client.Client, namespace, name string, sourceObj *unstructured.Unstructured) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		syncedUnstr := &unstructured.Unstructured{}
		syncedUnstr.SetGroupVersionKind(sourceObj.GroupVersionKind())
		err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, syncedUnstr)
		switch {
		case err == nil:
			return true, nil
		case apierrors.IsNotFound(err):
			return false, nil
		default:
			t.Logf("getting countdown %s failed: %s", name, err)
			return false, nil
		}
	}

}

func isEventPresent(t *testing.T, c kubernetes.Interface, namespace, reason, msgContains string) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		events, err := c.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		for _, item := range events.Items {
			if item.Reason == reason && strings.Contains(item.Message, msgContains) {
				t.Logf("event %s/%s with containing %s in message exists", namespace, reason, msgContains)
				return true, nil
			}
		}
		return false, nil
	}
}

// Poll up to timeout seconds for pod to enter running state.
// Returns an error if the pod never enters the running state.
func waitForDeploymentRunning(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, deployName string, replicas int32, timeout time.Duration) error {
	t.Logf("waiting for %s/%s reaching %v available replicas for %s", namespace, deployName, replicas, timeout)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, isDeploymentReplicasAvailable(t, c, deployName, namespace, replicas))
}

func waitForObjectDeletion(ctx context.Context, t *testing.T, c client.Client, namespace, name string, gvk schema.GroupVersionKind, timeout time.Duration) error {
	t.Logf("waiting for (%s) %s/%s being deleted for %s", gvk.String(), namespace, name, timeout)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, false, isObjectDeleted(t, c, namespace, name, gvk))
}

func waitForJobCompletion(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, name string, parallelism int32, timeout time.Duration) error {
	t.Logf("waiting for Job %s/%s reaching %d/%d completions", namespace, name, parallelism, parallelism)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, isJobCompleted(t, c, namespace, name, parallelism))
}

// waitForJobPodRunning polls a workload cluster for a Running pod owned by
// the named Job (matched via the job-name label the job controller sets).
func waitForJobPodRunning(ctx context.Context, t *testing.T, c client.Client, namespace, jobName string, timeout time.Duration) error {
	t.Logf("waiting for pod of job %s/%s to be running for %s", namespace, jobName, timeout)
	return e2etest.PollUntilTimeout(ctx, 2*time.Second, timeout, false, func(ctx context.Context) (bool, error) {
		pods := &corev1.PodList{}
		if err := c.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels{"job-name": jobName}); err != nil {
			return false, err
		}
		for i := range pods.Items {
			if pods.Items[i].Status.Phase == corev1.PodRunning {
				return true, nil
			}
		}
		return false, nil
	})
}

func waitForStatefulSetRunning(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, stsName string, replicas int32, timeout time.Duration) error {
	t.Logf("waiting for %s/%s reaching %v available replicas for %s", namespace, stsName, replicas, timeout)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, areStatetfulSetReplicasAvailable(t, c, stsName, namespace, replicas))
}

func waitForEvent(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, reason, msgContains string, timeout time.Duration) error {
	t.Logf("waiting for event %s/%s containing %v for %s", namespace, reason, msgContains, timeout)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, isEventPresent(t, c, namespace, reason, msgContains))
}

func taintNode(t *testing.T, c kubernetes.Interface, nodeName string) error {
	ctx, cancel := defaultContext()
	defer cancel()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := c.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		n := node.DeepCopy()
		n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{
			Key:    "key",
			Value:  "value-1",
			Effect: corev1.TaintEffectPreferNoSchedule,
		})
		if _, err := c.CoreV1().Nodes().Update(ctx, n, metav1.UpdateOptions{}); err != nil {
			return err
		}
		t.Logf("node %s tainted", nodeName)
		return nil
	})
}

func labelNode(t *testing.T, c kubernetes.Interface, nodeName string) error {
	ctx, cancel := defaultContext()
	defer cancel()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := c.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		n := node.DeepCopy()
		labels := n.GetLabels()
		if labels == nil {
			labels = make(map[string]string, 1)
		}
		labels["key"] = "value-1"
		n.SetLabels(labels)
		if _, err := c.CoreV1().Nodes().Update(ctx, n, metav1.UpdateOptions{}); err != nil {
			return err
		}
		t.Logf("node %s labeled", nodeName)
		return nil
	})
}

func taintNodeAndWaitForAgentReportingIt(
	ctx context.Context,
	t *testing.T,
	clusterName,
	nodeName string,
	clientset *kubernetes.Clientset,
	versionedClientSet *versioned.Clientset,
) {
	t.Helper()
	require.NoError(t, taintNode(t, clientset, nodeName))
	// wait until agent will add taint in Cluster.status
	err := e2etest.PollUntilTimeout(ctx, time.Second, time.Second*90, false, func(ctx context.Context) (done bool, err error) {
		c, err := versionedClientSet.ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		_, ok := c.Status.NodeTaints[nodeName]
		if ok {
			t.Logf("%s taint successfully added by agent from cluster.status.NodeTaints", nodeName)
		}
		return ok, nil

	})
	require.NoError(t, err, "agent cannot report a taint from %s node: %s", nodeName, err)
}

func unLabelNode(t *testing.T, c kubernetes.Interface, nodeName string) error {
	ctx, cancel := defaultContext()
	defer cancel()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		freshNode, err := c.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		fn := freshNode.DeepCopy()
		labels := fn.GetLabels()
		delete(labels, "key")
		fn.SetLabels(labels)
		if _, err := c.CoreV1().Nodes().Update(ctx, fn, metav1.UpdateOptions{}); err != nil {
			return err
		}
		t.Logf("node %s unlabeled", nodeName)
		return nil
	})
}

func unTaintNode(t *testing.T, c kubernetes.Interface, nodeName string) error {
	ctx, cancel := defaultContext()
	defer cancel()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		freshNode, err := c.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		fn := freshNode.DeepCopy()
		fn.Spec.Taints = make([]corev1.Taint, 0)
		if _, err := c.CoreV1().Nodes().Update(ctx, fn, metav1.UpdateOptions{}); err != nil {
			return err
		}
		t.Logf("node %s untainted", nodeName)
		return nil
	})
}

func unTaintNodeAndWaitForAgentReportingIt(
	ctx context.Context,
	t *testing.T,
	clusterName,
	nodeName string,
	clientset *kubernetes.Clientset,
	versionedClientSet *versioned.Clientset,
) {
	t.Helper()
	require.NoError(t, unTaintNode(t, clientset, nodeName))
	// wait until agent will remove taint in Cluster.status
	err := e2etest.PollUntilTimeout(ctx, time.Second, time.Second*90, false, func(ctx context.Context) (done bool, err error) {
		c, err := versionedClientSet.ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		_, ok := c.Status.NodeTaints[nodeName]
		if !ok {
			t.Logf("%s taint successfully removed by agent from cluster.status.NodeTaints", nodeName)
		}
		return !ok, nil

	})
	require.NoError(t, err, "cannot remove a taint from %s node: %s", nodeName, err)
}

func failDeploymentToTriggerRescheduling(t *testing.T, c client.Client, namespace, name string) {
	t.Helper()
	failedCondition := appsv1.DeploymentCondition{
		Type:   appsv1.DeploymentAvailable,
		Status: corev1.ConditionFalse,
		Reason: "MinimumReplicasUnavailable",
	}
	ctx, cancel := defaultContext()
	defer cancel()
	workloadDeploy := &appsv1.Deployment{}
	require.NoError(t, c.Get(
		ctx, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		},
		workloadDeploy,
	))
	workloadDeploy.Status.Conditions = append(workloadDeploy.Status.Conditions, failedCondition)
	require.NoError(t, c.Status().Update(ctx, workloadDeploy))
}

func failPodToTriggerRescheduling(
	t *testing.T, cpClient, c client.Client, namespace, name string,
) {
	t.Helper()
	ctx, cancel := defaultContext()
	defer cancel()
	failedCondition := corev1.PodCondition{
		Type:    corev1.PodScheduled,
		Status:  corev1.ConditionFalse,
		Reason:  corev1.PodReasonUnschedulable,
		Message: "0/1 nodes are available: 1 node(s) were unschedulable.",
	}

	// The failPod test code adds a one-off fail condition. If Nova agent sees
	// the condition within RescheduleInitialDelay of the last schedule group
	// update, it skips triggering rescheduling immediately and requeues; on
	// that path, the pod isn't unschedulable when Nova agent gets the requeued
	// delivery & hence doesn't trigger resched. Wait only for the remaining
	// delay instead of a fixed sleep. The delay must match the agent's
	// --reschedule-initial-delay value, which is set to 10s in the e2e setup
	// scripts (systest/nova/setup_e2e_test_{eks,gke}.sh,
	// try-nova-public-dir/scripts/setup_env_on_kind.sh).
	delay := 10 * time.Second
	podRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group: "", Version: "v1", Kind: "Pod",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: namespace, Name: name,
		},
	}
	t.Logf(
		"waiting for schedule group containing pod %s/%s to be older "+
			"than %v before marking it unschedulable",
		namespace,
		name,
		delay,
	)
	poll := func(ctx context.Context) (bool, error) {
		groups := &policyv1alpha1.ScheduleGroupList{}
		if err := cpClient.List(ctx, groups); err != nil {
			return false, err
		}
		for i := range groups.Items {
			if nova.GroupHasObjectRefAlready(&groups.Items[i], podRef) {
				return time.Since(groups.Items[i].LastStatusUpdate.Time) >= delay, nil
			}
		}
		return false, nil
	}
	err := e2etest.PollUntilTimeout(ctx, time.Second, waitTimeout, true, poll)
	require.NoError(
		t, err, "timed out waiting for schedule group to age past %v", delay)

	workloadPod := &corev1.Pod{}
	require.NoError(t, c.Get(
		ctx, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		},
		workloadPod,
	))
	workloadPod.Status.Conditions = append(workloadPod.Status.Conditions, failedCondition)
	require.NoError(t, c.Status().Update(ctx, workloadPod))

}

// failJobToTriggerRescheduling waits for the schedule group containing the
// Job to age past the agent's reschedule initial delay (so the reschedule is
// not skipped as too-young), then marks the Job's pod as unschedulable and
// forces a Job status update to trigger Reconcile.
//
// The agent watches the Job object, not the pod, so a Job status change is
// needed to trigger Reconcile. We set the pod's PodScheduled condition to
// Unschedulable (mirroring failPodToTriggerRescheduling) so
// checkIfPodsHavePending finds it, then append a non-terminal condition to
// the Job status so hasStatusChanged fires Reconcile.
//
// This is a single attempt; waitForJobToLeaveCluster repeats it if needed.
func failJobToTriggerRescheduling(
	t *testing.T, cpClient, c client.Client, namespace, jobName string,
) {
	t.Helper()
	ctx, cancel := defaultContext()
	defer cancel()

	delay := 10 * time.Second
	jobRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group: "batch", Version: "v1", Kind: "Job",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: namespace, Name: jobName,
		},
	}
	t.Logf(
		"waiting for schedule group containing job %s/%s to be older "+
			"than %v before triggering reschedule",
		namespace, jobName, delay,
	)
	poll := func(ctx context.Context) (bool, error) {
		groups := &policyv1alpha1.ScheduleGroupList{}
		if err := cpClient.List(ctx, groups); err != nil {
			return false, err
		}
		for i := range groups.Items {
			if nova.GroupHasObjectRefAlready(&groups.Items[i], jobRef) {
				return time.Since(groups.Items[i].LastStatusUpdate.Time) >= delay, nil
			}
		}
		return false, nil
	}
	require.NoError(
		t, e2etest.PollUntilTimeout(ctx, time.Second, waitTimeout, true, poll),
		"timed out waiting for schedule group to age past %v", delay)

	require.NoError(t, triggerJobRescheduling(ctx, t, c, namespace, jobName))
}

// triggerJobRescheduling marks the Job's running pod as unschedulable, unless
// it already is, and updates the Job status to trigger Reconcile. Conflicts and
// objects that are already gone are not errors, the caller just tries again.
func triggerJobRescheduling(
	ctx context.Context, t *testing.T, c client.Client, namespace, jobName string,
) error {
	t.Helper()
	err := markJobPodUnschedulableAndTouchJob(ctx, t, c, namespace, jobName)
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
		t.Logf("retrying reschedule trigger for job %s/%s: %v", namespace, jobName, err)
		return nil
	}
	return err
}

func markJobPodUnschedulableAndTouchJob(
	ctx context.Context, t *testing.T, c client.Client, namespace, jobName string,
) error {
	t.Helper()
	// Mark the Job's pod as unschedulable so checkIfPodsHavePending finds it.
	unschedulableCond := corev1.PodCondition{
		Type:    corev1.PodScheduled,
		Status:  corev1.ConditionFalse,
		Reason:  corev1.PodReasonUnschedulable,
		Message: "0/1 nodes are available: 1 node(s) were unschedulable.",
	}
	pods := &corev1.PodList{}
	if err := c.List(
		ctx, pods, client.InNamespace(namespace), client.MatchingLabels{"job-name": jobName},
	); err != nil {
		return err
	}
	for i := range pods.Items {
		if pods.Items[i].Status.Phase == corev1.PodRunning {
			workloadPod := &pods.Items[i]
			if !elotlk8s.IsPodUnschedulable(&workloadPod.Status) {
				workloadPod.Status.Conditions = append(workloadPod.Status.Conditions, unschedulableCond)
				if err := c.Status().Update(ctx, workloadPod); err != nil {
					return err
				}
				t.Logf("marked pod %s/%s of job %s as unschedulable",
					namespace, workloadPod.Name, jobName)
			}
			break
		}
	}

	// Force a Job status change to trigger Reconcile. The condition is
	// non-terminal (not Complete or Failed) so jobRescheduleTrigger still
	// returns triggered.
	workloadJob := &batchv1.Job{}
	if err := c.Get(ctx, types.NamespacedName{
		Namespace: namespace, Name: jobName,
	}, workloadJob); err != nil {
		return err
	}
	setJobRescheduleTriggerCondition(workloadJob)
	if err := c.Status().Update(ctx, workloadJob); err != nil {
		return err
	}
	t.Logf("forced Job %s/%s status update to trigger reschedule reconcile",
		namespace, jobName)
	return nil
}

// setJobRescheduleTriggerCondition adds the RescheduleTrigger condition to the
// Job status, or refreshes its transition time if it is already there, so that
// every call changes the status.
func setJobRescheduleTriggerCondition(job *batchv1.Job) {
	now := metav1.Now()
	for i := range job.Status.Conditions {
		if job.Status.Conditions[i].Type == "RescheduleTrigger" {
			job.Status.Conditions[i].LastTransitionTime = now
			return
		}
	}
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{
		Type:               "RescheduleTrigger",
		Status:             corev1.ConditionTrue,
		Reason:             "PodUnschedulable",
		LastTransitionTime: now,
	})
}

// waitForJobToLeaveCluster waits until the Job's target cluster label on the
// control plane names a cluster other than the given one. The unschedulable
// condition failJobToTriggerRescheduling sets is faked on a running pod and
// nothing else makes the agent look again, so the agent can miss it. To keep
// that from failing the test, the trigger is repeated while the Job's schedule
// group is still scheduled.
func waitForJobToLeaveCluster(
	ctx context.Context,
	t *testing.T,
	cpClient, c client.Client,
	jobRef policyv1alpha1.ObjectRef,
	cluster string,
	timeout time.Duration,
) error {
	t.Helper()
	return e2etest.PollUntilTimeout(ctx, jobRescheduleRetryInterval, timeout, true, func(ctx context.Context) (bool, error) {
		job := &batchv1.Job{}
		if err := cpClient.Get(ctx, types.NamespacedName{
			Namespace: jobRef.Namespace, Name: jobRef.Name,
		}, job); err != nil {
			return false, err
		}
		if newCluster := job.GetLabels()[nova.TargetClusterLabelKey]; newCluster != "" && newCluster != cluster {
			return true, nil
		}
		groups := &policyv1alpha1.ScheduleGroupList{}
		if err := cpClient.List(ctx, groups); err != nil {
			return false, err
		}
		for i := range groups.Items {
			if nova.GroupHasObjectRefAlready(&groups.Items[i], jobRef) && GroupNotScheduled(groups.Items[i]) {
				return false, nil // reschedule already triggered, wait for it
			}
		}
		// PollUntilTimeout ignores errors from a poll that is not done, so log them.
		if err := triggerJobRescheduling(ctx, t, c, jobRef.Namespace, jobRef.Name); err != nil {
			t.Logf("reschedule trigger for job %s/%s failed: %v", jobRef.Namespace, jobRef.Name, err)
		}
		return false, nil
	})
}

func waitForOwningGroupStatus(
	ctx context.Context,
	t *testing.T,
	novaClient client.Client,
	objRef policyv1alpha1.ObjectRef,
	timeout time.Duration,
	groupStatus func(group policyv1alpha1.ScheduleGroup) bool,
) error {
	t.Helper()
	err := e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (done bool, err error) {
		groups := &policyv1alpha1.ScheduleGroupList{}
		pollErr := novaClient.List(ctx, groups)
		if pollErr != nil {
			return false, pollErr
		}
		for _, group := range groups.Items {
			if nova.GroupHasObjectRefAlready(&group, objRef) {
				if groupStatus(group) {
					return true, nil
				}
			}
		}
		return false, nil
	})
	return err
}

func waitForGroupStatus(
	ctx context.Context,
	t *testing.T,
	novaClient client.Client,
	groupName string,
	groupStatus func(group policyv1alpha1.ScheduleGroup) bool,
) {
	t.Helper()
	t.Logf("waiting for schedule group %s status", groupName)
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		groupPolicy := &policyv1alpha1.ScheduleGroup{}
		err := novaClient.Get(
			ctx,
			types.NamespacedName{
				Name: groupName,
			}, groupPolicy)
		if err != nil {
			return false, err
		}
		return groupStatus(*groupPolicy), nil
	}))
}

func GroupScheduled(group policyv1alpha1.ScheduleGroup) bool {
	return group.Scheduled
}

func GroupNotScheduled(group policyv1alpha1.ScheduleGroup) bool {
	return !GroupScheduled(group)
}

func GroupEmpty(group policyv1alpha1.ScheduleGroup) bool {
	return len(group.ObjectRefs) == 0
}

func GroupEmptyAndScheduled(group policyv1alpha1.ScheduleGroup) bool {
	return GroupEmpty(group) && GroupScheduled(group)
}

func requireDeploymentHasLabel(ctx context.Context, t *testing.T, c client.Client, namespace, name, key, value string) {
	t.Helper()
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		updatedDeploy := &appsv1.Deployment{}
		err := c.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updatedDeploy)
		if err != nil {
			if apierrors.IsNotFound(err) {
				t.Logf("deployment %s/%s not found...", namespace, name)
				return false, nil
			}
			return true, err
		}
		if updatedDeploy.GetLabels()[key] == value {
			t.Logf("deployment %s/%s label %s=%s", namespace, name, key, value)
			return true, nil
		}
		return false, nil
	}), "deployment %s/%s has no label %s=%s", namespace, name, key, value)
}

func runAndLogKubectlCmd(t *testing.T, cmd *exec.Cmd, kubeconfigEnvVar string) {
	t.Helper()
	env := os.Environ()
	env = append(env, kubeconfigEnvVar)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "\n%s\n", string(output))
	t.Logf("\n%s\n", string(output))
}

func kubectlApply(t *testing.T, filepath, kubeconfigEnvVar string) {
	cmd := exec.Command("kubectl", "apply", "-f", filepath)
	runAndLogKubectlCmd(t, cmd, kubeconfigEnvVar)
}

func kubectlLabel(t *testing.T, kubeconfigEnvVar, object, namespace, label string) {
	cmd := exec.Command("kubectl", "label", object, "--namespace", namespace, label)
	runAndLogKubectlCmd(t, cmd, kubeconfigEnvVar)
}

func kubectlDeleteObj(t *testing.T, kubeconfigEnvVar, object string) {
	cmd := exec.Command("kubectl", "delete", object)
	runAndLogKubectlCmd(t, cmd, kubeconfigEnvVar)
}

func kubectlDelete(t *testing.T, filepath, kubeconfigEnvVar string) {
	cmd := exec.Command("kubectl", "delete", "-f", filepath, "--ignore-not-found=true")
	runAndLogKubectlCmd(t, cmd, kubeconfigEnvVar)
}

func ensureDeploymentDeletion(ctx context.Context, t *testing.T, clients *NovaTestClientSet, deploy *appsv1.Deployment) {
	t.Helper()
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, deploy))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, deploy.GetNamespace(), deploy.GetName(), deployGvk, spreadTimeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, deploy.GetNamespace(), deploy.GetName(), deployGvk, spreadTimeout))
}

func ensureJobDeletion(ctx context.Context, t *testing.T, clients *NovaTestClientSet, job *batchv1.Job) {
	t.Helper()
	propagationPolicy := metav1.DeletePropagationBackground
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, job, &client.DeleteOptions{PropagationPolicy: &propagationPolicy}))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.novaRuntimeClient, job.GetNamespace(), job.GetName(), jobGvk, spreadTimeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, job.GetNamespace(), job.GetName(), jobGvk, spreadTimeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, job.GetNamespace(), job.GetName(), jobGvk, spreadTimeout))
	podList := &corev1.PodList{}
	podList2 := &corev1.PodList{}
	s, err := labels.Parse("job-name=" + job.GetName())
	assert.NoError(t, err)
	assert.NoError(t, clients.workload1RuntimeClient.List(ctx, podList, &client.ListOptions{LabelSelector: s, Namespace: job.GetNamespace()}))
	assert.NoError(t, clients.workload2RuntimeClient.List(ctx, podList2, &client.ListOptions{LabelSelector: s, Namespace: job.GetNamespace()}))
	for _, pod := range podList.Items {
		assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, pod.GetNamespace(), pod.GetName(), podGvk, spreadTimeout))
	}
	for _, pod2 := range podList2.Items {
		assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, pod2.GetNamespace(), pod2.GetName(), podGvk, spreadTimeout))
	}
}

func ensureStatefulSetDeletion(ctx context.Context, t *testing.T, clients *NovaTestClientSet, sts *appsv1.StatefulSet) {
	t.Helper()
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, sts))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, sts.GetNamespace(), sts.GetName(), stsGvk, spreadTimeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, sts.GetNamespace(), sts.GetName(), stsGvk, spreadTimeout))
}

func ensureNamespaceDeletion(ctx context.Context, t *testing.T, clients *NovaTestClientSet, ns *corev1.Namespace) {
	t.Helper()
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, ns))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, ns.GetNamespace(), ns.GetName(), nsGvk, spreadTimeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, ns.GetNamespace(), ns.GetName(), nsGvk, spreadTimeout))
}

func ensureDeploymentRunningInNovaAndWorkloadClusters(ctx context.Context, t *testing.T, clients *NovaTestClientSet, deploy *appsv1.Deployment, novaReplicas, wlc1Replicas, wlc2Replicas int32) {
	t.Helper()
	type clusterWait struct {
		client   kubernetes.Interface
		replicas int32
	}
	waits := []clusterWait{
		{clients.novaControlPlaneClient, novaReplicas},
		{clients.workload1ClusterClient, wlc1Replicas},
		{clients.workload2ClusterClient, wlc2Replicas},
	}
	errs := make([]error, len(waits))
	var wg sync.WaitGroup
	for i, w := range waits {
		wg.Add(1)
		go func(i int, c kubernetes.Interface, replicas int32) {
			defer wg.Done()
			errs[i] = waitForDeploymentRunning(ctx, t, c, deploy.GetNamespace(), deploy.GetName(), replicas, spreadTimeout)
		}(i, w.client, w.replicas)
	}
	wg.Wait()
	for _, err := range errs {
		assert.NoError(t, err)
	}
}

func ensureJobCompletedInNovaAndWorkloadClusters(ctx context.Context, t *testing.T, clients *NovaTestClientSet, job *batchv1.Job, novaReplicas, wlc1Replicas, wlc2Replicas int32) {
	t.Helper()
	type clusterWait struct {
		client   kubernetes.Interface
		replicas int32
	}
	waits := []clusterWait{
		{clients.novaControlPlaneClient, novaReplicas},
		{clients.workload1ClusterClient, wlc1Replicas},
		{clients.workload2ClusterClient, wlc2Replicas},
	}
	errs := make([]error, len(waits))
	var wg sync.WaitGroup
	for i, w := range waits {
		wg.Add(1)
		go func(i int, c kubernetes.Interface, replicas int32) {
			defer wg.Done()
			errs[i] = waitForJobCompletion(ctx, t, c, job.GetNamespace(), job.GetName(), replicas, spreadTimeout)
		}(i, w.client, w.replicas)
	}
	wg.Wait()
	for _, err := range errs {
		assert.NoError(t, err)
	}
}

func ensureStatefulSetRunningInNovaAndWorkloadClusters(ctx context.Context, t *testing.T, clients *NovaTestClientSet, sts *appsv1.StatefulSet, novaReplicas, wlc1Replicas, wlc2Replicas int32) {
	t.Helper()
	type clusterWait struct {
		client   kubernetes.Interface
		replicas int32
	}
	waits := []clusterWait{
		{clients.novaControlPlaneClient, novaReplicas},
		{clients.workload1ClusterClient, wlc1Replicas},
		{clients.workload2ClusterClient, wlc2Replicas},
	}
	errs := make([]error, len(waits))
	var wg sync.WaitGroup
	for i, w := range waits {
		wg.Add(1)
		go func(i int, c kubernetes.Interface, replicas int32) {
			defer wg.Done()
			errs[i] = waitForStatefulSetRunning(ctx, t, c, sts.GetNamespace(), sts.GetName(), replicas, spreadTimeout)
		}(i, w.client, w.replicas)
	}
	wg.Wait()
	for _, err := range errs {
		assert.NoError(t, err)
	}
}

func ensureEventAppeared(ctx context.Context, t *testing.T, clients *NovaTestClientSet, namespace, reason, msgContains string) {
	t.Helper()
	assert.NoError(
		t,
		waitForEvent(
			ctx,
			t,
			clients.novaControlPlaneClient,
			namespace,
			reason,
			msgContains,
			spreadTimeout,
		),
	)
}

func isIngressCountAvailable(t *testing.T, c kubernetes.Interface, namespace, name string, ingressCount int) wait.ConditionWithContextFunc {
	return func(ctx context.Context) (bool, error) {
		service, err := c.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}

		if len(service.Status.LoadBalancer.Ingress) == ingressCount {
			t.Logf("%s/%s ingress count available", namespace, name)
			return true, nil
		}
		return false, nil
	}
}

func waitForServiceIngressPopulated(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, serviceName string, ingressCount int, timeout time.Duration) error {
	t.Logf("waiting for %s/%s reaching %v available ingress count for %s", namespace, serviceName, ingressCount, timeout)
	return e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, isIngressCountAvailable(t, c, namespace, serviceName, ingressCount))
}

func ensureServiceIngressMergedToNovaFromWorkloadClusters(ctx context.Context, t *testing.T, clients *NovaTestClientSet, service *corev1.Service) {
	assert.NoError(
		t,
		waitForServiceIngressPopulated(
			ctx,
			t,
			clients.workload1ClusterClient,
			service.GetNamespace(),
			service.GetName(),
			1,
			spreadTimeout,
		),
	)
	assert.NoError(
		t,
		waitForServiceIngressPopulated(
			ctx,
			t,
			clients.workload2ClusterClient,
			service.GetNamespace(),
			service.GetName(),
			1,
			spreadTimeout,
		),
	)
	assert.NoError(
		t,
		waitForServiceIngressPopulated(
			ctx,
			t,
			clients.novaControlPlaneClient,
			service.GetNamespace(),
			service.GetName(),
			2,
			spreadTimeout,
		),
	)
}
