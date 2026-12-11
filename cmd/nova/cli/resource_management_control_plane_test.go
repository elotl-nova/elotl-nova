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

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSchedulerValuesFromEnv_WorkloadAwareScheduling(t *testing.T) {
	t.Run("unset leaves the chart defaults", func(t *testing.T) {
		assert.NotContains(t, schedulerValuesFromEnv("", ""), "workloadAwareScheduling")
	})
	t.Run("set values override only their own defaults", func(t *testing.T) {
		t.Setenv("NOVA_WORKLOAD_AWARE_SCHEDULING", "true")
		t.Setenv("NOVA_WORKLOAD_AWARE_SCHEDULING_FEATURE_GATES", "GenericWorkload=true,WorkloadWithJob=true")
		assert.Equal(t, map[string]any{
			"enabled":      true,
			"featureGates": "GenericWorkload=true,WorkloadWithJob=true",
		}, schedulerValuesFromEnv("", "")["workloadAwareScheduling"])
	})
	t.Run("all values", func(t *testing.T) {
		t.Setenv("NOVA_WORKLOAD_AWARE_SCHEDULING", "false")
		t.Setenv("NOVA_WORKLOAD_AWARE_SCHEDULING_MIN_K8S_VERSION", "v1.38.0")
		t.Setenv("NOVA_WORKLOAD_AWARE_SCHEDULING_FEATURE_GATES", "GenericWorkload=true")
		t.Setenv("NOVA_WORKLOAD_AWARE_SCHEDULING_RUNTIME_CONFIG", "scheduling.k8s.io/v1=true")
		assert.Equal(t, map[string]any{
			"enabled":              false,
			"minKubernetesVersion": "v1.38.0",
			"featureGates":         "GenericWorkload=true",
			"runtimeConfig":        "scheduling.k8s.io/v1=true",
		}, schedulerValuesFromEnv("", "")["workloadAwareScheduling"])
	})
}
