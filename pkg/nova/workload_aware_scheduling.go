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

	v1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
)

const (
	schedulingAPIGroup = "scheduling.k8s.io"
	// workloadAwareSchedulingCheckPodName names the pod used for a dry-run create, which is never persisted.
	workloadAwareSchedulingCheckPodName = "nova-workload-aware-scheduling-check"
)

// schedulingGroupFieldPaths locates a pod's spec.schedulingGroup in the kinds that embed a pod spec. A custom resource
// with its pods joined to a group is recognized only if the PodGroup or Workload is placed with it.
var schedulingGroupFieldPaths = [][]string{
	{"spec", "schedulingGroup"},
	{"spec", "template", "spec", "schedulingGroup"},
	{"spec", "jobTemplate", "spec", "template", "spec", "schedulingGroup"},
	// A Job asking its controller to create the Workload and PodGroup.
	{"spec", "scheduling", "schedulingPolicy", "gang"},
	{"spec", "jobTemplate", "spec", "scheduling", "schedulingPolicy", "gang"},
}

// objectNeedsWorkloadAwareScheduling reports whether obj can only run as intended on a cluster that supports
// workload-aware scheduling.
func objectNeedsWorkloadAwareScheduling(obj *unstructured.Unstructured) bool {
	gvk := obj.GroupVersionKind()
	if gvk.Group == schedulingAPIGroup && (gvk.Kind == WorkloadKind || gvk.Kind == PodGroupKind) {
		return true
	}
	for _, path := range schedulingGroupFieldPaths {
		if _, found, err := nestedMapNoCopy(obj.UnstructuredContent(), path...); err == nil && found {
			return true
		}
	}
	return false
}

// detectWorkloadAwareSchedulingSupport reports whether the cluster's API server serves the Workload and PodGroup APIs
// and keeps a pod's schedulingGroup field, which it drops if the feature gate is off. It cannot show whether
// kube-scheduler has the gate on.
func detectWorkloadAwareSchedulingSupport(ctx context.Context, client kubernetes.Interface) (bool, error) {
	served, err := servedOptionalWatchedGVRs(client.Discovery())
	if err != nil {
		return false, err
	}
	if len(served) != len(OptionalWatchedGVRs) {
		return false, nil
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: workloadAwareSchedulingCheckPodName, Namespace: metav1.NamespaceSystem},
		Spec: corev1.PodSpec{
			SchedulingGroup: &corev1.PodSchedulingGroup{PodGroupName: ptr.To(workloadAwareSchedulingCheckPodName)},
			Containers:      []corev1.Container{{Name: "check", Image: "registry.k8s.io/pause:3.10"}},
		},
	}
	created, err := client.CoreV1().Pods(pod.Namespace).Create(ctx, pod, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	if err != nil {
		return false, fmt.Errorf("dry-run creating pod with schedulingGroup: %w", err)
	}
	return created.Spec.SchedulingGroup != nil, nil
}

// reportWorkloadAwareSchedulingSupport records whether the cluster supports workload-aware scheduling. If the check
// fails, the last reported value stands, so a passing failure does not change where groups can be placed.
func reportWorkloadAwareSchedulingSupport(ctx context.Context, client kubernetes.Interface, cluster *v1alpha1.Cluster) {
	supported, err := detectWorkloadAwareSchedulingSupport(ctx, client)
	if err != nil {
		klog.Warningf("cannot check whether cluster %s supports workload-aware scheduling: %v", cluster.GetName(), err)
		return
	}
	if supported != cluster.Status.WorkloadAwareSchedulingSupported {
		klog.Infof("cluster %s workload-aware scheduling support changed to %t", cluster.GetName(), supported)
	}
	cluster.Status.WorkloadAwareSchedulingSupported = supported
}
