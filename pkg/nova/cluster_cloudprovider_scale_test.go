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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestExtractKubernetesCluster(t *testing.T) {
	testCases := []struct {
		name                  string
		provider              string
		nodeLabels            map[string]string
		expectedClusterName   string
		expectedResourceGroup string
	}{
		{
			name:                  "AKS cluster no underscore in cluster or resource group name",
			provider:              cloudProviderAZURE,
			nodeLabels:            map[string]string{"kubernetes.azure.com/cluster": "MC_dev-resourcegroup_dev-luna_eastus"},
			expectedClusterName:   "dev-luna",
			expectedResourceGroup: "dev-resourcegroup",
		},
		{
			name:                  "AKS cluster resource group name is cluster name plus _group",
			provider:              cloudProviderAZURE,
			nodeLabels:            map[string]string{"kubernetes.azure.com/cluster": "MC_dev-luna_group_dev-luna_eastus"},
			expectedClusterName:   "dev-luna",
			expectedResourceGroup: "dev-luna_group",
		},
		{
			name:                  "AKS cluster and resource group name have underscores not supported",
			provider:              cloudProviderAZURE,
			nodeLabels:            map[string]string{"kubernetes.azure.com/cluster": "MC_dev_luna_group_dev_luna_eastus"},
			expectedClusterName:   "",
			expectedResourceGroup: "",
		},
		{
			name:                  "EKS cluster name",
			provider:              cloudProviderAWS,
			nodeLabels:            map[string]string{"alpha.eksctl.io/cluster-name": "nova-work1"},
			expectedClusterName:   "nova-work1",
			expectedResourceGroup: "",
		},
		{
			name:                  "GKE cluster name",
			provider:              cloudProviderGCE,
			nodeLabels:            map[string]string{"cloud.google.com/gke-nodepool": "default-pool", "kubernetes.io/hostname": "gke-dev-nova-work1-default-pool-268f4e4b-6k9p"},
			expectedClusterName:   "dev-nova-work1",
			expectedResourceGroup: "",
		},
		{
			name:                  "KIND cluster name",
			provider:              cloudProviderKIND,
			nodeLabels:            map[string]string{"kubernetes.io/hostname": "workload1-control-plane"},
			expectedClusterName:   "workload1",
			expectedResourceGroup: "",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			clusterName, resourceGroup := ExtractKubernetesCluster(testCase.provider, testCase.nodeLabels)
			assert.Equal(t, testCase.expectedClusterName, clusterName)
			assert.Equal(t, testCase.expectedResourceGroup, resourceGroup)
		})
	}
}

func TestRunCloneName(t *testing.T) {
	testCases := []struct {
		name            string
		novaClusterName string
		randPrefix      string
		provider        string
		k8sName         string
		expectedName    string
	}{
		{
			name:            "GCE clone cluster name",
			novaClusterName: "gke-elotl-dev-us-central1-c-dev-nova-work2",
			randPrefix:      "mcxx",
			provider:        cloudProviderGCE,
			k8sName:         "dev-nova-work2",
			expectedName:    "gke-elotl-dev-us-central1-c-mcxxdev-nova-work2",
		},
		{
			name:            "AWS clone cluster name",
			novaClusterName: "dev-dev-del-work2-us-east-2-eksctl-io",
			randPrefix:      "zbxh",
			provider:        cloudProviderAWS,
			k8sName:         "dev-del-work2",
			expectedName:    "dev-zbxhdev-del-work2-us-east-2-eksctl-io",
		},
		{
			name:            "KIND clone cluster name",
			novaClusterName: "kind-workload-2",
			randPrefix:      "wacx",
			provider:        cloudProviderKIND,
			k8sName:         "workload-2",
			expectedName:    "kind-wacxworkload-2",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			cloneName := generateCloneClusterName(testCase.novaClusterName, testCase.randPrefix, testCase.provider, testCase.k8sName)
			assert.Equal(t, testCase.expectedName, cloneName)
		})
	}
}

func TestHostExecuteCurlCmd(t *testing.T) {
	t.Setenv(hostExecuteAuthTokenEnvVar, "secret-token")
	cmd := hostExecuteCurlCmd(context.Background(), "http://example:10000/hostexecute", "echo hi")
	assert.Contains(t, cmd.Path, "curl")
	joinedArgs := strings.Join(cmd.Args, " ")
	assert.NotContains(t, joinedArgs, "secret-token", "token must not appear in curl argv")
	require.NotNil(t, cmd.Stdin)
	buf, readErr := io.ReadAll(cmd.Stdin)
	assert.NoError(t, readErr)
	assert.Equal(t, "Authorization: Bearer secret-token\n", string(buf))

	// A token provisioned from a file often ends in a newline; it is
	// trimmed so the header stays valid and matches the helper's token.
	t.Setenv(hostExecuteAuthTokenEnvVar, "secret-token\n")
	cmd = hostExecuteCurlCmd(context.Background(), "http://example:10000/hostexecute", "echo hi")
	require.NotNil(t, cmd.Stdin)
	buf, readErr = io.ReadAll(cmd.Stdin)
	assert.NoError(t, readErr)
	assert.Equal(t, "Authorization: Bearer secret-token\n", string(buf))

	t.Setenv(hostExecuteAuthTokenEnvVar, "")
	cmd = hostExecuteCurlCmd(context.Background(), "http://example:10000/hostexecute", "echo hi")
	assert.Nil(t, cmd.Stdin)
}

func exitErrWithCode(t *testing.T, code int) error {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("exit %d", code))
	require.NoError(t, cmd.Start())
	return cmd.Wait()
}

const curlStderr401 = "curl: (22) The requested URL returned error: 401\n"

func TestIsHostExecuteAuthErr(t *testing.T) {
	assert.True(t, isHostExecuteAuthErr(exitErrWithCode(t, 22), []byte(curlStderr401)), "exit code 22 with a 401 status is an auth failure")
	assert.False(t, isHostExecuteAuthErr(exitErrWithCode(t, 22), []byte("curl: (22) The requested URL returned error: 400\n")), "other HTTP errors are not auth failures")
	assert.False(t, isHostExecuteAuthErr(exitErrWithCode(t, 22), []byte("curl: (22) The requested URL returned error: 500\n")), "5xx is not an auth failure")
	assert.False(t, isHostExecuteAuthErr(exitErrWithCode(t, 7), []byte("curl: (7) Failed to connect to host\n")), "connect failures are not auth failures")
	assert.False(t, isHostExecuteAuthErr(nil, nil))
	assert.False(t, isHostExecuteAuthErr(assert.AnError, nil))
}

func TestIsHostExecuteHTTPErrWrapped(t *testing.T) {
	// The HTTP check must see through wrapped errors.
	wrapped := fmt.Errorf("curl failed: %w", exitErrWithCode(t, 22))
	assert.True(t, isHostExecuteHTTPErr(wrapped))
	assert.True(t, isHostExecuteAuthErr(wrapped, []byte(curlStderr401)))
}

func TestHostExecuteOutputToErr(t *testing.T) {
	err := hostExecuteOutputToErr("creating", "kind-cluster", exitErrWithCode(t, 22), []byte("unauthorized "), []byte(curlStderr401))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "authentication failed")
	assert.Contains(t, err.Error(), "unauthorized")

	err = hostExecuteOutputToErr("creating", "kind-cluster", exitErrWithCode(t, 22), []byte("cannot read request body "), []byte("curl: (22) The requested URL returned error: 400\n"))
	assert.Error(t, err)
	assert.NotContains(t, err.Error(), "authentication failed")
	assert.Contains(t, err.Error(), "HTTP 400 error")
	assert.Contains(t, err.Error(), "cannot read request body")

	err = hostExecuteOutputToErr("creating", "kind-cluster", exitErrWithCode(t, 7), []byte("some output"), []byte("curl: (7) Failed to connect to host\n"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "exit status 7")
	assert.Contains(t, err.Error(), "some output")

	assert.NoError(t, hostExecuteOutputToErr("creating", "kind-cluster", nil, nil, nil))
}

// getNodegroupConfig and getNodegroupConfigType look up a cluster's saved nodegroup sizes,
// by nodegroup name and by nodegroup type.
func TestGetNodegroupConfig(t *testing.T) {
	cluster := &clusterv1alpha1.Cluster{Status: clusterv1alpha1.ClusterStatus{
		NodeGroupsConfigs: map[string]clusterv1alpha1.NodeGroupConfig{
			"system-pool": {NodeGroupType: "System", DesiredCapacity: 1},
			"gpu-pool":    {NodeGroupType: "User", DesiredCapacity: 2},
		},
	}}

	t.Run("finds a nodegroup by name", func(t *testing.T) {
		config := getNodegroupConfig(cluster, "gpu-pool")

		require.NotNil(t, config)
		assert.Equal(t, int64(2), config.DesiredCapacity)
	})

	t.Run("returns nil for an unknown name", func(t *testing.T) {
		assert.Nil(t, getNodegroupConfig(cluster, "missing"))
	})

	t.Run("finds a nodegroup by type", func(t *testing.T) {
		name, config := getNodegroupConfigType(cluster, "System")

		require.NotNil(t, name)
		assert.Equal(t, "system-pool", *name)
		assert.Equal(t, int64(1), config.DesiredCapacity)
	})

	t.Run("returns nil for an unknown type", func(t *testing.T) {
		name, config := getNodegroupConfigType(cluster, "Spot")

		assert.Nil(t, name)
		assert.Nil(t, config)
	})
}

// getKubeContextForCluster returns the kubectl context of a workload cluster. Only kind and Azure
// are tested: for GCE and AWS it looks the context up by running kubectl.
func TestGetKubeContextForCluster(t *testing.T) {
	cluster := func(provider string) *clusterv1alpha1.Cluster {
		return &clusterv1alpha1.Cluster{Spec: clusterv1alpha1.ClusterSpec{Provider: provider, KubernetesCluster: "workload-1"}}
	}

	assert.Equal(t, "kind-workload-1", getKubeContextForCluster(context.Background(), cluster(cloudProviderKIND)))
	assert.Equal(t, "workload-1", getKubeContextForCluster(context.Background(), cluster(cloudProviderAZURE)))
	assert.Equal(t, "", getKubeContextForCluster(context.Background(), cluster("other")))
}

// CreateK8sClusterName turns a Nova cluster name, which is based on the kubectl context name,
// into the name of the cloud Kubernetes cluster.
func TestCreateK8sClusterName(t *testing.T) {
	clusterToClone := func(provider string) clusterv1alpha1.Cluster {
		return clusterv1alpha1.Cluster{Spec: clusterv1alpha1.ClusterSpec{Provider: provider, Region: "us-east-2", Zone: "us-central1-c"}}
	}

	t.Run("AWS removes the context prefix and suffix", func(t *testing.T) {
		name := CreateK8sClusterName("dev-dev-del-work2-us-east-2-eksctl-io", clusterToClone(cloudProviderAWS))

		assert.Equal(t, "dev-del-work2", name)
	})

	t.Run("GCE removes the project and zone prefix", func(t *testing.T) {
		t.Setenv("GCE_PROJECT_ID", "elotl-dev")

		name := CreateK8sClusterName("gke-elotl-dev-us-central1-c-nova-work2", clusterToClone(cloudProviderGCE))

		assert.Equal(t, "nova-work2", name)
	})

	t.Run("kind removes the kind- prefix", func(t *testing.T) {
		assert.Equal(t, "workload-2", CreateK8sClusterName("kind-workload-2", clusterToClone(cloudProviderKIND)))
	})

	t.Run("Azure keeps the name", func(t *testing.T) {
		assert.Equal(t, "nova-work2", CreateK8sClusterName("nova-work2", clusterToClone(cloudProviderAZURE)))
	})

	t.Run("truncates names to the 39 characters GKE allows", func(t *testing.T) {
		long := strings.Repeat("a", 50)

		assert.Equal(t, strings.Repeat("a", 39), CreateK8sClusterName(long, clusterToClone(cloudProviderAZURE)))
	})
}

// GetCloneClusterName adds four random letters to a cluster name to name its clone. The letters
// are random, so the result is checked against a pattern.
func TestGetCloneClusterName(t *testing.T) {
	t.Run("Azure prefixes the letters", func(t *testing.T) {
		clusterToClone := clusterv1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "nova-work2"},
			Spec:       clusterv1alpha1.ClusterSpec{Provider: cloudProviderAZURE},
		}

		assert.Regexp(t, `^[a-z]{4}nova-work2$`, GetCloneClusterName(clusterToClone))
	})

	t.Run("kind inserts the letters after kind-", func(t *testing.T) {
		clusterToClone := clusterv1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "kind-workload-2"},
			Spec:       clusterv1alpha1.ClusterSpec{Provider: cloudProviderKIND, KubernetesCluster: "workload-2"},
		}

		assert.Regexp(t, `^kind-[a-z]{4}workload-2$`, GetCloneClusterName(clusterToClone))
	})
}

// runHostExecuteCmd must keep curl's stderr separate from its output: curl reports the HTTP status
// on stderr, and that is how an authentication failure is told apart from other errors.
func TestRunHostExecuteCmdSeparatesStdoutAndStderr(t *testing.T) {
	cmd := exec.Command("sh", "-c", "echo result; echo 'curl: (22) error' >&2; exit 22")

	stdout, stderr, err := runHostExecuteCmd(cmd)

	assert.Equal(t, "result\n", string(stdout))
	assert.Equal(t, "curl: (22) error\n", string(stderr))
	assert.True(t, isHostExecuteHTTPErr(err))
}

// fakeEksctl replaces eksctl for the rest of the test with a shell script that prints output,
// exits with exitCode and records its arguments. It returns a function that lists the recorded
// calls, one line of arguments per call, or nil if eksctl was not run.
//
// This works because Nova finds eksctl on PATH; gcloud and az are run by absolute path, so the
// GKE and Azure code cannot be tested this way.
func fakeEksctl(t *testing.T, output string, exitCode int) func() []string {
	t.Helper()
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls")
	outputFile := filepath.Join(dir, "output") // read with cat, so output needs no shell quoting
	require.NoError(t, os.WriteFile(outputFile, []byte(output), 0o600))
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\ncat %q\nexit %d\n", callsFile, outputFile, exitCode)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "eksctl"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() []string {
		data, err := os.ReadFile(callsFile)
		if os.IsNotExist(err) {
			return nil
		}
		require.NoError(t, err)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
}

// awsTestCluster returns EKS cluster "prod" in us-east-2, with one saved nodegroup "ng-1".
func awsTestCluster() *clusterv1alpha1.Cluster {
	return &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "wlc-aws"},
		Spec:       clusterv1alpha1.ClusterSpec{Provider: cloudProviderAWS, KubernetesCluster: "prod", Region: "us-east-2"},
		Status: clusterv1alpha1.ClusterStatus{NodeGroupsConfigs: map[string]clusterv1alpha1.NodeGroupConfig{
			"ng-1": {MinSize: 1, MaxSize: 3, DesiredCapacity: 2},
		}},
	}
}

// GetClusterNodegroups saves an EKS cluster's nodegroup sizes, so that a cluster put in standby
// can later be scaled back to them.
func TestGetClusterNodegroupsAWS(t *testing.T) {
	t.Run("saves the nodegroups reported by eksctl", func(t *testing.T) {
		calls := fakeEksctl(t, `[{"Name":"ng-2","MinSize":1,"MaxSize":5,"DesiredCapacity":4,"InstanceType":"m5.large","Type":"managed"}]`, 0)
		cluster := awsTestCluster()

		require.NoError(t, GetClusterNodegroups(context.Background(), cluster))

		// The saved "ng-1" is replaced by what eksctl reports now.
		assert.Equal(t, map[string]clusterv1alpha1.NodeGroupConfig{
			"ng-2": {MinSize: 1, MaxSize: 5, DesiredCapacity: 4, InstanceType: "m5.large", NodeGroupType: "managed"},
		}, cluster.Status.NodeGroupsConfigs)
		// "eksctl version" checks that eksctl is installed.
		assert.Equal(t, []string{
			"version",
			"get nodegroup --cluster prod --region us-east-2 --output json",
		}, calls())
	})

	t.Run("returns an error when eksctl fails", func(t *testing.T) {
		fakeEksctl(t, "", 1)

		assert.Error(t, GetClusterNodegroups(context.Background(), awsTestCluster()))
	})

	t.Run("returns an error for output that is not JSON", func(t *testing.T) {
		fakeEksctl(t, "not json", 0)

		assert.Error(t, GetClusterNodegroups(context.Background(), awsTestCluster()))
	})
}

// Nodegroups are only saved for cloud clusters; kind clusters have none.
func TestGetClusterNodegroupsIgnoresKind(t *testing.T) {
	cluster := &clusterv1alpha1.Cluster{Spec: clusterv1alpha1.ClusterSpec{
		Provider:          cloudProviderKIND,
		KubernetesCluster: "kind-workload-1",
	}}

	assert.NoError(t, GetClusterNodegroups(context.Background(), cluster))
	assert.Nil(t, cluster.Status.NodeGroupsConfigs)

	cluster.Spec.KubernetesCluster = ""
	assert.Error(t, GetClusterNodegroups(context.Background(), cluster),
		"an empty Kind cluster name is refused like any other JIT spec")
}

// getClusterStatusAWS reads an EKS cluster's status from eksctl, and treats a cluster it cannot
// read as INACTIVE.
func TestGetClusterStatusAWS(t *testing.T) {
	t.Run("returns the status reported by eksctl", func(t *testing.T) {
		calls := fakeEksctl(t, `[{"Name":"prod","Status":"ACTIVE"}]`, 0)

		assert.Equal(t, "ACTIVE", getClusterStatusAWS(context.Background(), awsTestCluster()))
		assert.Equal(t, []string{"get cluster --name prod --region us-east-2 --output json -v 2"}, calls())
	})

	t.Run("returns INACTIVE when the cluster is not found", func(t *testing.T) {
		fakeEksctl(t, "", 1)

		assert.Equal(t, inactiveStatus, getClusterStatusAWS(context.Background(), awsTestCluster()))
	})

	t.Run("returns INACTIVE for output that is not JSON", func(t *testing.T) {
		fakeEksctl(t, "not json", 0)

		assert.Equal(t, inactiveStatus, getClusterStatusAWS(context.Background(), awsTestCluster()))
	})
}

// With the suspend policy, a cluster in standby keeps existing but its nodegroups are scaled to
// zero; on resume they are scaled back to their saved sizes.
func TestScaleClusterSuspendPolicyAWS(t *testing.T) {
	// standby and resume call ScaleCluster with the suspend policy (delInStandby=false).
	standby := func(cluster *clusterv1alpha1.Cluster) error {
		return ScaleCluster(context.Background(), cluster, true, false, nil, 0)
	}
	resume := func(cluster *clusterv1alpha1.Cluster) error {
		return ScaleCluster(context.Background(), cluster, false, false, nil, 0)
	}

	t.Run("standby scales nodegroups to zero", func(t *testing.T) {
		calls := fakeEksctl(t, "", 0)

		require.NoError(t, standby(awsTestCluster()))

		// --nodes-max is 1, not 0: AWS managed nodegroups need a maximum of at least 1.
		assert.Equal(t, []string{
			"scale nodegroup --cluster prod --region us-east-2 --name ng-1 --nodes 0 --nodes-min 0 --nodes-max 1",
		}, calls())
	})

	t.Run("resume restores the saved sizes", func(t *testing.T) {
		calls := fakeEksctl(t, "", 0)

		require.NoError(t, resume(awsTestCluster()))

		assert.Equal(t, []string{
			"scale nodegroup --cluster prod --region us-east-2 --name ng-1 --nodes 2 --nodes-min 1 --nodes-max 3",
		}, calls())
	})

	// Nova scales again on its next pass, so these errors are not returned.
	t.Run("ignores a busy nodegroup", func(t *testing.T) {
		fakeEksctl(t, "ResourceInUseException: nodegroup is being updated", 1)

		assert.NoError(t, standby(awsTestCluster()))
	})

	t.Run("ignores throttling", func(t *testing.T) {
		fakeEksctl(t, "TooManyRequestsException: rate exceeded", 1)

		assert.NoError(t, standby(awsTestCluster()))
	})

	t.Run("returns other eksctl errors", func(t *testing.T) {
		fakeEksctl(t, "AccessDeniedException", 1)

		assert.ErrorContains(t, standby(awsTestCluster()), "error while scaling cluster wlc-aws nodegroup ng-1")
	})

	t.Run("does nothing without saved nodegroups", func(t *testing.T) {
		calls := fakeEksctl(t, "", 0)
		cluster := awsTestCluster()
		cluster.Status.NodeGroupsConfigs = nil

		require.NoError(t, standby(cluster))

		assert.Empty(t, calls())
	})
}

func TestGkeAcceleratorArgs(t *testing.T) {
	tests := []struct {
		name       string
		accelType  string
		accelCount string
		expected   []string
	}{
		{
			name:       "no accelerator type",
			accelType:  "",
			accelCount: "",
			expected:   nil,
		},
		{
			name:       "accelerator type with count",
			accelType:  "nvidia-tesla-t4",
			accelCount: "2",
			expected:   []string{"--accelerator", "type=nvidia-tesla-t4,count=2"},
		},
		{
			name:       "accelerator type without count",
			accelType:  "nvidia-tesla-t4",
			accelCount: "",
			expected:   []string{"--accelerator", "type=nvidia-tesla-t4,count="},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, gkeAcceleratorArgs(tt.accelType, tt.accelCount))
		})
	}
}

// gkeTestCluster returns GCE cluster "prod" in us-central1-a without saved nodegroups.
func gkeTestCluster() *clusterv1alpha1.Cluster {
	return &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "wlc-gke"},
		Spec: clusterv1alpha1.ClusterSpec{
			Provider:          cloudProviderGCE,
			KubernetesCluster: "prod",
			Zone:              "us-central1-a",
			KubernetesVersion: "1.31",
		},
	}
}

func TestGkeArgumentBuilders(t *testing.T) {
	const project = "test-project"

	t.Run("cluster create uses fallback pool without saved config", func(t *testing.T) {
		assert.Equal(t, []string{
			"container", "clusters", "create", "prod",
			"--zone", "us-central1-a",
			"--machine-type", "e2-medium",
			"--num-nodes", "1",
			"--project", project,
			"--cluster-version", "1.31",
			"--format", "json", "--quiet",
		}, gkeClusterCreateArgs(gkeTestCluster(), project, nil))
	})

	t.Run("cluster create sizes the pool from the saved config", func(t *testing.T) {
		ngConfig := &clusterv1alpha1.NodeGroupConfig{
			DesiredCapacity: 3,
			InstanceType:    "n2-standard-4",
			AccelType:       "nvidia-tesla-t4",
			AccelCount:      "1",
		}

		assert.Equal(t, []string{
			"container", "clusters", "create", "prod",
			"--zone", "us-central1-a",
			"--machine-type", "n2-standard-4",
			"--num-nodes", "3",
			"--project", project,
			"--cluster-version", "1.31",
			"--accelerator", "type=nvidia-tesla-t4,count=1",
			"--format", "json", "--quiet",
		}, gkeClusterCreateArgs(gkeTestCluster(), project, ngConfig))
	})

	t.Run("node pool create includes the accelerator only when configured", func(t *testing.T) {
		plain := clusterv1alpha1.NodeGroupConfig{DesiredCapacity: 2, InstanceType: "n2-standard-4"}
		assert.Equal(t, []string{
			"container", "node-pools", "create", "ng-1",
			"--cluster", "prod",
			"--zone", "us-central1-a",
			"--machine-type", "n2-standard-4",
			"--num-nodes", "2",
			"--project", project,
			"--format", "json", "--quiet",
		}, gkeNodePoolCreateArgs(gkeTestCluster(), project, "ng-1", &plain))

		accelerated := clusterv1alpha1.NodeGroupConfig{
			DesiredCapacity: 2,
			InstanceType:    "n2-standard-4",
			AccelType:       "nvidia-tesla-t4",
			AccelCount:      "2",
		}
		assert.Equal(t, []string{
			"container", "node-pools", "create", "ng-1",
			"--cluster", "prod",
			"--zone", "us-central1-a",
			"--machine-type", "n2-standard-4",
			"--num-nodes", "2",
			"--project", project,
			"--accelerator", "type=nvidia-tesla-t4,count=2",
			"--format", "json", "--quiet",
		}, gkeNodePoolCreateArgs(gkeTestCluster(), project, "ng-1", &accelerated))
	})

	t.Run("node pool delete targets the named pool", func(t *testing.T) {
		assert.Equal(t, []string{
			"container", "node-pools", "delete", "default-pool",
			"--cluster", "prod",
			"--zone", "us-central1-a",
			"--project", project,
			"--format", "json", "--quiet",
		}, gkeNodePoolDeleteArgs(gkeTestCluster(), project, "default-pool"))
	})
}

func TestGkeUsesAccelerator(t *testing.T) {
	tests := []struct {
		name      string
		nodePools map[string]clusterv1alpha1.NodeGroupConfig
		expected  bool
	}{
		{
			name:      "no node pools",
			nodePools: nil,
			expected:  false,
		},
		{
			name: "default pool requests an accelerator",
			nodePools: map[string]clusterv1alpha1.NodeGroupConfig{
				"default-pool": {AccelType: "nvidia-tesla-t4", AccelCount: "1"},
			},
			expected: true,
		},
		{
			name: "additional pool requests an accelerator",
			nodePools: map[string]clusterv1alpha1.NodeGroupConfig{
				"default-pool": {},
				"ng-gpu":       {AccelType: "nvidia-tesla-t4", AccelCount: "1"},
			},
			expected: true,
		},
		{
			name: "no pool requests an accelerator",
			nodePools: map[string]clusterv1alpha1.NodeGroupConfig{
				"default-pool": {},
				"ng-1":         {},
			},
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := gkeTestCluster()
			cluster.Status.NodeGroupsConfigs = tt.nodePools
			assert.Equal(t, tt.expected, gkeUsesAccelerator(cluster))
		})
	}
}
