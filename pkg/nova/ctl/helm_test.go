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
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHelmKubeConfig(t *testing.T) {
	origKubeconfig := os.Getenv("KUBECONFIG")
	defer func() {
		if origKubeconfig == "" {
			assert.NoError(t, os.Unsetenv("KUBECONFIG"))
		} else {
			assert.NoError(t, os.Setenv("KUBECONFIG", origKubeconfig))
		}
	}()

	tests := []struct {
		name     string
		envValue string
		want     string
	}{
		{
			name:     "empty KUBECONFIG",
			envValue: "",
			want:     "",
		},
		{
			name:     "single file KUBECONFIG",
			envValue: "/home/user/.kube/config",
			want:     "/home/user/.kube/config",
		},
		{
			name:     "multiple files KUBECONFIG",
			envValue: "/home/user/.kube/config:/home/user/.nova/nova/nova-kubeconfig",
			want:     "/home/user/.kube/config",
		},
		{
			name:     "three files KUBECONFIG",
			envValue: "/a:/b:/c",
			want:     "/a",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envValue == "" {
				assert.NoError(t, os.Unsetenv("KUBECONFIG"))
			} else {
				assert.NoError(t, os.Setenv("KUBECONFIG", tt.envValue))
			}
			got := helmKubeConfig()
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolvedKubeConfigPath(t *testing.T) {
	t.Run("uses the explicit path", func(t *testing.T) {
		t.Setenv("KUBECONFIG", "/env/config")
		h := NewHelmInstaller("elotl", "nova-scheduler", "scheduler", "", "/explicit/config", nil, false)

		assert.Equal(t, "/explicit/config", h.resolvedKubeConfigPath())
	})

	t.Run("falls back to the first KUBECONFIG file", func(t *testing.T) {
		t.Setenv("KUBECONFIG", "/env/a:/env/b")
		h := NewHelmInstaller("elotl", "nova-scheduler", "scheduler", "", "", nil, false)

		assert.Equal(t, "/env/a", h.resolvedKubeConfigPath())
	})
}

func TestHelmInstallRejectsInvalidChart(t *testing.T) {
	// The chart is loaded before any cluster is contacted, so no kubeconfig is needed.
	t.Setenv("KUBECONFIG", "/does/not/exist")
	h := NewHelmInstaller("elotl", "nova-scheduler", "scheduler", "", "", []byte("not a chart archive"), false)

	err := h.Install(context.Background(), nil)

	assert.ErrorContains(t, err, "failed to load Helm chart")
}
