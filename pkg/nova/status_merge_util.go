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
	"encoding/base64"
	"fmt"

	"encoding/json"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
)

const (
	// MergeStatusTrialAnnotation is added to the workload object for spread scheduled objects
	// It is used to differentiate between spread-scheduled and non-spread workloads in the status syncing controller in
	// Nova Agent (status_controller.go). Status syncing is done differently for spread and non-spread workloads.
	MergeStatusTrialAnnotation = "nova.elotl.co/merge-status.target"

	// MergeStatusLabel* labels are added so it's easy to retrieve all "status" ConfigMaps for given workload
	// (using client.List() with label selector)

	// MergeStatusLabelNamespace is a label used on the "status" ConfigMap created in the SpecialNamespaceForStatusCMs.
	// Its value is the namespace of the k8s object in the workload cluster
	MergeStatusLabelNamespace = "nova.elotl.co/merge-status.namespace"

	// MergeStatusLabelOrigin is a label key used in the Status CM created in the SpecialNamespaceForStatusCMs.
	// It stores the HASH of a k8s object name.
	// This has to be a hash, because .metadata.name of some object kinds (e.g. ClusterRole) do not follow
	// Subdomain Label Name (RFC 1123): https://kubernetes.io/docs/concepts/overview/working-with-objects/names/
	// Label value has to be be at most 64 characters long, so we cannot simply copy the object name into this label value,
	// because in some cases (e.g. ClusterRole name) it can be too long.
	MergeStatusLabelOrigin = "nova.elotl.co/merge-status.origin"

	// MergeStatusLabelObjectName is a label key used in the Status CM created in the SpecialNamespaceForStatusCMs.
	// It stores the k8s object name.
	MergeStatusLabelObjectName = "nova.elotl.co/merge-status.object"

	// MergeStatusClusterOrigin is a label key used in the Status CM created in the SpecialNamespaceForStatusCMs.
	// It stores the name of the workload cluster and is added so the status controller in Nova Agent (status_controller.go)
	// can delete the correct "status" ConfigMap when the workload in the cluster gets deleted.
	MergeStatusClusterOrigin = "nova.elotl.co/cluster.origin"

	// MergeStatusGroupLabel and the related labels MergeStatus* Group,Kind,Version correspond to the workload group,
	// version, kind. These labels are added to the "status" ConfigMaps in the elotl-nova-status-merges
	// so it's easy to retrieve all "status" ConfigMap for given workload (using client.List() with label selector)
	MergeStatusGroupLabel   = "nova.elotl.co/status.group"
	MergeStatusKindLabel    = "nova.elotl.co/status.kind"
	MergeStatusVersionLabel = "nova.elotl.co/status.version"

	// SpecialNamespaceForStatusCMs is the name of the namespace where all the "status" ConfigMaps are created
	// in the Nova control plane
	SpecialNamespaceForStatusCMs = "elotl-nova-status-merges"

	// SchedulerFinalizer is added to each "status" ConfigMap at the creation.
	// When a spread k8s object is deleted on a workload cluster (say, in response to a policy change), we use
	// this finalizer to ensure that its status is noted by the Nova CP's status merge controller before the
	// Status CM is deleted.
	SchedulerFinalizer = "nova.elotl.co/scheduler"

	// SpreadAcrossAnnotation is added in the schedule_group_controller.go to the *workload* once the spread ScheduleGroup
	// gets reconciled. They are used again by the Scheduler (scheduler.go) to process the individual workload
	// and add per-cluster mutations (overrides, replicas) to the Schedule ConfigMaps.
	SpreadAcrossAnnotation = "nova.elotl.co/spread-onto"

	// SpreadProductLabel is checked in the status controller in Nova Agent (status_controller.go).
	// If it's set, we will process workload deletion event.
	SpreadProductLabel = "nova.elotl.co/spread-product"

	// SpreadPerClusterOverrides stores the overrides values for a k8s object
	SpreadPerClusterOverrides = "nova.elotl.co/per-cluster-overrides"

	// TODO: For all the above Nova added labels to k8s objects, currently there is no mechanism in place either:
	//   1. To prevent a Nova user from deleting them
	//   2. Or if a Nova user deletes them, these need to be re-added by Nova appropriately as part of reconciliation
	// Nova's correct operation is critically dependent on these labels.

)

// createOrUpdateStatusCM creates or updates the Status CM for a given workload object.  This has currently been
// implemented for k8s objects of kind: deployment, statefulset, job, NIMService, NIMCache, replicaset and service.
// TODO: Implementation for other Kinds
// TODO: #novascale For every spread object scheduled by Nova we create a Status CM for every workload
// cluster that the object needs to be spread on.
func (s *StatusController) createOrUpdateStatusCM(
	ctx context.Context,
	cpWorkloadName string,
	workloadObject *unstructured.Unstructured,
) error {
	switch s.gvk.Kind {
	case DeploymentKind, StatefulSetKind, ReplicaSetKind, JobKind, ServiceKind, NIMServiceKind, NIMCacheKind:
		status, _, err := unstructured.NestedMap(workloadObject.Object, "status")
		if err != nil {
			return err
		}
		statusCm, err := s.findStatusCMForObject(ctx, cpWorkloadName, workloadObject)
		if errors.IsNotFound(err) {
			// creating Status CM
			statusCmName := fmt.Sprintf("%s-%s-%s", cpWorkloadName, workloadObject.GetNamespace(), s.clusterName)
			// Adding Scheduler Finalizer to the Status CM. This will allow Nova to first retrieve status of
			// a deleted k8s object in a workload cluster and then deletes its corresponding Status CM in the
			// Nova CP
			statusCm = &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:       statusCmName,
					Namespace:  SpecialNamespaceForStatusCMs,
					Labels:     s.getStatusCmLabels(cpWorkloadName, workloadObject),
					Finalizers: []string{SchedulerFinalizer},
				},
			}
			statusBytes, err := json.Marshal(status)
			if err != nil {
				return err
			}
			if statusCm.Data == nil {
				statusCm.Data = make(map[string]string, 1)
			}
			// Note: Status Config Map stores status in base64 encoding
			statusCm.Data["status"] = base64.StdEncoding.EncodeToString(statusBytes)
			klog.V(2).Infof(
				"creating statusCM (%s) for (%s) %s/%s in the Nova Control Plane",
				statusCm.GetName(), s.gvk, workloadObject.GetNamespace(), workloadObject.GetName(),
			)

			return s.cpClient.Create(ctx, statusCm)
		}
		if err != nil {
			klog.Errorf("error finding status CM err: %s", err)
			return err
		}

		// updating Status CM
		statusBytes, err := json.Marshal(status)
		if err != nil {
			return err
		}
		if statusCm.Data == nil {
			statusCm.Data = make(map[string]string, 1)
		}
		statusCm.Data["status"] = base64.StdEncoding.EncodeToString(statusBytes)
		klog.V(2).Infof(
			"updating statusCM %s for workload (%s) %s/%s in the Nova Control Plane",
			statusCm.GetName(), s.gvk, workloadObject.GetNamespace(), workloadObject.GetName(),
		)
		return s.cpClient.Update(ctx, statusCm)
	default:
		klog.Warningf(
			"unexpected Kind: %s of %s, cannot create statusCM. Supported kinds are: %s",
			s.gvk.Kind, workloadObject.GetName(),
			[]string{DeploymentKind, StatefulSetKind, ReplicaSetKind, JobKind, ServiceKind, NIMServiceKind, NIMCacheKind},
		)
		return nil
	}
}

func (s *StatusController) getStatusCmLabels(cpWorkloadName string, workloadObj *unstructured.Unstructured) map[string]string {
	return map[string]string{
		MergeStatusLabelNamespace:  workloadObj.GetNamespace(),
		MergeStatusLabelObjectName: workloadObj.GetAnnotations()[MergeStatusTrialAnnotation],
		MergeStatusLabelOrigin:     elotlk8s.ComputeHashFromString(cpWorkloadName),
		MergeStatusClusterOrigin:   s.clusterName,
		MergeStatusGroupLabel:      s.gvk.Group,
		MergeStatusKindLabel:       s.gvk.Kind,
		MergeStatusVersionLabel:    s.gvk.Version,
	}
}

func (s *StatusController) findStatusCMForObject(
	ctx context.Context,
	cpWorkloadName string,
	obj *unstructured.Unstructured,
) (*v1.ConfigMap, error) {
	statuses := &v1.ConfigMapList{}
	sel := labels.SelectorFromSet(s.getStatusCmLabels(cpWorkloadName, obj))
	err := s.cpClient.List(ctx, statuses, &client.ListOptions{
		Namespace:     SpecialNamespaceForStatusCMs,
		LabelSelector: sel,
	})
	if err != nil {
		return nil, err
	}
	if len(statuses.Items) == 0 {
		gr := schema.ParseGroupResource("ConfigMap")
		return nil, errors.NewNotFound(gr, obj.GetName()+"-status")
	}
	if len(statuses.Items) != 1 {
		return nil, fmt.Errorf("expected 1 object matching selector %s, got %d", sel, len(statuses.Items))
	}
	return &statuses.Items[0], nil
}
