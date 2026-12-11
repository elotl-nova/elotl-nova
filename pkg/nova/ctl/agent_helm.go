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

package ctl

import (
	"context"
	"embed"
	"fmt"
	"os"
	"time"

	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

//go:embed nova-agent.tgz
var agentChartArchive embed.FS

func HelmInstallAgent(
	ctx context.Context,
	namespace,
	clusterName,
	dockerImageRepository,
	dockerImageTag,
	imagePullPolicy,
	namespacesExcludeActive string,
	orchestrationEnabled bool,
	reschedulingEnabled bool,
	addNvidiaRuntimeClass bool,
	rescheduleInitialDelay time.Duration,
	rollbackOnFailure bool,
	kubeContext,
	kubeConfigPath string,
) error {
	klog.V(2).Infof("Installing Nova Agent with Helm")

	const chartName = "nova-agent"
	archiveFile, err := agentChartArchive.ReadFile(chartName + ".tgz")
	if err != nil {
		return fmt.Errorf("failed to read %s from embedded data", chartName+".tgz")
	}

	installer := NewHelmInstaller(
		namespace,
		chartName,
		chartName,
		kubeContext,
		kubeConfigPath,
		archiveFile,
		rollbackOnFailure,
	)

	dockerCreate, dockerUsername, dockerPassword := GetDockerCredentials()
	values := map[string]interface{}{
		"clusterName":             clusterName,
		"controlPlaneNamespace":   namespace,
		"namespacesExcludeActive": namespacesExcludeActive,
		"orchestrationEnabled":    orchestrationEnabled,
		"reschedulingEnabled":     reschedulingEnabled,
		"addNvidiaRuntimeClass":   addNvidiaRuntimeClass,
		"image": map[string]interface{}{
			"repository": dockerImageRepository,
			"tag":        dockerImageTag,
			"pullPolicy": imagePullPolicy,
		},
		"controlPlaneKubeconfig": map[string]interface{}{
			"create": false, // Secret is created separately
		},
		"imagePullSecrets": map[string]interface{}{
			"create":   dockerCreate,
			"username": dockerUsername,
			"password": dockerPassword,
		},
	}
	if rescheduleInitialDelay > 0 {
		values["rescheduleInitialDelay"] = rescheduleInitialDelay.String()
	}
	// e2e/profiling only: enables the agent pprof server when set.
	if pprofAddr := os.Getenv("NOVA_AGENT_PPROF_ADDR"); pprofAddr != "" {
		values["pprofAddr"] = pprofAddr
	}

	return installer.Install(ctx, values)
}

func HelmUninstallAgent(ctx context.Context, namespace, kubeContext, kubeConfigPath string) error {
	klog.V(2).Infof("Uninstalling Nova Agent with Helm")

	const chartName = "nova-agent"
	installer := NewHelmInstaller(
		namespace,
		chartName,
		chartName,
		kubeContext,
		kubeConfigPath,
		nil, // archive not needed for uninstall
		true,
	)
	return installer.Uninstall(ctx)
}

// DeleteAgentCRDFromCP deletes the Cluster CR representing a workload
// cluster from the Nova control plane.
func DeleteAgentCRDFromCP(
	ctx context.Context, crdClient elotlclientset.Interface, clusterName string,
) error {
	err := crdClient.ClusterV1alpha1().Clusters().Delete(
		ctx, clusterName, metav1.DeleteOptions{},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
