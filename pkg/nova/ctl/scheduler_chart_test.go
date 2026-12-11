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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/loader"
	"helm.sh/helm/v4/pkg/engine"
	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

// renderSchedulerDeployment renders the embedded nova-scheduler chart with values and returns the first container of
// the Deployment in template.
func renderSchedulerDeployment(t *testing.T, values map[string]any, template string) (image string, command []string) {
	t.Helper()
	deployment := renderDeployment(t, values, template)
	container := deployment.Spec.Template.Spec.Containers[0]
	return container.Image, container.Command
}

func renderDeployment(t *testing.T, values map[string]any, template string) *appsv1.Deployment {
	t.Helper()
	archive, err := schedulerChartArchive.ReadFile("nova-scheduler.tgz")
	require.NoError(t, err)
	chrt, err := loader.LoadArchive(bytes.NewReader(archive))
	require.NoError(t, err)
	renderValues, err := util.ToRenderValues(chrt, values,
		common.ReleaseOptions{Name: "nova-scheduler", Namespace: "elotl", IsInstall: true}, nil)
	require.NoError(t, err)
	rendered, err := engine.Render(chrt, renderValues)
	require.NoError(t, err)

	manifest, ok := rendered["nova-scheduler/templates/"+template]
	require.True(t, ok, "template %s not rendered", template)
	deployment := &appsv1.Deployment{}
	require.NoError(t, yaml.Unmarshal([]byte(manifest), deployment))
	return deployment
}

func renderSchedulerChartError(t *testing.T, values map[string]any) error {
	t.Helper()
	archive, err := schedulerChartArchive.ReadFile("nova-scheduler.tgz")
	require.NoError(t, err)
	chrt, err := loader.LoadArchive(bytes.NewReader(archive))
	require.NoError(t, err)
	renderValues, err := util.ToRenderValues(chrt, values, common.ReleaseOptions{Name: "nova-scheduler", Namespace: "elotl"}, nil)
	require.NoError(t, err)
	_, err = engine.Render(chrt, renderValues)
	return err
}

func workloadAwareSchedulingValues(was map[string]any) map[string]any {
	return map[string]any{"scheduler": map[string]any{"workloadAwareScheduling": was}}
}

func TestSchedulerChartWorkloadAwareScheduling(t *testing.T) {
	const apiserver, controllerManager = "apiserver-deployment.yaml", "kube-controller-manager-deployment.yaml"

	t.Run("disabled by default", func(t *testing.T) {
		image, command := renderSchedulerDeployment(t, nil, apiserver)
		assert.NotContains(t, image, "v1.37.0")
		assert.Contains(t, command, "--runtime-config=")
		assert.NotContains(t, command, "--feature-gates=GenericWorkload=true")

		_, command = renderSchedulerDeployment(t, nil, controllerManager)
		assert.Contains(t, command, "--controllers=garbagecollector,namespace,serviceaccount-token,ttl-after-finished")
		for _, arg := range command {
			assert.NotContains(t, arg, "--feature-gates")
		}
	})

	t.Run("enabled", func(t *testing.T) {
		values := workloadAwareSchedulingValues(map[string]any{"enabled": true})
		image, command := renderSchedulerDeployment(t, values, apiserver)
		assert.Equal(t, "registry.k8s.io/kube-apiserver:v1.37.0", image)
		assert.Contains(t, command, "--runtime-config=scheduling.k8s.io/v1beta1=true")
		assert.Contains(t, command, "--feature-gates=GenericWorkload=true")

		image, command = renderSchedulerDeployment(t, values, controllerManager)
		assert.Equal(t, "registry.k8s.io/kube-controller-manager:v1.37.0", image)
		assert.Contains(t, command,
			"--controllers=garbagecollector,namespace,serviceaccount-token,ttl-after-finished,podgroup-protection-controller")
		assert.Contains(t, command, "--feature-gates=GenericWorkload=true")
	})

	t.Run("overrides keep the other defaults", func(t *testing.T) {
		values := workloadAwareSchedulingValues(map[string]any{
			"enabled":              true,
			"minKubernetesVersion": "v1.38.1",
			"featureGates":         "GenericWorkload=true,WorkloadWithJob=true",
		})
		image, command := renderSchedulerDeployment(t, values, apiserver)
		assert.Equal(t, "registry.k8s.io/kube-apiserver:v1.38.1", image)
		assert.Contains(t, command, "--runtime-config=scheduling.k8s.io/v1beta1=true")
		assert.Contains(t, command, "--feature-gates=GenericWorkload=true,WorkloadWithJob=true")
	})

	t.Run("newer image tags are kept, never downgraded", func(t *testing.T) {
		values := workloadAwareSchedulingValues(map[string]any{"enabled": true})
		values["apiserver"] = map[string]any{"image": map[string]any{"tag": "v1.38.2"}}
		values["controllerManager"] = map[string]any{"image": map[string]any{"tag": "v1.39.0"}}
		image, _ := renderSchedulerDeployment(t, values, apiserver)
		assert.Equal(t, "registry.k8s.io/kube-apiserver:v1.38.2", image)
		image, _ = renderSchedulerDeployment(t, values, controllerManager)
		assert.Equal(t, "registry.k8s.io/kube-controller-manager:v1.39.0", image)
	})

	t.Run("invalid versions are rejected", func(t *testing.T) {
		for name, values := range map[string]map[string]any{
			"minimum without the beta APIs": workloadAwareSchedulingValues(map[string]any{
				"enabled": true, "minKubernetesVersion": "v1.36.4"}),
			"minimum not a version": workloadAwareSchedulingValues(map[string]any{
				"enabled": true, "minKubernetesVersion": "latest"}),
			"image tag not a version": func() map[string]any {
				v := workloadAwareSchedulingValues(map[string]any{"enabled": true})
				v["apiserver"] = map[string]any{"image": map[string]any{"tag": "latest"}}
				return v
			}(),
		} {
			err := renderSchedulerChartError(t, values)
			require.Error(t, err, name)
			assert.Contains(t, err.Error(), "scheduler.workloadAwareScheduling", name)
		}
	})

	t.Run("nova-scheduler restarts when the settings change", func(t *testing.T) {
		const schedulerTemplate = "nova-scheduler-deployment.yaml"
		const annotation = "nova.elotl.co/workload-aware-scheduling-checksum"
		checksum := func(values map[string]any) string {
			return renderDeployment(t, values, schedulerTemplate).Spec.Template.Annotations[annotation]
		}
		assert.Empty(t, checksum(nil), "disabled leaves the scheduler's pod template unchanged")
		command := renderDeployment(t, workloadAwareSchedulingValues(map[string]any{"enabled": true}), schedulerTemplate).
			Spec.Template.Spec.Containers[0].Command
		assert.Contains(t, command[len(command)-1], "--workload-aware-scheduling=true",
			"nova-scheduler waits for the APIs, as it may start before the API server serves them")
		enabled := checksum(workloadAwareSchedulingValues(map[string]any{"enabled": true}))
		assert.NotEmpty(t, enabled)
		assert.NotEqual(t, enabled, checksum(workloadAwareSchedulingValues(map[string]any{
			"enabled": true, "featureGates": "GenericWorkload=true,WorkloadWithJob=true"})))
	})
}
