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
	"os"
	"testing"
	"time"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

func patchSchedulerForJIT(
	t *testing.T,
	ctx context.Context,
	client *kubernetes.Clientset,
	extraArgs string,
	envVars ...corev1.EnvVar,
) {
	imageTag := os.Getenv("IMAGE_TAG")
	require.NotEmpty(t, imageTag, "IMAGE_TAG environment variable must be set")
	// Set by the test scripts from NOVA_IMAGE_REGISTRY in the Makefile.
	agentImageRepo := os.Getenv("AGENT_IMAGE_REPO")
	if agentImageRepo == "" {
		agentImageRepo = "elotl/nova-agent-dev"
	}

	deploy, err := client.AppsV1().Deployments("elotl").Get(
		ctx, "nova-scheduler", metav1.GetOptions{},
	)
	require.NoError(t, err)

	for i := range deploy.Spec.Template.Spec.Containers {
		c := &deploy.Spec.Template.Spec.Containers[i]
		if c.Name == "scheduler" {
			cmd := fmt.Sprintf(
				"cp /etc/nova-config/kubeconfig /etc/nova/kubeconfig && "+
					"/nova-scheduler --v=3 --rbac-controller-enabled "+
					"--luna-management-enabled "+
					"--agent-image-repo=%s --agent-image-tag=%s "+
					"--standby-clusters=true --idle-enter-standby-secs=90s%s",
				agentImageRepo,
				imageTag,
				extraArgs,
			)
			c.Command = []string{"/bin/bash", "-c", cmd}
			c.Args = nil

			for _, ev := range envVars {
				found := false
				for j := range c.Env {
					if c.Env[j].Name == ev.Name {
						c.Env[j].Value = ev.Value
						found = true
						break
					}
				}
				if !found {
					c.Env = append(c.Env, ev)
				}
			}
			break
		}
	}

	_, err = client.AppsV1().Deployments("elotl").Update(
		ctx, deploy, metav1.UpdateOptions{},
	)
	require.NoError(t, err)

	t.Log("waiting for patched nova-scheduler deployment to roll out...")
	require.NoError(
		t,
		e2etest.WaitForDeploymentRunning(
			ctx, t, client, "elotl", "nova-scheduler", 1, 2*time.Minute,
		),
	)
}
