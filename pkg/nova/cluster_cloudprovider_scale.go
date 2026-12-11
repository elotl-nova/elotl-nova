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
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	_ "k8s.io/client-go/plugin/pkg/client/auth/gcp"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/nova/ctl"
	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
)

var cachedServerAddrRegex = regexp.MustCompile("server: https://127.0.0.1:.*\n")

const (
	cloudProviderAWS           = "aws"
	cloudProviderGCE           = "gce"
	cloudProviderAZURE         = "azure"
	cloudProviderKIND          = "kind"
	cloudMgmtCmdAWS            = "eksctl"
	cloudMgmtCmdGCE            = "/home/atlas/google-cloud-sdk/bin/gcloud"
	cloudMgmtCmdAZURE          = "/usr/bin/az"
	hostServiceKIND            = "http://%s:10000/hostexecute"
	hostAddressKIND            = "KIND_HOST_ADDRESS"
	hostExecuteAuthTokenEnvVar = "HOST_EXECUTE_AUTH_TOKEN"
	schedulerGkeServiceAccount = "/etc/nova/service-account.json"
	agentKubeconfig            = "/etc/nova/agent.kubeconfig"
	defaultPoolGKE             = "default-pool"
	sysPoolTypeAZURE           = "System"
	inactiveStatus             = "INACTIVE"
	runningStatus              = "RUNNING"
	activeStatus               = "ACTIVE"
	unknownStatus              = "UNKNOWN"
	curlConnectError           = "exit status 7"
	kindImageTagRepo           = "https://hub.docker.com/v2/repositories/kindest/node/tags"
	operationTimeout           = 1 * time.Minute
	longOperationTimeout       = 40 * time.Minute
)

type AWSNodeGroup struct {
	Name            string `json:"Name"`
	MaxSize         int64  `json:"MaxSize"`
	MinSize         int64  `json:"MinSize"`
	DesiredCapacity int64  `json:"DesiredCapacity"`
	InstanceType    string `json:"InstanceType"`
	Type            string `json:"Type"`
}

type GCENodeAccelerator struct {
	AcceleratorType  string `json:"acceleratorType"`
	AcceleratorCount string `json:"acceleratorCount"`
}

type GCENodeConfig struct {
	MachineType  string               `json:"machineType"`
	Accelerators []GCENodeAccelerator `json:"accelerators"`
}

type GCENodeGroup struct {
	Name             string        `json:"name"`
	InitialNodeCount int64         `json:"initialNodeCount"`
	Config           GCENodeConfig `json:"config"`
}

type AWSClusterStatus struct {
	Name   string `json:"Name"`
	Status string `json:"Status"`
}

type GCEClusterStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type AZURENodeGroup struct {
	Name   string `json:"name"`
	Count  int64  `json:"count"`
	VmSize string `json:"vmSize"`
	Mode   string `json:"mode"`
}

type AZUREPowerState struct {
	Code string `json:"code"`
}

type AZUREClusterStatus struct {
	Name              string          `json:"name"`
	ProvisioningState string          `json:"provisioningState"`
	PowerState        AZUREPowerState `json:"powerState"`
}

// Check that specified cloudMgmtCmd is installed in nova docker image.
func checkInstalledMgmtCmd(ctx context.Context, cluster *clusterv1alpha1.Cluster, cloudMgmtCmd string) error {
	klog.V(4).Infof("Ensuring %s is installed to get cluster %s nodegroups from provider %s for standby", cloudMgmtCmd, cluster.GetName(), cluster.Spec.Provider)
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmd, "version")
	_, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("error when checking cluster %s has %s installed: %s", cluster.GetName(), cloudMgmtCmd, err)
	}
	return nil
}

// Ensure that GCE mgmt credential file installed.
func ensureInstalledMgmtCredentialsGCE(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	klog.V(4).Infof("Installing gcloud credentials to get cluster %s nodegroups from provider %s for standby", cluster.GetName(), cluster.Spec.Provider)
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var script = fmt.Sprintf(
		"if [ ! -f %s ]; then echo $GCE_ACCESS_KEY | base64 --decode > %s; fi",
		schedulerGkeServiceAccount,
		schedulerGkeServiceAccount,
	)
	cmd := exec.CommandContext(cmdCtx, "/bin/bash", "-c", script)
	_, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("error ensuring GCE mgmt credential file for cluster %s installed: %s", cluster.GetName(), err)
	}
	return nil
}

// Get AWS cluster nodegroups' configurations, which will be recorded to support JIT scaling.
func getClusterNodegroupsAWS(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	clusterName := cluster.GetName()
	err := checkInstalledMgmtCmd(ctx, cluster, cloudMgmtCmdAWS)
	if err != nil {
		return err
	}

	// Get cluster nodegroup information
	klog.V(4).Infof("Getting cluster %s nodegroups from provider %s", clusterName, cluster.Spec.Provider)
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	nodegroups, err := exec.CommandContext(cmdCtx, cloudMgmtCmdAWS, "get", "nodegroup", "--cluster", cluster.Spec.KubernetesCluster, "--region", cluster.Spec.Region, "--output", "json").Output()
	if err != nil {
		return err
	}
	ngs := []AWSNodeGroup{}
	err = json.Unmarshal(nodegroups, &ngs)
	if err != nil {
		return err
	}

	// Add cluster nodegroup information to cluster CRD
	cluster.Status.NodeGroupsConfigs = make(map[string]clusterv1alpha1.NodeGroupConfig, len(ngs))
	for _, ng := range ngs {
		klog.V(4).Infof("Cluster=%s nodegroup=%s MaxSize=%v MinSize=%v DesiredCapacity=%v InstanceType=%s Type=%s", cluster.Spec.KubernetesCluster, ng.Name, ng.MaxSize, ng.MinSize, ng.DesiredCapacity, ng.InstanceType, ng.Type)
		cluster.Status.NodeGroupsConfigs[ng.Name] = clusterv1alpha1.NodeGroupConfig{MaxSize: ng.MaxSize, MinSize: ng.MinSize, DesiredCapacity: ng.DesiredCapacity, InstanceType: ng.InstanceType, NodeGroupType: ng.Type}
	}
	return nil
}

// Get GCE cluster nodegroups' configurations, which will be recorded to support JIT scaling.
func getClusterNodegroupsGCE(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	clusterName := cluster.GetName()
	err := checkInstalledMgmtCmd(ctx, cluster, cloudMgmtCmdGCE)
	if err != nil {
		return err
	}
	err = ensureInstalledMgmtCredentialsGCE(ctx, cluster)
	if err != nil {
		return err
	}

	// Get cluster nodegroup information
	klog.V(4).Infof("Getting cluster %s nodegroups from provider %s", clusterName, cluster.Spec.Provider)
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, "container", "node-pools", "list", "--cluster", cluster.Spec.KubernetesCluster, "--zone", cluster.Spec.Zone, "--project", os.ExpandEnv("$GCE_PROJECT_ID"), "--format", "json", "--quiet")
	nodegroups, err := cmd.CombinedOutput()
	if err != nil {
		nodegroupsString := string(nodegroups)
		if strings.Contains(nodegroupsString, "Not found") && cluster.Status.NodeGroupsConfigs != nil {
			klog.V(4).Infof("Using existing nodegroups config for cluster %s; nodegroups fetch returned %s",
				clusterName, nodegroupsString)
			return nil
		}
		return fmt.Errorf("error while getting cluster %s nodegroups: %s(%s)", clusterName, err, nodegroupsString)
	}
	ngs := []GCENodeGroup{}
	err = json.Unmarshal(nodegroups, &ngs)
	if err != nil {
		return err
	}

	// Add cluster nodegroup information to cluster CRD
	cluster.Status.NodeGroupsConfigs = make(map[string]clusterv1alpha1.NodeGroupConfig, len(ngs))
	for _, ng := range ngs {
		klog.V(4).Infof("Cluster=%s nodegroup=%s InitialNodeCount=%v, InstanceType=%s", clusterName, ng.Name, ng.InitialNodeCount, ng.Config.MachineType)
		var nodeGrpConfig clusterv1alpha1.NodeGroupConfig
		switch {
		case len(ng.Config.Accelerators) == 0:
			nodeGrpConfig = clusterv1alpha1.NodeGroupConfig{MaxSize: ng.InitialNodeCount, MinSize: ng.InitialNodeCount, DesiredCapacity: ng.InitialNodeCount, InstanceType: ng.Config.MachineType}
		case len(ng.Config.Accelerators) == 1:
			accType := ng.Config.Accelerators[0].AcceleratorType
			accCount := ng.Config.Accelerators[0].AcceleratorCount
			klog.V(4).Infof("Cluster=%s nodegroup=%s AcceleratorType=%s, AcceleratorCount=%s", clusterName, ng.Name, accType, accCount)
			nodeGrpConfig = clusterv1alpha1.NodeGroupConfig{MaxSize: ng.InitialNodeCount, MinSize: ng.InitialNodeCount, DesiredCapacity: ng.InitialNodeCount, InstanceType: ng.Config.MachineType, AccelType: accType, AccelCount: accCount}
		default:
			return fmt.Errorf("error cluster %s has more than one accelerator (not supported)", clusterName)
		}
		klog.V(4).Infof("Cluster=%s nodeGrpConfig=%v", clusterName, nodeGrpConfig)
		cluster.Status.NodeGroupsConfigs[ng.Name] = nodeGrpConfig
	}
	return nil
}

func loginAZURE(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	// Login to AZURE
	clusterName := cluster.GetName()
	err := checkInstalledMgmtCmd(ctx, cluster, cloudMgmtCmdAZURE)
	if err != nil {
		return fmt.Errorf("error during check for azure mgmt command for cluster %s: %s", clusterName, err)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "login", "--service-principal", "-u", os.ExpandEnv("$AZURE_CLIENT_ID"),
		"-p", os.ExpandEnv("$AZURE_CLIENT_SECRET"), "--tenant", os.ExpandEnv("$AZURE_TENANT_ID"))
	_, err = cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("error during azure login for cluster %s: %s", clusterName, err)
	}
	return nil
}

// Get AZURE cluster nodegroups' configurations, which will be recorded to support JIT scaling.
func getClusterNodegroupsAZURE(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	clusterName := cluster.GetName()

	// Login to AZURE
	err := loginAZURE(ctx, cluster)
	if err != nil {
		return err
	}

	// Get cluster nodegroups info
	klog.V(4).Infof("Getting cluster %s nodegroups from provider %s", clusterName, cluster.Spec.Provider)
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "nodepool", "list", "--cluster-name", cluster.Spec.KubernetesCluster,
		"--resource-group", cluster.Spec.ResourceGroup)
	nodegroups, err := cmd.CombinedOutput()
	if err != nil {
		nodegroupsString := string(nodegroups)
		if strings.Contains(nodegroupsString, "not found") && cluster.Status.NodeGroupsConfigs != nil {
			klog.V(4).Infof("Using existing nodegroups config for cluster %s; nodegroups fetch returned %s",
				clusterName, nodegroupsString)
			return nil
		}
		return fmt.Errorf("error while getting cluster %s nodegroups: %s(%s)", clusterName, err, nodegroupsString)
	}
	ngs := []AZURENodeGroup{}
	err = json.Unmarshal(nodegroups, &ngs)
	if err != nil {
		return fmt.Errorf("error while unmarshaling cluster %s nodegroups: %s(%s)",
			clusterName, err, string(nodegroups))
	}

	// Add cluster nodegroup information to cluster CRD
	cluster.Status.NodeGroupsConfigs = make(map[string]clusterv1alpha1.NodeGroupConfig, len(ngs))
	for _, ng := range ngs {
		klog.V(4).Infof("Cluster=%s nodegroup=%s count=%v vmSize=%s mode=%s",
			cluster.Spec.KubernetesCluster, ng.Name, ng.Count, ng.VmSize, ng.Mode)
		cluster.Status.NodeGroupsConfigs[ng.Name] = clusterv1alpha1.NodeGroupConfig{
			MaxSize: ng.Count, MinSize: ng.Count, DesiredCapacity: ng.Count,
			InstanceType: ng.VmSize, NodeGroupType: ng.Mode}
	}
	return nil
}

// jitProvider reports whether the JIT path implements anything for a provider.
// Only these clusters reach a shell command builder; for any other provider
// the scale and nodegroup calls below are no-ops.
//
// That is why the JIT allow-lists are only applied to them. Region and Zone are
// copied from the topology.kubernetes.io node labels, and label values may
// contain '.' and '_' (an on-prem zone such as dc1.rack3), so a cluster the JIT
// path never touches must not be turned away by them.
func jitProvider(provider string) bool {
	switch provider {
	case cloudProviderAWS, cloudProviderGCE, cloudProviderAZURE, cloudProviderKIND:
		return true
	default:
		return false
	}
}

// Get cluster nodegroups' configurations, which will be recorded to support JIT scaling.
func GetClusterNodegroups(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	if jitProvider(cluster.Spec.Provider) {
		if err := validateClusterForExec(cluster); err != nil {
			return fmt.Errorf("refusing to query nodegroups for cluster %s: %w", cluster.GetName(), err)
		}
	}
	switch cluster.Spec.Provider {
	case cloudProviderAWS:
		return getClusterNodegroupsAWS(ctx, cluster)
	case cloudProviderGCE:
		return getClusterNodegroupsGCE(ctx, cluster)
	case cloudProviderAZURE:
		return getClusterNodegroupsAZURE(ctx, cluster)
	default:
		klog.Infof("Not getting cluster %s nodegroups from provider %s for standby", cluster.GetName(), cluster.Spec.Provider)
	}
	return nil
}

// Perform JIT cluster scaling operation, according to the configured policy.
func ScaleCluster(
	ctx context.Context,
	cluster *clusterv1alpha1.Cluster,
	scaleDown bool,
	delInStandby bool,
	jitAgentImageRef *DockerImageRef,
	rescheduleInitialDelay time.Duration,
) error {
	klog.V(4).Infof("Cluster %s from provider %s scaleDown %v delInStandby %v", cluster.GetName(), cluster.Spec.Provider, scaleDown, delInStandby)
	if jitProvider(cluster.Spec.Provider) {
		if err := validateClusterForExec(cluster); err != nil {
			return fmt.Errorf("refusing to scale cluster %s: %w", cluster.GetName(), err)
		}
	}
	if !delInStandby {
		return scaleClusterSuspendPolicy(ctx, cluster, scaleDown)
	} else {
		return scaleClusterDeletePolicy(
			ctx,
			cluster,
			scaleDown,
			jitAgentImageRef,
			rescheduleInitialDelay,
		)
	}
}

// Get current GCE cluster status, used in delete policy
func getClusterStatusGCE(ctx context.Context, cluster *clusterv1alpha1.Cluster) string {
	clusterName := cluster.GetName()
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, "container", "clusters", "describe", cluster.Spec.KubernetesCluster, "--zone", cluster.Spec.Zone, "--project", os.ExpandEnv("$GCE_PROJECT_ID"), "--format", "json", "--quiet")
	clusterGCE, clusterErr := cmd.CombinedOutput()
	if clusterErr != nil {
		klog.V(4).Infof("Ignoring cluster %s provider %s getting status err %v", clusterName, cluster.Spec.Provider, clusterErr)
	}
	if clusterGCE != nil && string(clusterGCE) != "" {
		clusterStatus := GCEClusterStatus{}
		err := json.Unmarshal(clusterGCE, &clusterStatus)
		if err == nil {
			return clusterStatus.Status
		}
		klog.V(4).Infof("Ignoring cluster %s provider %s unmarshalling status err %v (%v)", clusterName, cluster.Spec.Provider, err, string(clusterGCE))
	}
	return inactiveStatus
}

// Get current AZURE cluster status, used in delete policy
func getClusterStatusAZURE(ctx context.Context, cluster *clusterv1alpha1.Cluster) string {
	clusterName := cluster.GetName()
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	clusterAZURE, clusterErr := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "show", "--name", cluster.Spec.KubernetesCluster,
		"--resource-group", cluster.Spec.ResourceGroup).Output()
	if clusterErr != nil {
		klog.V(4).Infof("Ignoring cluster %s provider %s getting status err %v",
			clusterName, cluster.Spec.Provider, clusterErr)
	}
	if clusterAZURE != nil && string(clusterAZURE) != "" {
		clusterStatus := AZUREClusterStatus{}
		err := json.Unmarshal(clusterAZURE, &clusterStatus)
		if err == nil && clusterStatus.ProvisioningState == "Succeeded" && clusterStatus.PowerState.Code == "Running" {
			return activeStatus
		}
		if err != nil {
			klog.V(4).Infof("Ignoring cluster %s provider %s unmarshalling status err %v (%v)", clusterName,
				cluster.Spec.Provider, err, string(clusterAZURE))
		}
	}
	return inactiveStatus
}

// Get current AWS cluster status, used in delete policy
func getClusterStatusAWS(ctx context.Context, cluster *clusterv1alpha1.Cluster) string {
	clusterName := cluster.GetName()
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	clusterAWS, clusterErr := exec.CommandContext(cmdCtx, cloudMgmtCmdAWS, "get", "cluster", "--name", cluster.Spec.KubernetesCluster, "--region", cluster.Spec.Region, "--output", "json", "-v", "2").Output()
	if clusterErr != nil {
		klog.V(4).Infof("Ignoring cluster %s provider %s getting status err %v", clusterName, cluster.Spec.Provider, clusterErr)
	}
	if clusterAWS != nil && string(clusterAWS) != "" {
		clusterStatus := []AWSClusterStatus{}
		err := json.Unmarshal(clusterAWS, &clusterStatus)
		if err == nil && len(clusterStatus) > 0 {
			return clusterStatus[0].Status
		}
		if err != nil {
			klog.V(4).Infof("Ignoring cluster %s provider %s unmarshalling status err %v (%v)", clusterName, cluster.Spec.Provider, err, string(clusterAWS))
		}
	}
	return inactiveStatus
}

// hostExecuteCurlCmd builds the curl invocation for the nova-jit-helper service
// on the Kind host, attaching the shared bearer token the service requires.
// The token is passed to curl's stdin via -H @- instead of argv, so it never
// appears in the scheduler container's /proc/*/cmdline.
func hostExecuteCurlCmd(cmdCtx context.Context, hostServiceEndpoint, payload string) *exec.Cmd {
	args := []string{"--silent", "--show-error", "--fail-with-body", "-X", "POST", hostServiceEndpoint, "-d", payload, "-H", "@-"}
	cmd := exec.CommandContext(cmdCtx, "curl", args...)
	// Trim whitespace so a token provisioned from a file with a trailing
	// newline still matches what the helper expects.
	if token := strings.TrimSpace(os.Getenv(hostExecuteAuthTokenEnvVar)); token != "" {
		cmd.Stdin = strings.NewReader("Authorization: Bearer " + token + "\n")
	}
	return cmd
}

// runHostExecuteCmd runs a curl command built by hostExecuteCurlCmd, keeping
// stderr separate from stdout: with --fail-with-body --show-error, curl
// reports the HTTP status on stderr ("curl: (22) The requested URL returned
// error: 401"), which is the only reliable way to tell an authentication
// rejection apart from other HTTP errors - the exit code is 22 for any
// status >= 400.
func runHostExecuteCmd(cmd *exec.Cmd) (stdout, stderr []byte, err error) {
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	out, runErr := cmd.Output()
	return out, stderrBuf.Bytes(), runErr
}

var curlHTTPErrorRe = regexp.MustCompile(`returned error: (\d{3})`)

// curlHTTPErrorStatus extracts the HTTP status curl reported on stderr for a
// --fail-with-body failure, or "" when the failure was not an HTTP error
// response (e.g. a connect failure).
func curlHTTPErrorStatus(stderr []byte) string {
	match := curlHTTPErrorRe.FindSubmatch(stderr)
	if match == nil {
		return ""
	}
	return string(match[1])
}

// isHostExecuteHTTPErr reports whether a curl failure against the
// nova-jit-helper service was caused by an HTTP error response: curl
// --fail-with-body exits with 22 for any status >= 400.
func isHostExecuteHTTPErr(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 22
}

// isHostExecuteAuthErr reports whether a curl failure against the
// nova-jit-helper service was an authentication rejection, i.e. an actual
// 401 as reported by curl, rather than any other HTTP error (400, 404,
// 405, 5xx, ...).
func isHostExecuteAuthErr(err error, stderr []byte) bool {
	return isHostExecuteHTTPErr(err) && curlHTTPErrorStatus(stderr) == "401"
}

// hostExecuteOutputToErr converts the output of a failed hostexecute call into
// a single error, treating auth failures as a distinct, clearly-reported case.
func hostExecuteOutputToErr(action, clusterName string, err error, output, stderr []byte) error {
	if err == nil {
		return nil
	}
	if isHostExecuteAuthErr(err, stderr) {
		klog.Errorf("cluster %s %s: nova-jit-helper rejected the request (authentication failure); "+
			"check that %s matches the token configured on the helper", clusterName, action, hostExecuteAuthTokenEnvVar)
		return fmt.Errorf("error while %s cluster %s: nova-jit-helper authentication failed (%s)", action, clusterName, strings.TrimSpace(string(output)))
	}
	if isHostExecuteHTTPErr(err) {
		return fmt.Errorf("error while %s cluster %s: nova-jit-helper HTTP %s error (%s)",
			action, clusterName, curlHTTPErrorStatus(stderr), strings.TrimSpace(string(output)))
	}
	return fmt.Errorf("error while %s cluster %s: %s(%s)", action, clusterName, err, string(output))
}

// Get current Kind cluster status, used in delete policy
func getClusterStatusKIND(ctx context.Context, cluster *clusterv1alpha1.Cluster) string {
	clusterName := cluster.GetName()
	if cluster.Spec.KubernetesCluster == "" {
		klog.Errorf("refusing to query Kind status for cluster %s: kubernetes cluster name is empty", clusterName)
		return unknownStatus
	}
	if err := validateKubernetesClusterName(cluster.Spec.KubernetesCluster); err != nil {
		klog.Errorf("refusing to query Kind status for cluster %s: %v", clusterName, err)
		return unknownStatus
	}
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	clusterCheckCmd := fmt.Sprintf("kind get clusters | grep ^%s$", cluster.Spec.KubernetesCluster)
	hostServiceEndpoint := fmt.Sprintf(hostServiceKIND, os.Getenv(hostAddressKIND))
	klog.V(4).Infof("cluster %s provider %s hostServiceEndpoint %s", clusterName, cluster.Spec.Provider, hostServiceEndpoint)
	cmd := hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, clusterCheckCmd)
	clusterKIND, curlStderr, clusterErr := runHostExecuteCmd(cmd)
	if clusterErr != nil {
		if clusterErr.Error() == curlConnectError {
			klog.Warningf("cluster %s provider %s cannot get status, failed to connect to host service", clusterName, cluster.Spec.Provider)
			return unknownStatus
		}
		if isHostExecuteHTTPErr(clusterErr) {
			klog.Errorf("%v", hostExecuteOutputToErr("getting status of", clusterName, clusterErr, clusterKIND, curlStderr))
			return unknownStatus
		}
		klog.V(4).Infof("Ignoring cluster %s provider %s getting status err %v", clusterName, cluster.Spec.Provider, clusterErr)
	}
	if clusterKIND != nil {
		clusterKINDStr := strings.TrimSuffix(string(clusterKIND), "\n")
		klog.V(4).Infof("cluster %s provider %s got status output %s compared with %s %d %d", clusterName, cluster.Spec.Provider, clusterKINDStr, cluster.Spec.KubernetesCluster, len(clusterKINDStr), len(cluster.Spec.KubernetesCluster))
		if clusterKINDStr == cluster.Spec.KubernetesCluster {
			return activeStatus
		}
	}
	return inactiveStatus
}

// For delete policy, scale cluster down by deleting it from the cloud.
func scaleClusterDeletePolicyDown(ctx context.Context, cluster *clusterv1alpha1.Cluster) error { //nolint:cyclop
	clusterName := cluster.GetName()
	namespace := GetClusterAgentNamespace(cluster)
	kubeContext := getKubeContextForCluster(ctx, cluster)
	if err := ctl.HelmUninstallAgent(ctx, namespace, kubeContext, agentKubeconfig); err != nil {
		klog.Errorf("error uninstalling Helm agent for cluster %s: %v", clusterName, err)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()
	switch cluster.Spec.Provider {
	case cloudProviderAWS:
		clusterStatus := getClusterStatusAWS(ctx, cluster)
		klog.V(4).Infof("In delete of cluster %s from provider %s current cluster status is %s", clusterName, cluster.Spec.Provider, clusterStatus)
		if clusterStatus != activeStatus {
			return nil
		}
		klog.Infof("Starting delete of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAWS, "delete", "cluster", "--name", cluster.Spec.KubernetesCluster, "--region", cluster.Spec.Region, "--disable-nodegroup-eviction")
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("error while deleting cluster %s: %s(%s)", clusterName, err, string(output))
		}
	case cloudProviderGCE:
		clusterStatus := getClusterStatusGCE(ctx, cluster)
		klog.V(4).Infof("In delete of cluster %s from provider %s current cluster status is %s", clusterName, cluster.Spec.Provider, clusterStatus)
		if clusterStatus != runningStatus {
			return nil
		}
		klog.Infof("Starting delete of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, "container", "clusters", "delete", cluster.Spec.KubernetesCluster, "--zone", cluster.Spec.Zone, "--project", os.ExpandEnv("$GCE_PROJECT_ID"), "--format", "json", "--quiet")
		cmd.Env = append(os.Environ(), "KUBECONFIG="+agentKubeconfig)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("error while deleting cluster %s: %s(%s)", clusterName, err, string(output))
		}
	case cloudProviderAZURE:
		clusterStatus := getClusterStatusAZURE(ctx, cluster)
		klog.V(4).Infof("In delete of cluster %s from provider %s current cluster status is %s",
			clusterName, cluster.Spec.Provider, clusterStatus)
		if clusterStatus != activeStatus {
			return nil
		}
		klog.Infof("Starting delete of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "delete", "--name", cluster.Spec.KubernetesCluster,
			"--resource-group", cluster.Spec.ResourceGroup, "--yes")
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("error while deleting cluster %s: %s(%s)", clusterName, err, string(output))
		}
	case cloudProviderKIND:
		// The name is about to become a shell command.
		if cluster.Spec.KubernetesCluster == "" {
			return fmt.Errorf("refusing to delete cluster %s: kubernetes cluster name is empty", clusterName)
		}
		if err := validateKubernetesClusterName(cluster.Spec.KubernetesCluster); err != nil {
			return fmt.Errorf("refusing to delete cluster %s: %w", clusterName, err)
		}
		clusterStatus := getClusterStatusKIND(ctx, cluster)
		klog.V(4).Infof("In delete of cluster %s from provider %s current cluster status is %s", clusterName, cluster.Spec.Provider, clusterStatus)
		if clusterStatus != activeStatus {
			return nil
		}
		klog.Infof("Starting delete of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
		clusterDeleteCmd := fmt.Sprintf("kind delete cluster --name %s", cluster.Spec.KubernetesCluster)
		hostServiceEndpoint := fmt.Sprintf(hostServiceKIND, os.Getenv(hostAddressKIND))
		cmd := hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, clusterDeleteCmd)
		output, curlStderr, err := runHostExecuteCmd(cmd)
		if err != nil {
			return hostExecuteOutputToErr("deleting", clusterName, err, output, curlStderr)
		}
	default:
		klog.Infof("Cluster %s from provider %s scale down using delete policy not implemented", clusterName, cluster.Spec.Provider)
	}
	return nil
}

// Get configuration associated with specified nodegroup.
func getNodegroupConfig(cluster *clusterv1alpha1.Cluster, nodegroupName string) *clusterv1alpha1.NodeGroupConfig {
	for ngName, ngConfig := range cluster.Status.NodeGroupsConfigs {
		if ngName == nodegroupName {
			return &ngConfig
		}
	}
	return nil
}

// Get first configuration associated with specified nodegroup type.
func getNodegroupConfigType(cluster *clusterv1alpha1.Cluster, nodegroupType string) (*string, *clusterv1alpha1.NodeGroupConfig) {
	for ngName, ngConfig := range cluster.Status.NodeGroupsConfigs {
		if ngConfig.NodeGroupType == nodegroupType {
			return &ngName, &ngConfig
		}
	}
	return nil, nil
}

func getKubeContextForCluster(ctx context.Context, cluster *clusterv1alpha1.Cluster) string {
	switch cluster.Spec.Provider {
	case cloudProviderKIND:
		return "kind-" + cluster.Spec.KubernetesCluster
	case cloudProviderAZURE:
		return cluster.Spec.KubernetesCluster
	case cloudProviderGCE:
		gceProjectId := os.ExpandEnv("$GCE_PROJECT_ID")
		fullK8sClusterName := fmt.Sprintf("gke_%s_%s_%s", gceProjectId, cluster.Spec.Zone, cluster.Spec.KubernetesCluster)
		return getContextName(ctx, fullK8sClusterName)
	case cloudProviderAWS:
		fullK8sClusterName := cluster.Spec.KubernetesCluster + "." + cluster.Spec.Region + ".eksctl.io"
		return getContextName(ctx, fullK8sClusterName)
	default:
		return ""
	}
}

func getContextName(ctx context.Context, fullK8sClusterName string) string {
	if err := validateContextName(fullK8sClusterName); err != nil {
		klog.Errorf("refusing to resolve kubectl context: %v", err)
		return ""
	}
	getContextCmd := fmt.Sprintf("KUBECONFIG=%s kubectl config get-contexts | grep ' %s ' | cut -c 11- | cut -d ' ' -f 1", agentKubeconfig, fullK8sClusterName)
	cmdCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "/bin/bash", "-c", getContextCmd)
	contextStr, err := cmd.CombinedOutput()
	if err != nil {
		klog.Errorf("error getting context name from kubectl config get-contexts")
		return ""
	}
	return strings.TrimSuffix(string(contextStr), "\n")
}

// Note: only needed for GKE clusters; EKS handles nvidia driver installation automatically.
func installNvidiaDriver(ctx context.Context, contextName string) error {
	if contextName == "" {
		return fmt.Errorf("kubectl context name must not be empty")
	}
	if err := validateContextName(contextName); err != nil {
		return fmt.Errorf("refusing to install nvidia driver: %w", err)
	}
	applyAccelCmd := fmt.Sprintf("KUBECONFIG=%s kubectl --context %s apply -f https://raw.githubusercontent.com/GoogleCloudPlatform/container-engine-accelerators/master/nvidia-driver-installer/cos/daemonset-preloaded.yaml", agentKubeconfig, contextName)
	klog.Infof("installNvidiaDriver command: %s", applyAccelCmd)
	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "/bin/bash", "-c", applyAccelCmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		klog.Errorf("error installing nvidia driver: %s(%s)", err, string(output))
	}
	return nil
}

// For delete policy, scale AZURE cluster up by recreating it in the cloud.
func createWorkloadClusterAZURE(ctx context.Context, cluster *clusterv1alpha1.Cluster) (*string, error) {
	// Get cluster status to determine if create needed
	clusterName := cluster.GetName()
	clusterStatus := getClusterStatusAZURE(ctx, cluster)
	klog.V(4).Infof("In create of cluster %s from provider %s current cluster status is %s",
		clusterName, cluster.Spec.Provider, clusterStatus)
	if clusterStatus != inactiveStatus {
		return nil, nil
	} else if cluster.Status.NodeGroupsConfigs == nil {
		// cluster inactive status w/ nil NodeGroupsConfigs -> need login to fetch accurate status
		return nil, loginAZURE(ctx, cluster)
	}

	// Get configuration of system node pool to be used in cluster creation
	systemNgName, systemNgConfig := getNodegroupConfigType(cluster, sysPoolTypeAZURE)
	if systemNgName == nil || systemNgConfig == nil {
		return nil, fmt.Errorf("error no system nodepool for cluster %s", clusterName)
	}

	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()

	// Create cluster plus one system node pool.
	klog.Infof("Starting create of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "create", "--name", cluster.Spec.KubernetesCluster, "--resource-group",
		cluster.Spec.ResourceGroup, "--kubernetes-version", cluster.Spec.KubernetesVersion, "-x", "--location",
		cluster.Spec.Region, "-c", fmt.Sprint(systemNgConfig.DesiredCapacity), "--node-vm-size",
		systemNgConfig.InstanceType, "--nodepool-name", *systemNgName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		outputString := string(output)
		if strings.Contains(outputString, "az login") {
			return nil, loginAZURE(ctx, cluster)
		}
		return nil, fmt.Errorf("error while creating cluster %s: %s(%s)", clusterName, err, outputString)
	}

	// Create any additional node pools.
	for ngName, ngConfig := range cluster.Status.NodeGroupsConfigs {
		if ngName == *systemNgName {
			continue
		}
		klog.Infof("Starting create of cluster %s from provider %s nodegroup %s",
			clusterName, cluster.Spec.Provider, ngName)
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "nodepool", "add", "--name", ngName, "--cluster-name",
			cluster.Spec.KubernetesCluster, "--resource-group", cluster.Spec.ResourceGroup, "--node-vm-size",
			ngConfig.InstanceType, "--node-count", fmt.Sprint(ngConfig.DesiredCapacity),
			"--mode", ngConfig.NodeGroupType)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("error while creating cluster %s nodegroup %s: %s(%s)",
				clusterName, ngName, err, string(output))
		}
	}

	// Set up kubeconfig
	cmdCtx, cancel = context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd = exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "get-credentials", "--name", cluster.Spec.KubernetesCluster,
		"--resource-group", cluster.Spec.ResourceGroup, "--overwrite-existing", "-f", agentKubeconfig)
	output, err = cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("error while creating cluster %s: %s(%s)", clusterName, err, string(output))
	}

	contextName := cluster.Spec.KubernetesCluster
	klog.Infof("Context name for cluster %s from provider %s: %s", clusterName, cluster.Spec.Provider, contextName)

	return &contextName, nil
}

// gkeAcceleratorArgs returns the gcloud --accelerator flag and its value when an
// accelerator type is configured, or nil otherwise.
func gkeAcceleratorArgs(accelType, accelCount string) []string {
	if len(accelType) == 0 {
		return nil
	}
	return []string{"--accelerator", fmt.Sprintf("type=%s,count=%s", accelType, accelCount)}
}

// gkeClusterCreateArgs builds the gcloud argument list that creates a GKE
// cluster with an initial default node pool. When defaultNgConfig is nil the
// pool falls back to a single e2-medium node.
func gkeClusterCreateArgs(cluster *clusterv1alpha1.Cluster, projectID string, defaultNgConfig *clusterv1alpha1.NodeGroupConfig) []string {
	numNodes := "1"
	instanceType := "e2-medium"
	accelType := ""
	accelCount := ""
	if defaultNgConfig != nil {
		numNodes = fmt.Sprint(defaultNgConfig.DesiredCapacity)
		instanceType = defaultNgConfig.InstanceType
		accelType = defaultNgConfig.AccelType
		accelCount = defaultNgConfig.AccelCount
	}
	args := make([]string, 0, 18)
	args = append(args,
		"container", "clusters", "create", cluster.Spec.KubernetesCluster,
		"--zone", cluster.Spec.Zone,
		"--machine-type", instanceType,
		"--num-nodes", numNodes,
		"--project", projectID,
		"--cluster-version", cluster.Spec.KubernetesVersion)
	args = append(args, gkeAcceleratorArgs(accelType, accelCount)...)
	return append(args, "--format", "json", "--quiet")
}

// gkeNodePoolCreateArgs builds the gcloud argument list that adds a node pool to
// an existing GKE cluster.
func gkeNodePoolCreateArgs(cluster *clusterv1alpha1.Cluster, projectID, poolName string, ngConfig *clusterv1alpha1.NodeGroupConfig) []string {
	args := make([]string, 0, 18)
	args = append(args,
		"container", "node-pools", "create", poolName,
		"--cluster", cluster.Spec.KubernetesCluster,
		"--zone", cluster.Spec.Zone,
		"--machine-type", ngConfig.InstanceType,
		"--num-nodes", fmt.Sprint(ngConfig.DesiredCapacity),
		"--project", projectID)
	args = append(args, gkeAcceleratorArgs(ngConfig.AccelType, ngConfig.AccelCount)...)
	return append(args, "--format", "json", "--quiet")
}

// gkeNodePoolDeleteArgs builds the gcloud argument list that deletes a node pool
// from a GKE cluster.
func gkeNodePoolDeleteArgs(cluster *clusterv1alpha1.Cluster, projectID, poolName string) []string {
	return []string{
		"container", "node-pools", "delete", poolName,
		"--cluster", cluster.Spec.KubernetesCluster,
		"--zone", cluster.Spec.Zone,
		"--project", projectID,
		"--format", "json", "--quiet",
	}
}

// gkeUsesAccelerator reports whether the default pool or any additional node
// pool requests an accelerator, which determines whether the NVIDIA driver must
// be installed after the cluster is recreated.
func gkeUsesAccelerator(cluster *clusterv1alpha1.Cluster) bool {
	if ngConfig := getNodegroupConfig(cluster, defaultPoolGKE); ngConfig != nil && len(ngConfig.AccelType) > 0 {
		return true
	}
	for _, ngConfig := range cluster.Status.NodeGroupsConfigs {
		if len(ngConfig.AccelType) > 0 {
			return true
		}
	}
	return false
}

// For delete policy, scale GKE cluster up by recreating it in the cloud.
func createWorkloadClusterGKE(ctx context.Context, cluster *clusterv1alpha1.Cluster) (*string, error) {
	// Get cluster status to determine if create needed
	clusterName := cluster.GetName()
	clusterStatus := getClusterStatusGCE(ctx, cluster)
	klog.V(4).Infof("In create of cluster %s from provider %s current cluster status is %s", clusterName, cluster.Spec.Provider, clusterStatus)
	if clusterStatus != inactiveStatus {
		return nil, nil
	} else if cluster.Status.NodeGroupsConfigs == nil {
		// cluster inactive status w/ nil NodeGroupsConfigs -> need service account to fetch accurate status
		return nil, ensureInstalledMgmtCredentialsGCE(ctx, cluster)
	}

	// Create cluster
	klog.Infof("Starting create of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
	gceProjectId := os.ExpandEnv("$GCE_PROJECT_ID")
	defaultNgConfig := getNodegroupConfig(cluster, defaultPoolGKE)
	includeAccel := gkeUsesAccelerator(cluster)
	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, gkeClusterCreateArgs(cluster, gceProjectId, defaultNgConfig)...)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+agentKubeconfig)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("error while creating cluster %s: %s(%s)", clusterName, err, string(output))
	}

	// Create nodegroups
	for ngName, ngConfig := range cluster.Status.NodeGroupsConfigs {
		if ngName == defaultPoolGKE {
			continue
		}
		klog.Infof("Starting create of cluster %s from provider %s nodegroup %s", clusterName, cluster.Spec.Provider, ngName)
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, gkeNodePoolCreateArgs(cluster, gceProjectId, ngName, &ngConfig)...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("error while creating cluster %s nodegroup %s: %s(%s)", clusterName, ngName, err, string(output))
		}
	}
	if defaultNgConfig == nil {
		klog.Infof("Deleting unneeded pool %s from cluster %s from provider %s", defaultPoolGKE, clusterName, cluster.Spec.Provider)
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, gkeNodePoolDeleteArgs(cluster, gceProjectId, defaultPoolGKE)...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("error while deleting unneeded pool %s from cluster %s: %s(%s)", defaultPoolGKE, clusterName, err, string(output))
		}
	}

	// Get contextName for recreated cluster
	fullK8sClusterName := fmt.Sprintf("gke_%s_%s_%s", gceProjectId, cluster.Spec.Zone, cluster.Spec.KubernetesCluster)
	contextName := getContextName(ctx, fullK8sClusterName)
	if contextName == "" {
		return nil, fmt.Errorf("error getting context name for cluster %s", clusterName)
	}
	klog.Infof("Context name for cluster %s from provider %s: %s", clusterName, cluster.Spec.Provider, contextName)

	if includeAccel {
		if err := installNvidiaDriver(ctx, contextName); err != nil {
			return nil, err
		}
	}
	return &contextName, nil
}

// For delete policy, scale EKS cluster up by recreating it.
func createWorkloadClusterEKS(ctx context.Context, cluster *clusterv1alpha1.Cluster) (*string, error) {
	// Get cluster status to determine if create needed
	clusterName := cluster.GetName()
	clusterStatus := getClusterStatusAWS(ctx, cluster)
	klog.V(4).Infof("In create of cluster %s from provider %s current cluster status is %s", clusterName, cluster.Spec.Provider, clusterStatus)
	if clusterStatus != inactiveStatus {
		return nil, nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()

	// Create cluster
	klog.Infof("Starting create of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAWS, "create", "cluster", "--name", cluster.Spec.KubernetesCluster, "--version", cluster.Spec.KubernetesVersion, "--region", cluster.Spec.Region, "--without-nodegroup", "--kubeconfig", agentKubeconfig)
	output, err := cmd.CombinedOutput()
	if err != nil {
		outputString := string(output)
		if strings.Contains(outputString, "AlreadyExistsException") {
			klog.Infof("Create of cluster %s from provider %s in progress", clusterName, cluster.Spec.Provider)
			return nil, nil
		}
		return nil, fmt.Errorf("error while creating cluster %s: %s(%s)", clusterName, err, outputString)
	}

	// Create nodegroups
	for ngName, ngConfig := range cluster.Status.NodeGroupsConfigs {
		klog.Infof("Starting create of cluster %s from provider %s nodegroup %s", clusterName, cluster.Spec.Provider, ngName)
		managedArg := "--managed=false"
		if ngConfig.NodeGroupType == "managed" {
			managedArg = "--managed=true"
		}
		cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAWS, "create", "nodegroup", "--cluster", cluster.Spec.KubernetesCluster, "--region", cluster.Spec.Region, "--name", ngName, "--nodes", fmt.Sprint(ngConfig.DesiredCapacity), "--nodes-min", fmt.Sprint(ngConfig.MinSize), "--nodes-max", fmt.Sprint(ngConfig.MaxSize), managedArg, "--node-type", ngConfig.InstanceType, "--skip-outdated-addons-check=true")
		output, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("error while creating cluster %s nodegroup %s: %s(%s)", clusterName, ngName, err, string(output))
		}
	}

	cmdCtx, cancel = context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	cmd = exec.CommandContext(cmdCtx, "/bin/sed", "-i.bak", "-e", "s/v1alpha1/v1beta1/", agentKubeconfig)
	output, err = cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("error updating kubeconfig file for cluster %s installed: %v(%v)", clusterName, err, string(output))
	}

	// Get contextName for recreated cluster
	fullK8sClusterName := cluster.Spec.KubernetesCluster + "." + cluster.Spec.Region + ".eksctl.io"
	contextName := getContextName(ctx, fullK8sClusterName)
	if contextName == "" {
		return nil, fmt.Errorf("error getting context name for cluster %s", clusterName)
	}
	klog.Infof("Context name for cluster %s from provider %s: %s", clusterName, cluster.Spec.Provider, contextName)

	return &contextName, nil
}

// resolveKindNodeImageTag picks the kindest/node image tag for the cluster's
// Kubernetes version, preferring an image already present on the host over
// Docker Hub.
func resolveKindNodeImageTag(cmdCtx context.Context, hostServiceEndpoint, clusterName, kubernetesVersion string) (string, error) {
	// The version is interpolated into the command below.
	if err := validateKubernetesVersion(kubernetesVersion); err != nil {
		return "", err
	}
	imageTagCmd := fmt.Sprintf(
		`LOCAL=$(docker images kindest/node --format '{{.Tag}}' | grep "^v%s" | head -1); `+
			`if [ -n "$LOCAL" ]; then echo "$LOCAL"; else `+
			`curl --silent %s?page_size=1000 | jq -r '.results[].name' | sort -r | grep "^v%s" | head -1; fi`,
		kubernetesVersion, kindImageTagRepo, kubernetesVersion)
	imageTagOut, curlStderr, err := runHostExecuteCmd(hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, imageTagCmd))
	if err != nil {
		return "", hostExecuteOutputToErr("querying kind k8s image tag for", clusterName, err, imageTagOut, curlStderr)
	}
	return kindNodeImageTagFromOutput(imageTagOut, kubernetesVersion)
}

// kindNodeImageTagFromOutput turns the host service's answer into the image tag
// to use. That answer is not trusted: it is interpolated into the
// `kind create cluster` command, so it is only returned when it is safe to
// place in a shell command.
func kindNodeImageTagFromOutput(out []byte, kubernetesVersion string) (string, error) {
	imageTag := strings.TrimSpace(string(out))
	if imageTag == "" {
		return "", fmt.Errorf("no kind node image found for k8s version %s locally or on Docker Hub", kubernetesVersion)
	}
	if err := validateExecSafe("kind node image tag", imageTag, execSafeImageTagRe); err != nil {
		return "", err
	}
	return imageTag, nil
}

// For delete policy, scale KIND cluster up by recreating it.
func createWorkloadClusterKIND(ctx context.Context, cluster *clusterv1alpha1.Cluster, jitAgentImageRef *DockerImageRef) (*string, error) {
	// Get cluster status to determine if create needed
	clusterName := cluster.GetName()
	if err := validateClusterForExec(cluster); err != nil {
		return nil, fmt.Errorf("refusing to create cluster %s: %w", clusterName, err)
	}
	if err := validateContainerImageRef(jitAgentImageRef); err != nil {
		return nil, fmt.Errorf("refusing to create cluster %s: %w", clusterName, err)
	}
	clusterStatus := getClusterStatusKIND(ctx, cluster)
	klog.V(4).Infof("In create of cluster %s from provider %s current cluster status is %s", clusterName, cluster.Spec.Provider, clusterStatus)
	if clusterStatus != inactiveStatus {
		return nil, nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()

	klog.Infof("Starting create of cluster %s from provider %s", clusterName, cluster.Spec.Provider)
	hostServiceEndpoint := fmt.Sprintf(hostServiceKIND, os.Getenv(hostAddressKIND))

	// Look for image locally first, fall back to Docker Hub.
	// This is necessary for k8s versions not yet published to Docker Hub (e.g. v1.36.0).
	imageTag, err := resolveKindNodeImageTag(cmdCtx, hostServiceEndpoint, clusterName, cluster.Spec.KubernetesVersion)
	if err != nil {
		return nil, err
	}
	klog.Infof("Using kind node image tag %s for cluster %s", imageTag, clusterName)

	// Create cluster. Run without -q so failures surface in logs.
	clusterCreateCmd := fmt.Sprintf("kind create cluster --name %s --image kindest/node:%s",
		cluster.Spec.KubernetesCluster, imageTag)
	cmd := hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, clusterCreateCmd)
	output, curlStderr, err := runHostExecuteCmd(cmd)
	if err != nil {
		return nil, hostExecuteOutputToErr("creating", clusterName, err, output, curlStderr)
	}
	klog.V(4).Infof("kind create cluster output for %s: %s", clusterName, string(output))

	// Get kubeconfig only after confirmed successful create.
	kubeconfigCmd := fmt.Sprintf("kind get kubeconfig --name %s", cluster.Spec.KubernetesCluster)
	cmd = hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, kubeconfigCmd)
	kubeconfig, curlStderr, err := runHostExecuteCmd(cmd)
	if err != nil {
		return nil, hostExecuteOutputToErr("getting kubeconfig for", clusterName, err, kubeconfig, curlStderr)
	}
	// Defensive check: curl succeeds even if kind fails, so validate the output is actual YAML.
	kubeconfigStr := string(kubeconfig)
	if !strings.HasPrefix(strings.TrimSpace(kubeconfigStr), "apiVersion:") {
		return nil, fmt.Errorf("invalid kubeconfig for cluster %s, got: %s", clusterName, kubeconfigStr)
	}

	// Load docker image into new cluster.
	clusterImageCmd := fmt.Sprintf("kind load docker-image --name %s %s:%s -q",
		cluster.Spec.KubernetesCluster, jitAgentImageRef.Repository, jitAgentImageRef.Tag)
	cmd = hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, clusterImageCmd)
	output, curlStderr, err = runHostExecuteCmd(cmd)
	if err != nil {
		return nil, hostExecuteOutputToErr("loading image for", clusterName, err, output, curlStderr)
	}

	// Get docker IP address usable between containers in the cluster.
	clusterAddrCmd := fmt.Sprintf("docker inspect %s-control-plane | grep '\"IPAddress\":' | grep -v '\"\"'",
		cluster.Spec.KubernetesCluster)
	cmd = hostExecuteCurlCmd(cmdCtx, hostServiceEndpoint, clusterAddrCmd)
	output, curlStderr, err = runHostExecuteCmd(cmd)
	if err != nil {
		return nil, hostExecuteOutputToErr("getting docker ip address for", clusterName, err, output, curlStderr)
	}
	clusterAddr := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(string(output)), "\"IPAddress\": \""), "\",")
	if clusterAddr == "" {
		return nil, fmt.Errorf("empty docker IP address for cluster %s", clusterName)
	}

	// Replace host-facing server address with docker-internal IP so Nova agent can reach the cluster.
	serverAddrNew := fmt.Sprintf("server: https://%s:6443\n", clusterAddr)
	kubeconfigUpdate := cachedServerAddrRegex.ReplaceAllString(kubeconfigStr, serverAddrNew)

	// Append kubeconfig for new cluster to agent kubeconfig file.
	f, err := os.OpenFile(agentKubeconfig, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("error in OpenFile for agentKubeconfig when creating cluster %s: %v", clusterName, err)
	}
	// O_CREATE's mode only applies to a new file, so tighten the mode of a
	// kubeconfig written 0644 by an older Nova version too.
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("error in Chmod for agentKubeconfig when creating cluster %s: %v", clusterName, err)
	}
	if _, err := f.WriteString(kubeconfigUpdate); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("error in Write for agentKubeconfig when creating cluster %s: %v", clusterName, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("error in Close for agentKubeconfig when creating cluster %s: %v", clusterName, err)
	}

	contextName := "kind-" + cluster.Spec.KubernetesCluster
	klog.Infof("Context name for cluster %s from provider %s: %s", clusterName, cluster.Spec.Provider, contextName)
	return &contextName, nil
}

// Reset non-deleted objects w/schedule status ScheduleApplied or ScheduleDelegated to SchedulePending to signal need for placement on recreated cluster
func resetAppliedSchedules(
	ctx context.Context,
	cpClient *kubernetes.Clientset,
	clusterName string,
) {
	schedNamespace := clusterNamespace(clusterName)
	configMaps, err := cpClient.CoreV1().ConfigMaps(schedNamespace).List(ctx, v1.ListOptions{})
	if err != nil {
		klog.Errorf("Error while getting schedule configMaps: %v", err)
		return
	}
	for _, schedule := range configMaps.Items {
		if schedule.Data == nil || schedule.DeletionTimestamp != nil {
			continue
		}
		status := schedule.Data["status"]
		if status == ScheduleApplied || status == ScheduleDelegated {
			sched := schedule.DeepCopy()
			klog.Infof("Resetting applied schedule object %s/%s to pending", sched.GetNamespace(), sched.GetName())
			sched.Data["status"] = SchedulePending
			_, err := cpClient.CoreV1().ConfigMaps(schedNamespace).Update(ctx, sched, v1.UpdateOptions{})
			if err != nil {
				klog.Errorf("Error resetting applied schedule object %s/%s as pending %v; ignoring",
					sched.GetNamespace(), sched.GetName(), err)
			}
		}
	}
}

// For delete policy, scale cluster up by recreating.
func scaleClusterDeletePolicyUp( //nolint:cyclop
	ctx context.Context,
	cluster *clusterv1alpha1.Cluster,
	jitAgentImageRef *DockerImageRef,
	rescheduleInitialDelay time.Duration,
) error {
	// Recreate cluster
	var workloadClusterContextName *string
	var err error
	switch cluster.Spec.Provider {
	case cloudProviderAWS:
		workloadClusterContextName, err = createWorkloadClusterEKS(ctx, cluster)
	case cloudProviderGCE:
		workloadClusterContextName, err = createWorkloadClusterGKE(ctx, cluster)
	case cloudProviderAZURE:
		workloadClusterContextName, err = createWorkloadClusterAZURE(ctx, cluster)
	case cloudProviderKIND:
		workloadClusterContextName, err = createWorkloadClusterKIND(ctx, cluster, jitAgentImageRef)
	default:
		klog.Infof("Cluster %s from provider %s scale up using delete policy not implemented", cluster.GetName(), cluster.Spec.Provider)
	}
	if err != nil || workloadClusterContextName == nil {
		return err
	}

	agentClientset, err := CreateK8sClientFromPath(agentKubeconfig)
	if err != nil {
		return err
	}

	configLoadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	configLoadingRules.ExplicitPath = "/etc/nova/kubeconfig"
	kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(configLoadingRules, &clientcmd.ConfigOverrides{})
	config, err := kubeConfig.ClientConfig()
	if err != nil {
		return err
	}

	cpClient, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}

	resetAppliedSchedules(ctx, cpClient, cluster.Name)

	namespace := GetClusterAgentNamespace(cluster)
	agentKubeconfigSecret, err := cpClient.CoreV1().Secrets(namespace).Get(
		ctx,
		novaresources.ClusterInitKubeconfigSecretName,
		v1.GetOptions{},
	)
	if err != nil {
		return err
	}
	// (Paweł): Now user has to create elotl namespace manually, as well as copy the init-kubeconfig secret from
	// Nova CP to workload cluster before installing nova agent
	klog.Infof("creating elotl namespace in recreated cluster")
	ns := &corev1.Namespace{
		ObjectMeta: v1.ObjectMeta{Name: namespace},
	}
	_, err = agentClientset.CoreV1().Namespaces().Create(ctx, ns, v1.CreateOptions{})
	if err != nil {
		return err
	}
	workloadClusterSecret := agentKubeconfigSecret.DeepCopy()
	workloadClusterSecret.SetResourceVersion("")
	klog.Infof("copying %s secret to recreated cluster", workloadClusterSecret.GetName())
	_, err = agentClientset.CoreV1().Secrets(workloadClusterSecret.GetNamespace()).Create(ctx, workloadClusterSecret, v1.CreateOptions{})
	if err != nil {
		return err
	}

	if err := ctl.HelmInstallAgent(
		ctx,
		namespace,
		cluster.GetName(),
		jitAgentImageRef.Repository,
		jitAgentImageRef.Tag,
		"",    // imagePullPolicy (default)
		"",    // namespacesExcludeActive (default)
		true,  // orchestrationEnabled (default)
		true,  // reschedulingEnabled (default)
		false, // addNvidiaRuntimeClass (default)
		rescheduleInitialDelay,
		true, // rollbackOnFailure
		*workloadClusterContextName,
		agentKubeconfig,
	); err != nil {
		return fmt.Errorf("error while installing agent in cluster %s: %s", cluster.GetName(), err)
	}
	return nil
}

// For delete policy, scale cluster by deleting or recreating.
func scaleClusterDeletePolicy(
	ctx context.Context,
	cluster *clusterv1alpha1.Cluster,
	scaleDown bool,
	jitAgentImageRef *DockerImageRef,
	rescheduleInitialDelay time.Duration,
) error {
	if scaleDown {
		return scaleClusterDeletePolicyDown(ctx, cluster)
	}
	return scaleClusterDeletePolicyUp(
		ctx,
		cluster,
		jitAgentImageRef,
		rescheduleInitialDelay,
	)
}

func scaleClusterNodegroupAWS(ctx context.Context, cluster *clusterv1alpha1.Cluster, clusterName, ngName, nodes, minNodes, maxNodes, _ string) error {
	if maxNodes == "0" {
		// AWS unmanaged nodegroups allow max=0, managed nodegroups require max>=1.
		// But at any rate, with nodes=0 & min=0, both nodegroup kinds scale to 0 nodes.
		maxNodes = "1"
	}
	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAWS, "scale", "nodegroup", "--cluster", cluster.Spec.KubernetesCluster,
		"--region", cluster.Spec.Region, "--name", ngName, "--nodes", nodes, "--nodes-min", minNodes,
		"--nodes-max", maxNodes)
	output, err := cmd.CombinedOutput()
	if err != nil {
		outputString := string(output)
		if strings.Contains(outputString, "ResourceInUseException") || strings.Contains(outputString, "InvalidRequestException") {
			klog.V(4).Infof("Retry for in use needed while scaling cluster %s nodegroup %s: %s(%s)",
				clusterName, ngName, err, outputString)
			return nil
		} else if strings.Contains(outputString, "TooManyRequestsException") {
			klog.V(4).Infof("Retry for too many requests needed while scaling cluster %s nodegroup %s: %s(%s)",
				clusterName, ngName, err, outputString)
			return nil
		}
		return fmt.Errorf("error while scaling cluster %s nodegroup %s: %s(%s)", clusterName, ngName, err, outputString)
	}
	return nil
}

func scaleClusterNodegroupGKE(ctx context.Context, cluster *clusterv1alpha1.Cluster, clusterName, ngName, nodes, _, _, _ string) error {
	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdGCE, "container", "clusters", "resize", cluster.Spec.KubernetesCluster,
		"--node-pool", ngName, "--num-nodes", nodes, "--zone", cluster.Spec.Zone, "--project",
		os.ExpandEnv("$GCE_PROJECT_ID"), "--quiet")
	output, err := cmd.CombinedOutput()
	if err != nil {
		outputString := string(output)
		if strings.Contains(outputString, "try again") {
			klog.V(4).Infof("Retry needed while scaling cluster %s nodegroup %s: %s(%s)",
				clusterName, ngName, err, string(output))
			return nil
		}
		return fmt.Errorf("error while scaling cluster %s nodegroup %s: %s(%s)", clusterName, ngName, err, string(output))
	}
	return nil
}

func scaleClusterNodegroupAZURE(ctx context.Context, cluster *clusterv1alpha1.Cluster, clusterName, ngName, nodes, _, _, ngType string) error {
	if nodes == "0" && ngType == sysPoolTypeAZURE {
		nodes = "1" // Azure system nodepools cannot be scaled down to 0
	}
	cmdCtx, cancel := context.WithTimeout(ctx, longOperationTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cloudMgmtCmdAZURE, "aks", "nodepool", "scale", "--cluster-name",
		cluster.Spec.KubernetesCluster, "-n", ngName, "--node-count", nodes, "--resource-group",
		cluster.Spec.ResourceGroup)
	output, err := cmd.CombinedOutput()
	if err != nil {
		outputString := string(output)
		if strings.Contains(outputString, "The new node count is the same as the current node count") {
			return nil
		} else if strings.Contains(outputString, "in progress") {
			klog.V(4).Infof("Retry for in use needed while scaling cluster %s nodegroup %s: %s(%s)",
				clusterName, ngName, err, outputString)
			return nil
		}
		return fmt.Errorf("error while scaling cluster %s nodegroup %s: %s(%s)", clusterName, ngName, err, outputString)
	}
	return nil
}

// For suspend policy, perform cloud-specific scaling of specified nodegroup.
func scaleClusterNodegroup(ctx context.Context, cluster *clusterv1alpha1.Cluster, clusterName, ngName, nodes, minNodes, maxNodes, ngType string) error {
	if err := validateNodegroupName(ngName); err != nil {
		return fmt.Errorf("refusing to scale cluster %s nodegroup: %w", clusterName, err)
	}
	switch cluster.Spec.Provider {
	case cloudProviderAWS:
		return scaleClusterNodegroupAWS(ctx, cluster, clusterName, ngName, nodes, minNodes, maxNodes, ngType)
	case cloudProviderGCE:
		return scaleClusterNodegroupGKE(ctx, cluster, clusterName, ngName, nodes, minNodes, maxNodes, ngType)
	case cloudProviderAZURE:
		return scaleClusterNodegroupAZURE(ctx, cluster, clusterName, ngName, nodes, minNodes, maxNodes, ngType)
	default:
		klog.Infof("Not scaling cluster %s nodegroups from provider %s for standby", clusterName, cluster.Spec.Provider)
	}
	return nil
}

// For suspend policy, loop through cloud cluster nodegroups and scale their sizes up or down.
func scaleClusterSuspendPolicy(ctx context.Context, cluster *clusterv1alpha1.Cluster, scaleDown bool) error {
	clusterName := cluster.GetName()
	if cluster.Status.NodeGroupsConfigs != nil {
		nodes := "0"
		minNodes := "0"
		maxNodes := "0"
		for ngName, ngConfig := range cluster.Status.NodeGroupsConfigs {
			if !scaleDown {
				nodes = fmt.Sprint(ngConfig.DesiredCapacity)
				minNodes = fmt.Sprint(ngConfig.MinSize)
				maxNodes = fmt.Sprint(ngConfig.MaxSize)
			}
			err := scaleClusterNodegroup(ctx, cluster, clusterName, ngName, nodes, minNodes, maxNodes,
				ngConfig.NodeGroupType)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// Extract the cloud kubernetes cluster name for use in JIT operations & for display to user.
func ExtractKubernetesCluster(provider string, nodeLabels map[string]string) (string, string) {
	var kubernetesCluster string
	resourceGroup := ""
	switch provider {
	case cloudProviderAWS:
		kubernetesCluster = nodeLabels["alpha.eksctl.io/cluster-name"]
	case cloudProviderGCE:
		nodePool := nodeLabels["cloud.google.com/gke-nodepool"]
		hostName := strings.TrimPrefix(nodeLabels["kubernetes.io/hostname"], "gke-")
		kubernetesCluster = strings.TrimSuffix(hostName[:len(hostName)-14], "-"+nodePool)
	case cloudProviderAZURE:
		// MC_resourceGroupName_clusterName_location (e.g.: MC_anne-resourcegroup_anne-luna_eastus)
		// Note: not supporting use of underscore in resourceGroupName or clusterName
		//  Except: resourceGroupName can be clusterName_group, which is default AKS rg naming
		clusterInfo := nodeLabels["kubernetes.azure.com/cluster"]
		clusterFields := strings.Split(clusterInfo, "_")
		switch {
		case len(clusterFields) == 4:
			kubernetesCluster = clusterFields[2]
			resourceGroup = clusterFields[1]
		case len(clusterFields) == 5 && clusterFields[2] == "group" && clusterFields[1] == clusterFields[3]:
			kubernetesCluster = clusterFields[1]
			resourceGroup = clusterFields[1] + "_" + clusterFields[2]
		default:
			klog.Warningf("Unexpected format for kubernetes.azure.com/cluster: %s, ignoring", clusterInfo)
			kubernetesCluster = ""
		}
	case cloudProviderKIND:
		kubernetesCluster = strings.TrimSuffix(nodeLabels["kubernetes.io/hostname"], "-control-plane")
	default:
		kubernetesCluster = ""
	}
	return kubernetesCluster, resourceGroup
}

// Create a cloud kubernetes cluster name from a Nova cluster name that is based on the cloud context name
func CreateK8sClusterName(clusterName string, clusterToClone clusterv1alpha1.Cluster) string {
	var kubernetesClusterName string
	switch clusterToClone.Spec.Provider {
	case cloudProviderAWS:
		suffix := fmt.Sprintf("-%s-eksctl-io", clusterToClone.Spec.Region)
		kubernetesClusterName = strings.TrimSuffix(clusterName, suffix)
		dashIndex := strings.Index(kubernetesClusterName, "-")
		if dashIndex >= 0 {
			kubernetesClusterName = kubernetesClusterName[dashIndex+1:]
		}
	case cloudProviderGCE:
		gceProjectId := os.ExpandEnv("$GCE_PROJECT_ID")
		prefix := fmt.Sprintf("gke-%s-%s-", gceProjectId, clusterToClone.Spec.Zone)
		kubernetesClusterName = strings.TrimPrefix(clusterName, prefix)
	case cloudProviderKIND:
		prefix := "kind-"
		kubernetesClusterName = strings.TrimPrefix(clusterName, prefix)
	case cloudProviderAZURE:
		kubernetesClusterName = clusterName
	default:
		kubernetesClusterName = clusterName
	}
	maxClusterNameLen := 39 // imposed by GKE; EKS allows more
	if len(kubernetesClusterName) > maxClusterNameLen {
		kubernetesClusterName = kubernetesClusterName[:maxClusterNameLen]
	}
	return kubernetesClusterName
}

func GetCloneClusterName(clusterToClone clusterv1alpha1.Cluster) string {
	// Generate string of 4 random lower-case letters
	var letters = []rune("abcdefghijklmnopqrstuvwxyz")
	b := make([]rune, 4)
	for i := range b {
		b[i] = letters[rand.Intn(len(letters))]
	}
	randPrefix := string(b)

	return generateCloneClusterName(clusterToClone.GetName(), randPrefix, clusterToClone.Spec.Provider, clusterToClone.Spec.KubernetesCluster)
}

// Insert random string at start of K8s clustername portion of novaClusterName
func generateCloneClusterName(novaClusterName string, randPrefix string, provider string, k8sName string) string {
	// Insert random string at start of K8s clustername portion of novaClusterName
	cloneClusterName := ""
	switch provider {
	case cloudProviderAWS, cloudProviderKIND:
		dashIndex := strings.Index(novaClusterName, "-")
		if dashIndex >= 0 {
			cloneClusterName = novaClusterName[:dashIndex+1] + randPrefix + novaClusterName[dashIndex+1:]
		} else {
			klog.Errorf("cluster %s provider %s name in unexpected format in generateCloneClusterName", novaClusterName, provider)
		}
	case cloudProviderGCE:
		k8sClusterNameIndex := len(novaClusterName) - len(k8sName)
		if k8sClusterNameIndex >= 0 {
			cloneClusterName = novaClusterName[:k8sClusterNameIndex] + randPrefix + novaClusterName[k8sClusterNameIndex:]
		} else {
			klog.Errorf("cluster %s provider %s name in unexpected format in generateCloneClusterName", novaClusterName, provider)
		}
	case cloudProviderAZURE:
		cloneClusterName = randPrefix + novaClusterName
	default:
		klog.Errorf("cluster %s unrecognized provider %s in generateCloneClusterName", novaClusterName, provider)
	}
	return cloneClusterName
}
