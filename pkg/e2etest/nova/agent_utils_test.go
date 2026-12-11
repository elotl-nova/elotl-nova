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
	"testing"

	"github.com/stretchr/testify/require"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

func ShutDownAgent(t *testing.T, workloadClusterClient *kubernetes.Clientset) {
	_, err := workloadClusterClient.AppsV1().Deployments("elotl").UpdateScale(context.Background(), "nova-agent", &autoscalingv1.Scale{
		ObjectMeta: metav1.ObjectMeta{Name: "nova-agent", Namespace: "elotl"},
		Spec: autoscalingv1.ScaleSpec{
			Replicas: 0,
		},
	}, metav1.UpdateOptions{})
	require.NoError(t, err, "cannot shutdown agent")
}

func RestartAgent(t *testing.T, workloadClusterClient *kubernetes.Clientset) {
	_, err := workloadClusterClient.AppsV1().Deployments("elotl").UpdateScale(context.Background(), "nova-agent", &autoscalingv1.Scale{
		ObjectMeta: metav1.ObjectMeta{Name: "nova-agent", Namespace: "elotl"},
		Spec: autoscalingv1.ScaleSpec{
			Replicas: 1,
		},
	}, metav1.UpdateOptions{})
	require.NoError(t, err, "cannot restart agent")
}
