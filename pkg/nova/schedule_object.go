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
	"maps"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"
)

const (
	TargetClusterLabelKey      = "nova.elotl.co/target-cluster"
	PlacementFailRescheduleKey = "nova.elotl.co/placement-fail-reschedule"
	GroupUpdateRescheduleKey   = "nova.elotl.co/group-update-reschedule"
)

// addTargetClusterLabelToObject returns a copy of object with the target-cluster label set.
func addTargetClusterLabelToObject(targetCluster string, object *unstructured.Unstructured) *unstructured.Unstructured {
	if targetCluster == EmptyClusterName {
		klog.V(4).Infof(
			"empty cluster, so setting label %s skipped for %s/%s",
			TargetClusterLabelKey, object.GetNamespace(), object.GetName(),
		)
		return object
	}

	labels := maps.Clone(object.GetLabels())
	if labels == nil {
		labels = make(map[string]string, 1)
	}
	klog.V(4).Infof(
		"setting %s:%s label to %s/%s",
		TargetClusterLabelKey, targetCluster, object.GetNamespace(), object.GetName(),
	)
	labels[TargetClusterLabelKey] = targetCluster

	// Shallow-clone just the top-level map and the metadata map
	clonedObj := maps.Clone(object.Object)
	if meta, ok := clonedObj["metadata"].(map[string]interface{}); ok {
		clonedObj["metadata"] = maps.Clone(meta)
	}
	result := &unstructured.Unstructured{Object: clonedObj}
	result.SetLabels(labels)
	return result
}

func getTargetClusterLabel(object *unstructured.Unstructured) (string, bool) {
	targetCluster, found := object.GetLabels()[TargetClusterLabelKey]
	return targetCluster, found
}

func getSpreadAcrossAnnotation(object *unstructured.Unstructured) (string, bool) {
	spreadAnnotation, found := object.GetAnnotations()[SpreadAcrossAnnotation]
	return spreadAnnotation, found
}
