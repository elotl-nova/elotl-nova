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
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	"github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stretchr/testify/require"
)

const (
	kindLeaseWaitTimeout  = 15 * time.Minute
	kindLeasePollInterval = 1 * time.Second
	kindNovaNamespace     = "elotl"
	kindCPName            = "nova-cp"
	kindAgentPrefix       = "kind-"
	// kindClusterNamespacePrefix matches the per-workload-cluster
	// namespaces Nova creates on the control-plane host cluster for
	// schedule ConfigMaps and agent RBAC (see clusterNamespace in
	// pkg/nova).
	kindClusterNamespacePrefix = "elotl-cluster-"
)

// KindFixture manages cluster leases for e2e tests running against a
// pre-created pool of Kind clusters (see systest/nova/kind/setup.sh).
//
// Subtests of a fixture test should not call t.Parallel: the parent
// keeps its leases until they finish, but they queue for a -parallel
// slot behind every test that has not started yet, which can keep the
// clusters out of the pool for most of the run.
//
// The pool is a directory of kubeconfig files named after each cluster.
// A cluster is leased by creating a sibling <name>.leased file with
// O_EXCL; the file contains the test name.  NewKindFixture acquires
// the requested number of clusters (first is the control plane, rest
// are agents) and waits up to kindLeaseWaitTimeout for enough free
// clusters.  It also installs the control plane and agents, and
// registers cleanup to uninstall them and release all leases.
//
// With -e2e-existing-clusters it uses clusters that already have Nova
// installed instead (see newExistingClustersFixture).
type KindFixture struct {
	t             *testing.T
	kubeconfigDir string
	numClusters   int
	testName      string
	leased        []string // kubeconfig paths
	// novaKubeconfig is the path to the Nova API kubeconfig,
	// populated by InstallControlPlane.
	novaKubeconfig string
	// cpInstalled tracks whether InstallControlPlane was
	// attempted, so UninstallControlPlane knows to clean up.
	cpInstalled bool
	// agentsInstalled tracks whether InstallAgents was
	// attempted, so UninstallAgents knows to clean up.
	agentsInstalled bool
	// existingClusters is true for -e2e-existing-clusters.
	existingClusters bool
	// agentNames are the workload cluster names in that mode.
	agentNames []string
}

// NewKindFixture creates a KindFixture from the -e2e-kind flag,
// acquires the clusters, and installs the Nova control plane and
// agents.  numAgent is the number of workload agent clusters needed;
// the total cluster count is numAgent+1 (one control plane plus
// agents).  The test is skipped if neither -e2e-kind nor
// -e2e-existing-clusters is set; it fails if any step encounters an
// error.
func NewKindFixture(t *testing.T, numAgent int) *KindFixture {
	t.Helper()
	if *e2eKindFlag == "" {
		if *e2eExistingClustersFlag {
			return newExistingClustersFixture(t, numAgent)
		}
		t.Skip("skipping kind e2e test because neither -e2e-kind nor -e2e-existing-clusters flag was set")
	}
	t.Parallel()
	f := &KindFixture{
		t:             t,
		kubeconfigDir: *e2eKindFlag,
		numClusters:   numAgent + 1,
		testName:      t.Name(),
	}
	f.setup()
	t.Cleanup(func() {
		f.UninstallAgents()
		f.UninstallControlPlane()
		f.Teardown()
	})
	f.InstallControlPlane()
	f.InstallAgents()
	return f
}

// newExistingClustersFixture uses the clusters the EKS/GKE runners set
// up, given by the env vars CP_KUBECONFIG, NOVA_KUBECONFIG, and
// WORKLOAD_KUBECONFIG_<n> and NOVA_E2E_WORKLOAD<n>_NAME per workload
// cluster.  The clusters are shared, so nothing is installed or
// uninstalled, tests run one at a time, and each test must undo the
// cluster changes it makes.
func newExistingClustersFixture(t *testing.T, numAgent int) *KindFixture {
	t.Helper()
	cpKubeconfig := os.Getenv("CP_KUBECONFIG")
	novaKubeconfig := os.Getenv("NOVA_KUBECONFIG")
	if cpKubeconfig == "" || novaKubeconfig == "" {
		t.Fatal("-e2e-existing-clusters requires CP_KUBECONFIG and NOVA_KUBECONFIG")
	}
	f := &KindFixture{
		t:                t,
		numClusters:      numAgent + 1,
		testName:         t.Name(),
		leased:           []string{cpKubeconfig},
		novaKubeconfig:   novaKubeconfig,
		existingClusters: true,
	}
	for n := 1; n <= numAgent; n++ {
		kubeconfig := os.Getenv(fmt.Sprintf("WORKLOAD_KUBECONFIG_%d", n))
		name := os.Getenv(fmt.Sprintf("NOVA_E2E_WORKLOAD%d_NAME", n))
		if kubeconfig == "" || name == "" {
			t.Fatalf("-e2e-existing-clusters requires WORKLOAD_KUBECONFIG_%d and NOVA_E2E_WORKLOAD%d_NAME", n, n)
		}
		f.leased = append(f.leased, kubeconfig)
		f.agentNames = append(f.agentNames, name)
	}
	// An earlier test may have restarted an agent; wait until all are Ready.
	f.waitForAgentsReady()
	return f
}

// ExistingClusters reports whether the fixture uses shared, pre-installed clusters.
func (f *KindFixture) ExistingClusters() bool {
	return f.existingClusters
}

// waitForPolicyGrouping waits until the control plane has set the
// implicit groupBy default (spec.groupBy = force-group-by-key) on the
// named policy.  Policies created without spec.groupBy get one added
// asynchronously by the policy controller; creating matching workloads
// before that update lands races the deprecated non-group scheduling
// path, which assigns no target cluster.
func waitForPolicyGrouping(
	ctx context.Context, t *testing.T, c client.Client, policyName string,
) {
	t.Helper()
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		kindLeasePollInterval,
		30*time.Second,
		true,
		func(ctx context.Context) (bool, error) {
			policy := &policyv1alpha1.SchedulePolicy{}
			if err := c.Get(ctx, types.NamespacedName{Name: policyName}, policy); err != nil {
				return false, err
			}
			return policy.GroupingEnabled(), nil
		},
	), "schedule policy %s did not receive the implicit groupBy default", policyName)
}

// loadRetargetedPolicy loads a SchedulePolicy from testdata and
// retargets the legacy kind-workload-1/2 cluster names to the given
// fixture cluster names.  The Kind pool clusters are named after
// their kubeconfig files (kind-<pool-cluster>), not kind-workload-N,
// so cluster selectors, percentageSplit topology values and override
// static values pointing at the old fixed clusters must be rewritten
// before the policy is applied.  Files without those references pass
// through unchanged.
func loadRetargetedPolicy(t *testing.T, path, cluster1, cluster2 string) *policyv1alpha1.SchedulePolicy {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	retargeted := strings.ReplaceAll(string(raw), "kind-workload-1", cluster1)
	retargeted = strings.ReplaceAll(retargeted, "kind-workload-2", cluster2)
	policy := &policyv1alpha1.SchedulePolicy{}
	if err := yaml.NewYAMLOrJSONDecoder(strings.NewReader(retargeted), 4096).Decode(policy); err != nil {
		t.Fatalf("failed to load %s: %s", path, err)
	}
	return policy
}

// fixtureClientSet builds the shared NovaTestClientSet client bundle
// from a KindFixture with two agent clusters, so the shared ensure*
// helpers keep working without the legacy env-var-based clients.
func fixtureClientSet(f *KindFixture) *NovaTestClientSet {
	cp := f.ControlPlane()
	return &NovaTestClientSet{
		hostClient:                       cp.HostClient(),
		novaControlPlaneClient:           cp.NovaClient(),
		novaControlPlaneClusterCRDClient: cp.ClusterCRDClient(),
		novaRuntimeClient:                cp.RuntimeClient(),
		workload1ClusterClient:           f.Agent(1).Cluster(),
		workload1RuntimeClient:           f.Agent(1).Runtime(),
		workload2ClusterClient:           f.Agent(2).Cluster(),
		workload2RuntimeClient:           f.Agent(2).Runtime(),
	}
}

// setup acquires numClusters free clusters from the pool, waiting up
// to kindLeaseWaitTimeout if necessary.
func (f *KindFixture) setup() {
	f.t.Helper()
	deadline := time.Now().Add(kindLeaseWaitTimeout)

	for {
		free, err := f.listFreeClusters()
		if err != nil {
			f.t.Fatalf("listing free clusters: %v", err)
		}
		if len(free) >= f.numClusters {
			acquired, err := f.acquireLeases(free[:f.numClusters])
			if err == nil {
				f.leased = acquired
				f.t.Logf("acquired %d kind clusters: %v",
					len(acquired), f.clusterNames())
				return
			}
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("need %d free clusters, only %d available in %s",
				f.numClusters, len(free), f.kubeconfigDir)
		}
		time.Sleep(kindLeasePollInterval)
	}
}

// Teardown releases all acquired leases.
func (f *KindFixture) Teardown() {
	f.t.Helper()
	for _, kc := range f.leased {
		if err := os.Remove(kc + ".leased"); err != nil &&
			!os.IsNotExist(err) {
			f.t.Logf("warning: failed to remove lease file for %s: %v",
				kc, err)
		}
	}
}

// CPKubeconfig returns the kubeconfig path of the first
// (control-plane) cluster.
func (f *KindFixture) CPKubeconfig() string {
	if len(f.leased) == 0 {
		return ""
	}
	return f.leased[0]
}

// WorkloadKubeconfigs returns the kubeconfig paths of all clusters
// after the first.
func (f *KindFixture) WorkloadKubeconfigs() []string {
	if len(f.leased) <= 1 {
		return nil
	}
	return append([]string(nil), f.leased[1:]...)
}

// NovaKubeconfig returns the Nova API kubeconfig path, populated by
// InstallControlPlane.
func (f *KindFixture) NovaKubeconfig() string {
	return f.novaKubeconfig
}

// ControlPlaneClients holds the four k8s clients needed to interact
// with the Nova control plane.  Each client is created lazily on
// first access and cached.
type ControlPlaneClients struct {
	t              *testing.T
	hostKubeconfig string
	novaKubeconfig string

	hostOnce   sync.Once
	hostClient *kubernetes.Clientset

	novaOnce   sync.Once
	novaClient *kubernetes.Clientset

	crdOnce    sync.Once
	clusterCRD *versioned.Clientset

	runtimeOnce   sync.Once
	runtimeClient client.Client
}

// HostClient returns a k8s clientset for the hosting cluster
// (where Nova runs).  Created on first call.
func (c *ControlPlaneClients) HostClient() *kubernetes.Clientset {
	c.hostOnce.Do(func() {
		client, err := elotlk8s.CreateKubeClient(
			c.hostKubeconfig)
		if err != nil {
			c.t.Fatalf("creating host client: %v", err)
		}
		c.hostClient = client
	})
	return c.hostClient
}

// NovaClient returns a k8s clientset for the Nova API server.
// Created on first call.
func (c *ControlPlaneClients) NovaClient() *kubernetes.Clientset {
	c.novaOnce.Do(func() {
		client, err := elotlk8s.CreateKubeClient(
			c.novaKubeconfig)
		if err != nil {
			c.t.Fatalf("creating nova client: %v", err)
		}
		c.novaClient = client
	})
	return c.novaClient
}

// ClusterCRDClient returns the Nova CRD clientset (Cluster,
// SchedulePolicy, etc.).  Created on first call.
func (c *ControlPlaneClients) ClusterCRDClient() *versioned.Clientset {
	c.crdOnce.Do(func() {
		_, novaConfig, err := elotlk8s.NewClientAndConfig(
			c.novaKubeconfig)
		if err != nil {
			c.t.Fatalf("creating nova config: %v", err)
		}
		crd, err := versioned.NewForConfig(novaConfig)
		if err != nil {
			c.t.Fatalf("creating cluster CRD client: %v",
				err)
		}
		c.clusterCRD = crd
	})
	return c.clusterCRD
}

// RuntimeClient returns the controller-runtime client for the
// Nova API server.  Created on first call.
func (c *ControlPlaneClients) RuntimeClient() client.Client {
	c.runtimeOnce.Do(func() {
		rc, _, err := elotlk8s.NewClientAndConfig(
			c.novaKubeconfig)
		if err != nil {
			c.t.Fatalf("creating nova runtime client: %v",
				err)
		}
		schemeOnce.Do(func() {
			if err := policyv1alpha1.Install(
				rc.Scheme()); err != nil {
				c.t.Fatalf("adding policy scheme: %v",
					err)
			}
			if err := recoveryv1alpha1.Install(
				rc.Scheme()); err != nil {
				c.t.Fatalf("adding recovery scheme: %v",
					err)
			}
			if err := rayv1.AddToScheme(
				rc.Scheme()); err != nil {
				c.t.Fatalf("adding ray scheme: %v", err)
			}
		})
		c.runtimeClient = rc
	})
	return c.runtimeClient
}

// ControlPlane returns a lazy client holder for the Nova
// control plane.
func (f *KindFixture) ControlPlane() *ControlPlaneClients {
	f.t.Helper()
	if f.novaKubeconfig == "" {
		f.t.Fatal("control plane not installed")
	}
	return &ControlPlaneClients{
		t:              f.t,
		hostKubeconfig: f.leased[0],
		novaKubeconfig: f.novaKubeconfig,
	}
}

// Agent returns a lazy client holder for the workload cluster
// with the given 1-based index.  Index 1 is the first agent.
func (f *KindFixture) Agent(n int) *AgentClient {
	f.t.Helper()
	agents := f.WorkloadKubeconfigs()
	if n < 1 || n > len(agents) {
		f.t.Fatalf("agent index %d out of range [1, %d]",
			n, len(agents))
	}
	clusterName := kindAgentPrefix + filepath.Base(agents[n-1])
	if f.existingClusters {
		clusterName = f.agentNames[n-1]
	}
	return &AgentClient{
		t:           f.t,
		kubeconfig:  agents[n-1],
		clusterName: clusterName,
	}
}

// AgentClient holds the clients needed to interact with a Nova
// agent (workload) cluster.  Each client is created lazily on
// first access and cached.
type AgentClient struct {
	t           *testing.T
	kubeconfig  string
	clusterName string

	clusterOnce   sync.Once
	clusterClient *kubernetes.Clientset

	runtimeOnce   sync.Once
	runtimeClient client.Client
}

// ClusterName returns the Nova Cluster CR name of the agent's
// workload cluster (the name used during agent installation).
func (a *AgentClient) ClusterName() string {
	return a.clusterName
}

// Cluster returns a k8s clientset for the agent's workload
// cluster.  Created on first call.
func (a *AgentClient) Cluster() *kubernetes.Clientset {
	a.clusterOnce.Do(func() {
		kc, err := elotlk8s.CreateKubeClient(a.kubeconfig)
		if err != nil {
			a.t.Fatalf("creating agent client: %v", err)
		}
		a.clusterClient = kc
	})
	return a.clusterClient
}

// Runtime returns the controller-runtime client for the agent's
// workload cluster.  Created on first call.
func (a *AgentClient) Runtime() client.Client {
	a.runtimeOnce.Do(func() {
		rc, _, err := elotlk8s.NewClientAndConfig(a.kubeconfig)
		if err != nil {
			a.t.Fatalf("creating agent runtime client: %v", err)
		}
		schemeOnce.Do(func() {
			if err := policyv1alpha1.Install(
				rc.Scheme()); err != nil {
				a.t.Fatalf("adding policy scheme: %v", err)
			}
			if err := recoveryv1alpha1.Install(
				rc.Scheme()); err != nil {
				a.t.Fatalf("adding recovery scheme: %v", err)
			}
			if err := rayv1.AddToScheme(
				rc.Scheme()); err != nil {
				a.t.Fatalf("adding ray scheme: %v", err)
			}
		})
		a.runtimeClient = rc
	})
	return a.runtimeClient
}

// InstallControlPlane installs the Nova scheduler on the first leased
// cluster (CP). It extracts the Kind node IP for the API server
// endpoint, runs "kubectl nova install cp", retrieves the Nova
// kubeconfig, and waits for nova-scheduler to be running.
// The scheduler image repo/tag/pull-policy come from env vars
// SCHEDULER_IMAGE_REPO, SCHEDULER_IMAGE_TAG (defaulting to IMAGE_TAG,
// so Kind tests can use the smaller no-jit scheduler build), and
// IMAGE_PULL_POLICY.
func (f *KindFixture) InstallControlPlane() {
	f.t.Helper()
	if len(f.leased) == 0 {
		f.t.Fatal("no clusters leased")
	}
	cpKubeconfig := f.leased[0]
	cpName := filepath.Base(cpKubeconfig)

	nodeIP := f.extractNodeIP(cpKubeconfig)
	f.t.Logf("kind node IP for %s: %s", cpName, nodeIP)

	f.cpInstalled = true
	f.cleanupNamespace(cpKubeconfig)
	f.runKubectlNovaInstall(cpKubeconfig, nodeIP, cpName)
	f.novaKubeconfig = f.getNovaKubeconfig(cpKubeconfig)
	f.waitForScheduler(cpKubeconfig)
	f.waitForCRDs()
}

// UninstallControlPlane removes the Nova scheduler from
// the CP cluster.  It is a no-op if InstallControlPlane was
// never called.  If the test failed, the nova-scheduler logs are
// dumped first to aid debugging.
func (f *KindFixture) UninstallControlPlane() {
	f.t.Helper()
	if !f.cpInstalled {
		return
	}
	cpKubeconfig := f.leased[0]
	cpName := filepath.Base(cpKubeconfig)
	if f.t.Failed() {
		f.dumpDeploymentLogs(cpKubeconfig, "nova-scheduler", 200)
	}
	ctx, cancel := context.WithTimeout(
		context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "nova",
		"--context", "kind-"+cpName,
		"uninstall", "control-plane", kindCPName)
	cmd.Env = f.envWithKubeconfig(cpKubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Logf("warning: uninstall failed: %v\n%s",
			err, out)
	}
	f.deleteNamespace(cpKubeconfig)
	f.deleteClusterNamespaces(cpKubeconfig)
}

// deleteClusterNamespaces removes the per-workload-cluster
// elotl-cluster-* namespaces Nova created on the control-plane host
// cluster.  Nothing in the uninstall path deletes them, so without
// this they would accumulate on clusters reused across pool leases.
func (f *KindFixture) deleteClusterNamespaces(kubeconfig string) {
	f.t.Helper()
	hostClient, err := elotlk8s.CreateKubeClient(kubeconfig)
	if err != nil {
		f.t.Logf("warning: creating host client to delete %s* namespaces: %v",
			kindClusterNamespacePrefix, err)
		return
	}
	ctx, cancel := context.WithTimeout(
		context.Background(), 2*time.Minute)
	defer cancel()
	namespaces, err := hostClient.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		f.t.Logf("warning: listing namespaces on %s: %v",
			filepath.Base(kubeconfig), err)
		return
	}
	for _, ns := range namespaces.Items {
		if !strings.HasPrefix(ns.Name, kindClusterNamespacePrefix) {
			continue
		}
		if err := hostClient.CoreV1().Namespaces().Delete(ctx, ns.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			f.t.Logf("warning: deleting namespace %s from %s: %v",
				ns.Name, filepath.Base(kubeconfig), err)
		}
	}
}

// dumpDeploymentLogs prints the tail of the current logs of a Nova
// deployment to the test log.
func (f *KindFixture) dumpDeploymentLogs(kubeconfig, deployment string, tail int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(
		context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "logs",
		"deploy/"+deployment, "-n", kindNovaNamespace,
		fmt.Sprintf("--tail=%d", tail))
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Logf("warning: could not dump %s logs from %s: %v\n%s",
			deployment, filepath.Base(kubeconfig), err, out)
		return
	}
	f.t.Logf("%s logs from %s:\n%s",
		deployment, filepath.Base(kubeconfig), out)
}

// InstallAgents installs Nova agents on all workload clusters
// (every leased cluster after the first).  It creates the elotl
// namespace on each, copies the nova-cluster-init-kubeconfig secret
// from the control plane, runs "kubectl nova install agent", and
// waits for each agent's Cluster CR to become Ready on the CP.
// Must be called after InstallControlPlane.
func (f *KindFixture) InstallAgents() {
	f.t.Helper()
	if f.novaKubeconfig == "" {
		f.t.Fatal("control plane not installed")
	}
	agents := f.WorkloadKubeconfigs()
	if len(agents) == 0 {
		return
	}
	f.agentsInstalled = true

	for _, kc := range agents {
		f.cleanupNamespace(kc)
	}
	f.createAgentNamespaces(agents)
	f.copyClusterInitSecret(agents)

	for _, kc := range agents {
		f.installAgent(kc)
	}
	f.waitForAgentsReady()
}

// UninstallAgents removes Nova agents from all workload clusters.
// It is a no-op if InstallAgents was never called.  If the test
// failed, the nova-agent logs are dumped first to aid debugging.
func (f *KindFixture) UninstallAgents() {
	f.t.Helper()
	if !f.agentsInstalled {
		return
	}
	for _, kc := range f.WorkloadKubeconfigs() {
		name := filepath.Base(kc)
		if f.t.Failed() {
			f.dumpDeploymentLogs(kc, "nova-agent", 1000)
		}
		ctx, cancel := context.WithTimeout(
			context.Background(), 2*time.Minute)
		cmd := exec.CommandContext(ctx, "kubectl", "nova",
			"--context", "kind-"+name,
			"uninstall", "agent",
			kindAgentPrefix+name)
		cmd.Env = f.envWithKubeconfig(kc)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			f.t.Logf("warning: uninstall agent %s"+
				" failed: %v\n%s", name, err, out)
		}
		f.deleteNamespace(kc)
	}
}

// cleanupNamespace ensures a clean baseline before install by
// deleting a leftover elotl namespace (from an earlier test run or
// an interrupted install) and waiting for it to be fully removed.
// A namespace stuck in Terminating would silently break the next
// install (helm hooks hang, the nova-scheduler Deployment is never
// created but install reports success), so this fails the test with
// a clear message instead.  Pods are force-killed first because an
// interrupted install can leave a hook pod (cert-gen) whose main
// process ignores SIGTERM and would otherwise hang namespace
// deletion for minutes.
func (f *KindFixture) cleanupNamespace(kubeconfig string) {
	f.t.Helper()
	f.forceDeleteNamespacePods(kubeconfig)
	ctx, cancel := context.WithTimeout(
		context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "delete",
		"namespace", kindNovaNamespace, "--ignore-not-found",
		"--wait=true", "--timeout=3m")
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("deleting leftover %s namespace from %s"+
			" (cluster likely left dirty by an interrupted install;"+
			" consider recreating the pool): %v\n%s",
			kindNovaNamespace, filepath.Base(kubeconfig), err, out)
	}
}

// forceDeleteNamespacePods force-kills all pods in the elotl
// namespace, ignoring a missing namespace.
func (f *KindFixture) forceDeleteNamespacePods(kubeconfig string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(
		context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "delete", "pod",
		"-n", kindNovaNamespace, "--all",
		"--force", "--grace-period=0", "--ignore-not-found")
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(out), "NotFound") {
		f.t.Logf("warning: force-deleting pods in %s from %s:"+
			" %v\n%s", kindNovaNamespace,
			filepath.Base(kubeconfig), err, out)
	}
}

// deleteNamespace deletes the elotl namespace from the given
// cluster so the cluster returns to a clean baseline after an
// uninstall, removing leftover webhook certs and cluster-init
// secrets that would otherwise accumulate across test runs in the
// reused pool.
func (f *KindFixture) deleteNamespace(kubeconfig string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(
		context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "delete",
		"namespace", kindNovaNamespace, "--ignore-not-found",
		"--wait=false")
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Logf("warning: deleting %s namespace from %s:"+
			" %v\n%s", kindNovaNamespace,
			filepath.Base(kubeconfig), err, out)
	}
}

func (f *KindFixture) listFreeClusters() ([]string, error) {
	entries, err := os.ReadDir(f.kubeconfigDir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", f.kubeconfigDir, err)
	}
	leased := make(map[string]struct{})
	for _, e := range entries {
		if name := e.Name(); strings.HasSuffix(name, ".leased") {
			leased[strings.TrimSuffix(name, ".leased")] =
				struct{}{}
		}
	}
	var free []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasSuffix(name, ".leased") {
			continue
		}
		if _, ok := leased[name]; ok {
			continue
		}
		free = append(free,
			filepath.Join(f.kubeconfigDir, name))
	}
	sort.Strings(free)
	return free, nil
}

func (f *KindFixture) acquireLeases(
	kubeconfigs []string,
) ([]string, error) {
	var acquired []string
	for _, kc := range kubeconfigs {
		if err := f.writeLeaseFile(kc); err != nil {
			f.releaseLeases(acquired)
			return nil, err
		}
		acquired = append(acquired, kc)
	}
	return acquired, nil
}

func (f *KindFixture) writeLeaseFile(kubeconfig string) error {
	leaseFile := kubeconfig + ".leased"
	fd, err := os.OpenFile(leaseFile,
		os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("could not lease cluster %s: %w",
			filepath.Base(kubeconfig), err)
	}
	_, err = fmt.Fprintln(fd, f.testName)
	_ = fd.Close()
	if err != nil {
		_ = os.Remove(leaseFile)
		return fmt.Errorf("writing lease for %s: %w",
			filepath.Base(kubeconfig), err)
	}
	return nil
}

func (f *KindFixture) releaseLeases(kubeconfigs []string) {
	for _, kc := range kubeconfigs {
		_ = os.Remove(kc + ".leased")
	}
}

// extractNodeIP gets the first node's IP from the cluster.
func (f *KindFixture) extractNodeIP(kubeconfig string) string {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(
		context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "get", "nodes",
		"-o=jsonpath={.items[0].status.addresses[0].address}")
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	out, err := cmd.Output()
	if err != nil {
		f.t.Fatalf("getting node IP: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// runKubectlNovaInstall runs "kubectl nova install cp" with the
// appropriate flags and env vars.
func (f *KindFixture) runKubectlNovaInstall(
	kubeconfig, nodeIP, cpName string,
) {
	f.t.Helper()
	imageRepo := os.Getenv("SCHEDULER_IMAGE_REPO")
	if imageRepo == "" {
		imageRepo = "elotl/nova-scheduler-dev"
	}
	defaultTag, pullPolicy := imageConfig()
	imageTag := os.Getenv("SCHEDULER_IMAGE_TAG")
	if imageTag == "" {
		imageTag = defaultTag
	}

	args := []string{
		"nova", "install", "cp",
		"--image-repository", imageRepo,
		"--image-tag", imageTag,
		"--image-pull-policy", pullPolicy,
		"--context", "kind-" + cpName,
		"--namespace", kindNovaNamespace,
		kindCPName,
	}
	env := f.envWithKubeconfig(kubeconfig)
	env = append(env,
		"EXTRA_API_SERVER_ENDPOINTS="+nodeIP,
		"APISERVER_ENDPOINT_PATCH="+nodeIP+":32222",
		"NOVA_API_PUBLIC_HOST_OVERRIDE=0.0.0.0",
	)

	f.t.Logf("installing nova control plane on %s", cpName)
	ctx, cancel := context.WithTimeout(
		context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("kubectl nova install cp failed: %v\n%s",
			err, out)
	}
	f.t.Logf("nova control plane installed")
}

// getNovaKubeconfig runs "kubectl nova get kubeconfig" and writes
// the result to a temp file.
func (f *KindFixture) getNovaKubeconfig(
	kubeconfig string,
) string {
	f.t.Helper()
	cpName := filepath.Base(kubeconfig)
	args := []string{
		"nova", "get", "kubeconfig",
		"--context", "kind-" + cpName,
		"--namespace", kindNovaNamespace,
	}
	ctx, cancel := context.WithTimeout(
		context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		f.t.Fatalf("kubectl nova get kubeconfig failed: %v\n%s",
			err, stderr.String())
	}
	path := filepath.Join(f.t.TempDir(), "nova-kubeconfig")
	if err := os.WriteFile(path, stdout.Bytes(), 0644); err != nil {
		f.t.Fatalf("writing nova kubeconfig: %v", err)
	}
	f.t.Logf("nova kubeconfig written to %s", path)
	return path
}

// waitForScheduler waits for the nova-scheduler deployment to be
// available.
func (f *KindFixture) waitForScheduler(kubeconfig string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(
		context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "wait",
		"deploy", "-n", kindNovaNamespace, "nova-scheduler",
		"--for=condition=Available",
		"--timeout=120s")
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("nova-scheduler not ready: %v\n%s", err, out)
	}
	f.t.Logf("nova-scheduler is running")
}

// novaCRDNames lists the Nova CRDs the scheduler installs on the
// Nova API server at startup.
var novaCRDNames = []string{
	"clusters.cluster.elotl.co",
	"receivedalerts.recovery.elotl.co",
	"recoveryplans.recovery.elotl.co",
	"recoveryruns.recovery.elotl.co",
	"schedulegroups.policy.elotl.co",
	"schedulepolicies.policy.elotl.co",
}

// novaCRDWaitTimeout bounds how long to wait for the scheduler to
// create the Nova CRDs on the Nova API server.  The scheduler creates
// them only after the Nova API server pod becomes reachable, which
// under parallel test load can take tens of seconds.
const novaCRDWaitTimeout = 3 * time.Minute

// waitForCRDs waits until all Nova CRDs are Established on the
// Nova API server.  The scheduler pod reports Available while it is
// still waiting for the Nova API server to come up; it only creates
// the CRDs afterwards, so waiting for them also confirms the
// scheduler got past its API-server wait and tests can create CRs
// immediately without racing CRD establishment or discovery
// caching.
//
// The CRDs can be created well after the scheduler deployment
// reports Available, and kubectl wait fails immediately with
// NotFound while the CRDs do not exist yet (and with an accessor
// error while a created CRD does not have its Established
// condition yet), so the wait is retried until they are created.
func (f *KindFixture) waitForCRDs() {
	f.t.Helper()
	baseArgs := make([]string, 0, 3+len(novaCRDNames))
	baseArgs = append(baseArgs, "wait", "--for=condition=Established")
	for _, name := range novaCRDNames {
		baseArgs = append(baseArgs, "crd/"+name)
	}

	deadline := time.Now().Add(novaCRDWaitTimeout)
	for {
		timeout := time.Until(deadline).Round(time.Second)
		if timeout <= 0 {
			f.t.Fatalf("Nova CRDs not established: timed out")
		}
		args := append(append([]string{}, baseArgs...),
			"--timeout="+timeout.String())
		ctx, cancel := context.WithTimeout(
			context.Background(), timeout+time.Second)
		cmd := exec.CommandContext(ctx, "kubectl", args...)
		cmd.Env = f.envWithKubeconfig(f.novaKubeconfig)
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			f.t.Logf("Nova CRDs are established")
			return
		}
		// kubectl wait fails with "not found" until the scheduler
		// creates a CRD, and with a ".status.conditions accessor
		// error" in the window between creation and the
		// establishing controller writing the Established
		// condition (conditions is nil then, and kubectl wait
		// errors out instead of waiting).  Both are transient.
		outStr := string(out)
		if !strings.Contains(outStr, "not found") &&
			!strings.Contains(outStr, "accessor error") {
			f.t.Fatalf("Nova CRDs not established: %v\n%s", err, out)
		}
		time.Sleep(kindLeasePollInterval)
	}
}

// envWithKubeconfig returns os.Environ() with KUBECONFIG overridden
// to the given path, ensuring no duplicate KUBECONFIG entries.
func (f *KindFixture) envWithKubeconfig(kubeconfig string) []string {
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "KUBECONFIG=") {
			env = append(env, e)
		}
	}
	env = append(env, "KUBECONFIG="+kubeconfig)
	return env
}

// imageConfig returns the image tag and pull policy from env vars
// IMAGE_TAG and IMAGE_PULL_POLICY, with sensible defaults.
func imageConfig() (tag, pullPolicy string) {
	tag = os.Getenv("IMAGE_TAG")
	if tag == "" {
		tag = "dev"
	}
	pullPolicy = os.Getenv("IMAGE_PULL_POLICY")
	if pullPolicy == "" {
		pullPolicy = "IfNotPresent"
	}
	return
}

func (f *KindFixture) clusterNames() []string {
	names := make([]string, len(f.leased))
	for i, kc := range f.leased {
		names[i] = filepath.Base(kc)
	}
	return names
}

// createAgentNamespaces creates the elotl namespace on each
// agent cluster, ignoring "already exists" errors.
func (f *KindFixture) createAgentNamespaces(
	agentKubeconfigs []string,
) {
	f.t.Helper()
	for _, kc := range agentKubeconfigs {
		ctx, cancel := context.WithTimeout(
			context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, "kubectl",
			"create", "namespace", kindNovaNamespace)
		cmd.Env = f.envWithKubeconfig(kc)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil &&
			!strings.Contains(string(out), "AlreadyExists") {
			f.t.Fatalf("creating namespace on %s: %v\n%s",
				filepath.Base(kc), err, out)
		}
	}
}

// copyClusterInitSecret waits for the nova-cluster-init-kubeconfig
// secret to appear on the CP, then applies it to each agent cluster.
func (f *KindFixture) copyClusterInitSecret(
	agentKubeconfigs []string,
) {
	f.t.Helper()
	secretYAML := f.waitForClusterInitSecret()
	for _, kc := range agentKubeconfigs {
		ctx, cancel := context.WithTimeout(
			context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, "kubectl",
			"apply", "-f", "-")
		cmd.Env = f.envWithKubeconfig(kc)
		cmd.Stdin = strings.NewReader(secretYAML)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			f.t.Fatalf("applying cluster-init secret to %s:"+
				" %v\n%s", filepath.Base(kc), err, out)
		}
	}
	f.t.Logf("cluster-init secret applied to %d agents",
		len(agentKubeconfigs))
}

func (f *KindFixture) waitForClusterInitSecret() string {
	f.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		ctx, cancel := context.WithTimeout(
			context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, "kubectl",
			"get", "secret", "nova-cluster-init-kubeconfig",
			"--namespace", kindNovaNamespace, "-o", "yaml")
		cmd.Env = f.envWithKubeconfig(f.novaKubeconfig)
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		err := cmd.Run()
		cancel()
		if err == nil {
			return stdout.String()
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("nova-cluster-init-kubeconfig secret" +
				" not found on CP")
		}
		time.Sleep(5 * time.Second)
	}
}

// installAgent runs "kubectl nova install agent" on one cluster.
func (f *KindFixture) installAgent(kubeconfig string) {
	f.t.Helper()
	name := filepath.Base(kubeconfig)
	imageRepo := os.Getenv("AGENT_IMAGE_REPO")
	if imageRepo == "" {
		imageRepo = "elotl/nova-agent-dev"
	}
	imageTag, pullPolicy := imageConfig()
	args := []string{
		"nova", "install", "agent",
		"--image-repository", imageRepo,
		"--image-tag", imageTag,
		"--image-pull-policy", pullPolicy,
		"--reschedule-initial-delay", "10s",
		"--context", "kind-" + name,
		"--namespace", kindNovaNamespace,
		kindAgentPrefix + name,
	}
	f.t.Logf("installing nova agent on %s", name)
	ctx, cancel := context.WithTimeout(
		context.Background(), 3*time.Minute)
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	cmd.Env = f.envWithKubeconfig(kubeconfig)
	out, err := cmd.CombinedOutput()
	cancel()
	if err != nil {
		f.t.Fatalf("kubectl nova install agent on %s"+
			" failed: %v\n%s", name, err, out)
	}
	f.t.Logf("nova agent installed on %s", name)
}

// waitForAgentsReady waits for each agent's Cluster CR to be
// Ready and to report node capacity.  Capacity is checked because a
// freshly-registered agent is Ready before its first resource
// report lands: while status.totalAvailableResources is empty the
// scheduler sees the cluster as out of capacity, so capacity-based
// placement (e.g. fill-and-spill) can spill past the preferred
// cluster and fail the test.
func (f *KindFixture) waitForAgentsReady() {
	f.t.Helper()
	for n := 1; n <= len(f.WorkloadKubeconfigs()); n++ {
		name := f.Agent(n).ClusterName()
		f.t.Logf("waiting for cluster %s to be ready", name)
		deadline := time.Now().Add(3 * time.Minute)
		for {
			ready := f.checkClusterReady(name) &&
				f.checkClusterCapacity(name)
			if ready {
				f.t.Logf("cluster %s is ready", name)
				break
			}
			if time.Now().After(deadline) {
				f.t.Fatalf("cluster %s did not become"+
					" ready within 3m", name)
			}
			time.Sleep(5 * time.Second)
		}
	}
}

func (f *KindFixture) checkClusterReady(name string) bool {
	ctx, cancel := context.WithTimeout(
		context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "get",
		"cluster", name, "-o",
		"jsonpath={.status.conditions[?(@.type==\"Ready\")].status}")
	cmd.Env = f.envWithKubeconfig(f.novaKubeconfig)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "True"
}

// checkClusterCapacity reports whether the agent's Cluster CR has
// received its first node-capacity report.
func (f *KindFixture) checkClusterCapacity(name string) bool {
	ctx, cancel := context.WithTimeout(
		context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "get",
		"cluster", name, "-o",
		"jsonpath={.status.totalAvailableResources.cpu}")
	cmd.Env = f.envWithKubeconfig(f.novaKubeconfig)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
}
