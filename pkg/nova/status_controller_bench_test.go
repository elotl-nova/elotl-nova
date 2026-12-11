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
	"testing"

	"k8s.io/klog/v2"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

// BenchmarkStatusController_Reconcile measures allocations for syncing a Pod's
// status from the workload cluster to the control plane.
func BenchmarkStatusController_Reconcile(b *testing.B) {
	b.ReportAllocs()
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	ctx := context.Background()
	controller := newPodStatusControllerWithFakeClient()

	// Pre-create pod in workload cluster with Running status
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "default",
			Labels:    map[string]string{ScheduleLabelKey: "true"},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			PodIP: "10.0.0.1",
		},
	}
	_ = controller.clusterClient.Create(ctx, pod)

	// Pre-create matching pod in CP cluster
	cpPod := pod.DeepCopy()
	_ = controller.cpClient.Create(ctx, cpPod)

	// Pre-create schedule so the controller does not short-circuit
	unstrPod, _ := toUnstructured(pod)
	unstrPod.SetKind("Pod")
	unstrPod.SetAPIVersion("v1")
	schedule, _ := newScheduleForWorkload(controller.clusterName, unstrPod, &policyv1alpha1.SchedulePolicy{}, nil)
	_ = controller.cpClient.Create(ctx, schedule)

	req := reconcile.Request{
		NamespacedName: types.NamespacedName{Namespace: "default", Name: "test-pod"},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Vary the workload status each iteration so the controller does real work.
		freshPod := &corev1.Pod{}
		_ = controller.clusterClient.Get(ctx, req.NamespacedName, freshPod)
		freshPod.Status.PodIP = fmt.Sprintf("10.0.0.%d", i%256)
		_ = controller.clusterClient.Status().Update(ctx, freshPod)

		_, _ = controller.Reconcile(ctx, req)
	}
}
