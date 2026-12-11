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
	"net/netip"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
)

//go:embed nova-scheduler.tgz
var schedulerChartArchive embed.FS

// HelmInstallScheduler installs the Nova Scheduler and its dependencies (etcd, apiserver, etc.) via Helm.
func HelmInstallScheduler(
	ctx context.Context,
	namespace string,
	endpoints []string,
	nodePort int32,
	dockerCreate bool,
	dockerUsername string,
	dockerPassword string,
	schedulerImageRepo string,
	schedulerImageTag string,
	schedulerImagePullPolicy corev1.PullPolicy,
	agentImageRepo string,
	agentImageTag string,
	agentImagePullPolicy corev1.PullPolicy,
	schedulerValues map[string]any,
	rollbackOnFailure bool,
	kubeContext string,
) error {
	klog.V(2).Infof("Installing Nova Scheduler with Helm")

	const chartName = "nova-scheduler"
	archiveFile, err := schedulerChartArchive.ReadFile(chartName + ".tgz")
	if err != nil {
		return fmt.Errorf("failed to read %s from embedded data", chartName+".tgz")
	}

	var ipEndpoints []string
	var dnsEndpoints []string
	for _, ep := range endpoints {
		ep = strings.TrimSpace(ep)
		if ep == "" {
			continue
		}
		if addr, err := netip.ParseAddr(ep); err == nil {
			ipEndpoints = append(ipEndpoints, addr.String())
		} else {
			dnsEndpoints = append(dnsEndpoints, ep)
		}
	}

	serviceVals := map[string]interface{}{}
	if nodePort != 0 {
		serviceVals["nodePort"] = nodePort
	}

	schedulerVals := map[string]any{
		"enabled": true,
		"image": map[string]any{
			"repository": schedulerImageRepo,
			"tag":        schedulerImageTag,
			"pullPolicy": string(schedulerImagePullPolicy),
		},
		"agent": map[string]any{
			"image": map[string]any{
				"repository": agentImageRepo,
				"tag":        agentImageTag,
				"pullPolicy": string(agentImagePullPolicy),
			},
		},
	}
	for k, v := range schedulerValues {
		schedulerVals[k] = v
	}

	vals := map[string]interface{}{
		"apiserver": map[string]interface{}{
			"ipEndpoints":  ipEndpoints,
			"dnsEndpoints": dnsEndpoints,
			"service":      serviceVals,
		},
		"imagePullSecret": map[string]interface{}{
			"create":   dockerCreate,
			"username": dockerUsername,
			"password": dockerPassword,
		},
		"scheduler": schedulerVals,
	}

	installer := NewHelmInstaller(
		namespace,
		chartName,
		chartName,
		kubeContext,
		"",
		archiveFile,
		rollbackOnFailure,
	)

	return installer.Install(ctx, vals)
}

func HelmUninstallScheduler(ctx context.Context, namespace, kubeContext, kubeConfigPath string) error {
	klog.V(2).Infof("Uninstalling Nova Scheduler with Helm")

	const chartName = "nova-scheduler"
	installer := NewHelmInstaller(
		namespace,
		chartName,
		chartName,
		kubeContext,
		kubeConfigPath,
		nil,
		true,
	)
	return installer.Uninstall(ctx)
}
