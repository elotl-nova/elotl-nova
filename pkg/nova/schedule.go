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
	b64 "encoding/base64"
	"fmt"
	"strings"

	utilvalidation "k8s.io/apimachinery/pkg/util/validation"

	"k8s.io/apimachinery/pkg/api/validation"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

// ScheduleLabelKey is added to all k8s objects intended to be scheduled by Nova
const (
	ScheduleLabelKey  = "nova.elotl.co/schedule"
	SchedulePending   = "pending"
	ScheduleApplied   = "applied"
	ScheduleDelegated = "delegated" // placement delegated to external system; agent tracks status only
)

// clusterNamespace returns the name of the namespace that contains schedules for targetClusterName
func clusterNamespace(targetClusterName string) string {
	hashedTargetClusterName := elotlk8s.ComputeHashFromString(targetClusterName)
	return fmt.Sprintf("elotl-cluster-%s", hashedTargetClusterName)
}

// scheduleName returns the name of the schedule for the workload
func scheduleName(kind, namespace, name string) string {
	var preferredName string
	if len(namespace) == 0 {
		preferredName = strings.ToLower(kind + "-" + name)
	} else {
		preferredName = strings.ToLower(kind + "-" + namespace + "-" + name)
	}
	if validationErrs := validation.NameIsDNSSubdomain(preferredName, false); len(validationErrs) > 0 {
		preferredName = strings.ToLower(kind + "-" + elotlk8s.ComputeHashFromString(preferredName))
		if len(preferredName) > utilvalidation.DNS1123SubdomainMaxLength {
			preferredName = preferredName[:utilvalidation.DNS1123SubdomainMaxLength]
		}
	}
	return preferredName
}

func hasSimpleSpreadDuplicateAnnotation(workload *unstructured.Unstructured) bool {
	spreadAcrossAnnotation, spreadAcrossFound := getSpreadAcrossAnnotation(workload)
	return spreadAcrossFound && isSimpleSpreadDuplicate(spreadAcrossAnnotation)
}

// If the only difference between the config of a workload to schedule on a target cluster and
// its existingSchedule config for that target cluster is the spreadAcrossAnnotation value set
// to a simple spread duplicate policy, use the existing value for that annotation in the config
// of the workload to schedule to avoid an unneeded workload config update on the target cluster.
func checkForReuseExistingSpreadDuplicateAnnotation(
	workloadHash string,
	workload *unstructured.Unstructured,
	existingSchedule *corev1.ConfigMap,
) string {
	if !hasSimpleSpreadDuplicateAnnotation(workload) {
		return workloadHash
	}
	existingWorkload, err := getWorkloadFromSchedule(existingSchedule)
	if err != nil {
		return workloadHash
	}
	if !hasSimpleSpreadDuplicateAnnotation(existingWorkload) {
		return workloadHash
	}
	spreadAcrossAnnotation, _ := getSpreadAcrossAnnotation(workload)
	existingSpreadAcrossAnnotation, _ := getSpreadAcrossAnnotation(existingWorkload)

	// Compute hash on deep copy of workload w/spreadacrossAnnotation set to existingSpreadAcrossAnnotation.
	// If that hash matches existingSchedule hash, make the change to the workload itself and return that hash.
	workloadCopy := workload.DeepCopy()
	annotations := workloadCopy.GetAnnotations()
	annotations[SpreadAcrossAnnotation] = existingSpreadAcrossAnnotation
	workloadCopy.SetAnnotations(annotations)
	updatedWorkloadHash := elotlk8s.ComputeHash(workloadCopy)
	if updatedWorkloadHash != existingSchedule.Data["manifest-hash"] {
		return workloadHash
	}
	klog.V(4).Infof("For workload %s/%s spreadAcrossAnnotation, use existing value %s instead of new value %s",
		workload.GetNamespace(), workload.GetName(), existingSpreadAcrossAnnotation, spreadAcrossAnnotation)
	workload.SetAnnotations(annotations)
	return updatedWorkloadHash
}

// newScheduleForWorkload returns a new schedule object that corresponds to the workload to be scheduled
// The Schedule object is created in the namespace exclusive to the target cluster
// on which the workload will be placed.
// The Schedule object will be named with a combination of the k8s resource kind, the namespace
// that it will run on, in the target cluster and its name.
// TODO: move schedule to a standalone object, currently there is no encapsulation with the way we're using schedule
func newScheduleForWorkload(
	targetClusterName string,
	workload *unstructured.Unstructured,
	policy *policyv1alpha1.SchedulePolicy,
	existingSchedule *corev1.ConfigMap,
) (*corev1.ConfigMap, error) {
	scheduleName := types.NamespacedName{
		Namespace: clusterNamespace(targetClusterName),
		Name:      scheduleName(workload.GetKind(), workload.GetNamespace(), workload.GetName()),
	}
	resourceVersion := workload.GetResourceVersion()
	stripUnnecessaryField(workload)

	addLabel(workload, ScheduleLabelKey, "true")
	unstrHash := elotlk8s.ComputeHash(workload)
	if existingSchedule != nil && existingSchedule.Data != nil && existingSchedule.Data["manifest-hash"] != unstrHash {
		unstrHash = checkForReuseExistingSpreadDuplicateAnnotation(unstrHash, workload, existingSchedule)
	}
	klog.V(4).Infof("computed hash %v for workload %+v", unstrHash, workload)

	gvk := workload.GetObjectKind().GroupVersionKind()
	unstrBytes, err := workload.MarshalJSON()

	if err != nil {
		klog.Errorf("cannot marshal object for %s to json: %s", workload, err)
		return nil, err
	}

	var matchingPolicyName = ""
	var matchingPolicyId = ""
	if policy != nil {
		matchingPolicyName = policy.GetName()
		matchingPolicyId = string(policy.GetUID())
	}

	// Schedule ConfigMap's status is set to SchedulePending when the k8s object hasn't been applied
	// to the workload cluster and is set to ScheduleApplied after it is applied to a workload cluster.
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: scheduleName.Namespace,
			Name:      scheduleName.Name,

			// (Pawel) These are useful during debugging, it's a duplication of what
			// is in the .data. We can get rid of them if we want to.
			Annotations: map[string]string{
				"nova.elotl.co/workload-name":      workload.GetName(),
				"nova.elotl.co/workload-namespace": workload.GetNamespace(),
				"nova.elotl.co/workload-kind":      workload.GetKind(),
			},
		},
		Data: map[string]string{
			"group":                gvk.Group,
			"version":              gvk.Version,
			"kind":                 gvk.Kind,
			"namespace":            workload.GetNamespace(),
			"name":                 workload.GetName(),
			"manifest":             b64.StdEncoding.EncodeToString(unstrBytes),
			"manifest-hash":        unstrHash,
			"resource-version":     resourceVersion,
			"status":               SchedulePending,
			"matching-policy-name": matchingPolicyName,
			"matching-policy-id":   matchingPolicyId,
		},
	}, nil

}
