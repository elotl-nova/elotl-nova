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
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/release"
	"k8s.io/klog/v2"
)

// HelmInstaller provides common Helm installation functionality.
type HelmInstaller struct {
	namespace         string
	releaseName       string
	chartArchive      []byte
	chartName         string
	rollbackOnFailure bool
	kubeContext       string
	kubeConfigPath    string
}

// NewHelmInstaller creates a new Helm installer for a given chart.
func NewHelmInstaller(
	namespace,
	releaseName,
	chartName,
	kubeContext,
	kubeConfigPath string,
	chartArchive []byte,
	rollbackOnFailure bool,
) *HelmInstaller {
	return &HelmInstaller{
		namespace:         namespace,
		releaseName:       releaseName,
		chartArchive:      chartArchive,
		chartName:         chartName,
		rollbackOnFailure: rollbackOnFailure,
		kubeContext:       kubeContext,
		kubeConfigPath:    kubeConfigPath,
	}
}

// resolvedKubeConfigPath returns the explicit kubeconfig path if set, otherwise
// falls back to the KUBECONFIG environment variable.
func (h *HelmInstaller) resolvedKubeConfigPath() string {
	if h.kubeConfigPath != "" {
		return h.kubeConfigPath
	}
	return helmKubeConfig()
}

// Helm's KubeConfig field is a single path and does not support the
// colon-separated multi-file KUBECONFIG convention.
func helmKubeConfig() string {
	if kubeconfig := os.Getenv("KUBECONFIG"); kubeconfig != "" {
		if strings.Contains(kubeconfig, ":") {
			first, _, _ := strings.Cut(kubeconfig, ":")
			klog.Warningf(
				"KUBECONFIG contains multiple files (%s); Helm only supports a single path. Using the first file: %s",
				kubeconfig,
				first,
			)
			return first
		}
		return kubeconfig
	}
	return ""
}

// newActionConfig builds a Helm action.Configuration wired to the installer's
// namespace, kube context, and kubeconfig. HELM_DRIVER is honored from env.
func (h *HelmInstaller) newActionConfig() (*action.Configuration, error) {
	settings := cli.New()
	settings.SetNamespace(h.namespace)
	settings.KubeConfig = h.resolvedKubeConfigPath()
	settings.KubeContext = h.kubeContext

	actionConfig := new(action.Configuration)
	if err := actionConfig.Init(
		settings.RESTClientGetter(),
		h.namespace,
		os.Getenv("HELM_DRIVER"),
	); err != nil {
		return nil, fmt.Errorf("failed to initialize Helm action config: %w", err)
	}
	return actionConfig, nil
}

// Install installs a Helm chart with the given values.
func (h *HelmInstaller) Install(ctx context.Context, values map[string]interface{}) error {
	klog.V(2).Infof("Installing Helm chart %s with release %s", h.chartName, h.releaseName)

	actionConfig, err := h.newActionConfig()
	if err != nil {
		return err
	}

	client := action.NewInstall(actionConfig)
	client.Namespace = h.namespace
	client.ReleaseName = h.releaseName
	client.RollbackOnFailure = h.rollbackOnFailure
	client.CreateNamespace = true
	client.WaitStrategy = kube.StatusWatcherStrategy
	client.Timeout = 5 * time.Minute

	chart, err := loader.LoadArchive(bytes.NewBuffer(h.chartArchive))
	if err != nil {
		return fmt.Errorf("failed to load Helm chart: %w", err)
	}

	releaser, err := client.RunWithContext(ctx, chart, values)
	if err != nil {
		return fmt.Errorf("failed to install Helm chart: %w", err)
	}

	acc, err := release.NewAccessor(releaser)
	if err != nil {
		return fmt.Errorf("can't get release accessor: %s", err)
	}

	klog.V(2).Infof("Successfully installed Helm release: %s", acc.Name())
	return nil
}

// Uninstall uninstalls a Helm release.
func (h *HelmInstaller) Uninstall(ctx context.Context) error {
	klog.V(2).Infof("Uninstalling Helm release %s from namespace %s", h.releaseName, h.namespace)

	actionConfig, err := h.newActionConfig()
	if err != nil {
		return err
	}

	client := action.NewUninstall(actionConfig)
	client.IgnoreNotFound = true
	client.WaitStrategy = kube.StatusWatcherStrategy
	client.Timeout = 5 * time.Minute

	if _, err := client.Run(h.releaseName); err != nil {
		return fmt.Errorf("failed to uninstall Helm release: %w", err)
	}

	klog.V(2).Infof("Successfully uninstalled Helm release: %s", h.releaseName)
	return nil
}
