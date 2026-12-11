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
	b64 "encoding/base64"
	"fmt"

	"encoding/json"
	"time"

	nimv1alpha1 "github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// StatusMergerController runs in nova-scheduler in the Nova Control Plane
// It watches status ConfigMaps in elotl-nova-status-merges namespace
// (which are populated by nova agents)
// and merges them into one status which is the updated in Nova Control Plane.
// Currently, StatusMergerController knows how to merge statuses
// for Deployments, ReplicaSets, StatefulSets, Jobs and Services
// It is triggered whenever there is a Create/Update/Delete on any object/Status CM
// in the SpecialNamespaceForStatusCMs
type StatusMergerController struct {
	CPClient client.Client
}

func (s *StatusMergerController) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	statusCm := &corev1.ConfigMap{}
	workloadName := types.NamespacedName{
		Namespace: req.Namespace,
		Name:      req.Name,
	}
	klog.V(4).Infof("reconciling %s...", workloadName)

	// if the status CM doesn't exist in the CP, nothing to be done
	if err := s.CPClient.Get(ctx, workloadName, statusCm); err != nil {
		if !apierrors.IsNotFound(err) {
			klog.Errorf("get %s failed with: %s", workloadName, err)
			return controllerruntime.Result{}, err
		}
		klog.V(4).Infof("object %s not found", workloadName.String())
		return reconcile.Result{}, nil
	}

	// If Status CM exists in the CP, then parse labels of the Status CM (which was added at the agent side)
	// to retrieve details about the k8s object that it corresponds to
	targetNamespace := statusCm.GetLabels()[MergeStatusLabelNamespace]
	targetName := statusCm.GetLabels()[MergeStatusLabelObjectName]
	gvk := schema.GroupVersionKind{
		Group:   statusCm.GetLabels()[MergeStatusGroupLabel],
		Version: statusCm.GetLabels()[MergeStatusVersionLabel],
		Kind:    statusCm.GetLabels()[MergeStatusKindLabel],
	}
	managedObj := newEmptyUnstructured(gvk)

	// Get the k8s object from CP
	if err := s.CPClient.Get(ctx, types.NamespacedName{Namespace: targetNamespace, Name: targetName}, managedObj); err != nil {
		if apierrors.IsNotFound(err) {
			klog.V(4).Infof("object deleted, cleaning status configmaps for %s/%s", targetNamespace, targetName)
			// if the nova-scheduled k8s object is not present in the Nova CP, we delete all Status CMs
			// associated with this k8s object
			if err := s.deleteAllStatusCmForObject(ctx, targetName, targetNamespace, gvk); err != nil {
				return reconcile.Result{}, err
			}
			return reconcile.Result{}, nil
		}
		klog.Errorf("cannot get %s/%s err: %s", targetNamespace, targetName, err)
		return reconcile.Result{}, err
	}

	// if the k8s object exists in the CP, then we list all Status ConfigMaps for
	// this k8s object
	// Note: there can be more than 1 config map for a single object for the case of
	//      spread-scheduled objects. There will be one Status CM for each workload cluster
	//      on which it is spread)
	statusList, err := s.listStatusConfigMapsForObject(ctx, targetName, gvk)
	if err != nil {
		klog.Error(err)
		return reconcile.Result{}, nil
	}

	// merge the list of statuses from all the Status CMs of a spread object
	// Merging of status is kind-specific so we have separate merge functions for
	// deployment, statefulset, replicaset, job and service.
	objWithStatus := mergeStatusFromManyObjects(statusList, managedObj)
	if objWithStatus == nil {
		// nil means no merge handler; drop event to avoid infinite requeue.
		klog.V(4).Infof("no status merge handler for kind %s (%s/%s), skipping",
			managedObj.GetKind(), targetNamespace, targetName)
		return reconcile.Result{}, nil
	}
	klog.V(4).Infof("about to merge statuses into one and update %s/%s status", objWithStatus.GetNamespace(), objWithStatus.GetName())

	// Update the k8s object in the Nova CP with newly compiled merged status
	updateErr := s.CPClient.Status().Update(ctx, objWithStatus)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {

		// check if the spread-object has been deleted on a workload cluster
		// (captured by the deletion timestamp on its status CM)
		// and if it has been deleted, then remove the SchedulerFinalizer on its corresponding
		// Status CM
		return s.removeSchedulerFinalizer(ctx, statusCm.GetName(), statusCm.GetNamespace())
	}); err != nil {
		klog.Warningf("cannot remove finalizer from %s %s", statusCm.GetName(), err)
	}
	return reconcile.Result{}, updateErr
}

func (s *StatusMergerController) removeSchedulerFinalizer(ctx context.Context, name, namespace string) error {
	freshStatusCM := &corev1.ConfigMap{}
	if err := s.CPClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, freshStatusCM); err != nil {
		return err
	}

	if freshStatusCM.DeletionTimestamp == nil {
		return nil
	}

	if !controllerutil.ContainsFinalizer(freshStatusCM, SchedulerFinalizer) {
		return nil
	}

	patch := client.MergeFrom(freshStatusCM.DeepCopy())
	controllerutil.RemoveFinalizer(freshStatusCM, SchedulerFinalizer)
	return s.CPClient.Patch(ctx, freshStatusCM, patch)
}

func (s *StatusMergerController) WithControllerManager(mgr controllerruntime.Manager) error {
	return controllerruntime.NewControllerManagedBy(mgr).
		For(&corev1.ConfigMap{}).
		WithEventFilter(predicate.ResourceVersionChangedPredicate{}).
		WithEventFilter(predicate.Funcs{
			// StatusMergerController only cares about ConfigMaps in the SpecialNamespaceForStatusCMs namespace.
			// Reject events for all other namespaces immediately to avoid unnecessary processing.
			UpdateFunc: func(event event.UpdateEvent) bool {
				return event.ObjectOld.GetNamespace() == SpecialNamespaceForStatusCMs
			},
			CreateFunc: func(event event.CreateEvent) bool {
				return event.Object.GetNamespace() == SpecialNamespaceForStatusCMs
			},
			DeleteFunc: func(event event.DeleteEvent) bool {
				return event.Object.GetNamespace() == SpecialNamespaceForStatusCMs
			},
		}).
		Named("status-merger-configmap").
		Complete(s)
}

func (s *StatusMergerController) listStatusConfigMapsForObject(ctx context.Context, objName string, gvk schema.GroupVersionKind) (*corev1.ConfigMapList, error) {
	// list all status CMs for given resource
	statusList := &corev1.ConfigMapList{}
	cmSelector := labels.Everything()
	r, err := labels.NewRequirement(MergeStatusLabelObjectName, selection.Equals, []string{objName})
	if err != nil {
		return nil, fmt.Errorf("cannot create label selector name requirement for %s: %s", objName, err)
	}

	cmSelector = cmSelector.Add(*r)
	cmSelector, err = addGVKToLabelSelector(cmSelector, gvk)
	if err != nil {
		return nil, err
	}
	if err := s.CPClient.List(ctx, statusList, &client.ListOptions{
		Namespace:     SpecialNamespaceForStatusCMs,
		LabelSelector: cmSelector,
	}); err != nil {
		klog.Error(err)
		return nil, fmt.Errorf("cannot create label selector namespace requirement for %s: %s", objName, err)
	}
	if len(statusList.Items) == 0 {
		return nil, fmt.Errorf("no status items for selector %s", cmSelector.String())
	}
	return statusList, nil
}

func addGVKToLabelSelector(sel labels.Selector, gvk schema.GroupVersionKind) (labels.Selector, error) {
	groupReq, err := labels.NewRequirement(MergeStatusGroupLabel, selection.Equals, []string{gvk.Group})
	if err != nil {
		return nil, fmt.Errorf("cannot create group requirement for selector %s: %s", sel, err)
	}
	kindReq, err := labels.NewRequirement(MergeStatusKindLabel, selection.Equals, []string{gvk.Kind})
	if err != nil {
		return nil, fmt.Errorf("cannot create kind requirement for selector%s: %s", sel, err)
	}
	versionReq, err := labels.NewRequirement(MergeStatusVersionLabel, selection.Equals, []string{gvk.Version})
	if err != nil {
		return nil, fmt.Errorf("cannot create version requirement for selector %s: %s", sel, err)
	}
	s := sel.Add(*groupReq, *versionReq, *kindReq)
	return s, nil
}

func (s *StatusMergerController) deleteAllStatusCmForObject(ctx context.Context, targetName, targetNamespace string, gvk schema.GroupVersionKind) error {
	cmSelector := labels.Everything()
	nameReq, err := labels.NewRequirement(MergeStatusLabelObjectName, selection.Equals, []string{targetName})
	if err != nil {
		return err
	}
	namespaceReq, err := labels.NewRequirement(MergeStatusLabelNamespace, selection.Equals, []string{targetNamespace})
	if err != nil {
		return err
	}
	cmSelector = cmSelector.Add(*nameReq, *namespaceReq)
	cmSelector, err = addGVKToLabelSelector(cmSelector, gvk)
	if err != nil {
		return err
	}
	statusList := &corev1.ConfigMapList{}
	klog.V(4).Infof("using label selector: %s", cmSelector)
	err = s.CPClient.List(ctx, statusList, &client.ListOptions{Namespace: SpecialNamespaceForStatusCMs, LabelSelector: cmSelector})
	if err != nil {
		return err
	}
	klog.V(4).Infof("deleteAllStatusCmForObject: status list len: %d", len(statusList.Items))
	for _, cm := range statusList.Items {
		if err := s.removeSchedulerFinalizer(ctx, cm.GetName(), cm.GetNamespace()); err != nil {
			klog.Warningf("cannot remove finalizer from %s: %s", cm.GetName(), err)
		}
	}
	return s.CPClient.DeleteAllOf(ctx, &corev1.ConfigMap{}, &client.DeleteAllOfOptions{
		ListOptions: client.ListOptions{
			Namespace:     SpecialNamespaceForStatusCMs,
			LabelSelector: cmSelector,
		},
	})
}

// setUnstructuredStatus converts typed status to unstructured and sets it directly, avoiding full-object conversion.
func setUnstructuredStatus(managedObj *unstructured.Unstructured, statusObj interface{}) *unstructured.Unstructured {
	statusMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(statusObj)
	if err != nil {
		klog.Errorf("cannot convert status to unstructured: %s", err)
		return nil
	}
	// Use SetNestedMap instead of direct .Object access to avoid potential nil panics
	if err := unstructured.SetNestedMap(managedObj.Object, statusMap, "status"); err != nil {
		klog.Errorf("cannot set status field: %s", err)
		return nil
	}
	return managedObj
}

// mergeStatusFromManyObjects merges status for objects spread across multiple clusters
// Specifics of how the status is merged depends on the type of object and is currently implemented for
// deployment, statefulset, replicaset, job, service, NIMService, and NIMCache.
// TODO: Namespace has status that isn't yet being handled.
func mergeStatusFromManyObjects(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	switch managedObj.GroupVersionKind().Kind {
	case DeploymentKind:
		return mergeDeploymentStatus(statusList, managedObj)
	case StatefulSetKind:
		return mergeStatefulSetStatus(statusList, managedObj)
	case ReplicaSetKind:
		return mergeReplicaSetStatus(statusList, managedObj)
	case JobKind:
		return mergeJobStatus(statusList, managedObj)
	case ServiceKind:
		return mergeServiceStatus(statusList, managedObj)
	case NIMServiceKind:
		return mergeNIMServiceStatus(statusList, managedObj)
	case NIMCacheKind:
		return mergeNIMCacheStatus(statusList, managedObj)
	default:
		return nil
	}
}

func decodeStatusData(scm corev1.ConfigMap) *[]byte {
	if scm.DeletionTimestamp != nil {
		klog.V(4).Infof("status configmap %s is being deleted, skipping...", scm.GetName())
		return nil
	}
	data := scm.Data["status"]
	dataDecoded, err := b64.StdEncoding.DecodeString(data)
	if err != nil {
		klog.Errorf("error decoding status from string in configmap %s err %s", scm.GetName(), err)
		return nil
	}
	return &dataDecoded
}

func mergeDeploymentStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*appsv1.DeploymentStatus, len(statusList.Items))

	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &appsv1.DeploymentStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newDeployStatus := &appsv1.DeploymentStatus{}
	newDeployStatus.Conditions = make([]appsv1.DeploymentCondition, 0)
	for clusterName, status := range statuses {
		newDeployStatus.AvailableReplicas += status.AvailableReplicas
		newDeployStatus.ReadyReplicas += status.ReadyReplicas
		newDeployStatus.Replicas += status.Replicas
		newDeployStatus.UnavailableReplicas += status.UnavailableReplicas
		newDeployStatus.UpdatedReplicas += status.UpdatedReplicas
		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newDeployStatus.Conditions = append(newDeployStatus.Conditions, cond)
		}
	}
	return setUnstructuredStatus(managedObj, newDeployStatus)
}

func mergeStatefulSetStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*appsv1.StatefulSetStatus, len(statusList.Items))

	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &appsv1.StatefulSetStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newStatefulSetStatus := &appsv1.StatefulSetStatus{}
	newStatefulSetStatus.Conditions = make([]appsv1.StatefulSetCondition, 0)
	for clusterName, status := range statuses {
		newStatefulSetStatus.AvailableReplicas += status.AvailableReplicas
		newStatefulSetStatus.CurrentReplicas += status.CurrentReplicas
		newStatefulSetStatus.ReadyReplicas += status.ReadyReplicas
		newStatefulSetStatus.Replicas += status.Replicas
		newStatefulSetStatus.UpdatedReplicas += status.UpdatedReplicas
		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newStatefulSetStatus.Conditions = append(newStatefulSetStatus.Conditions, cond)
		}
	}
	return setUnstructuredStatus(managedObj, newStatefulSetStatus)
}

func mergeReplicaSetStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*appsv1.ReplicaSetStatus, len(statusList.Items))

	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &appsv1.ReplicaSetStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newReplicaSetStatus := &appsv1.ReplicaSetStatus{}
	newReplicaSetStatus.Conditions = make([]appsv1.ReplicaSetCondition, 0)
	maxGeneration := int64(1)
	for clusterName, status := range statuses {
		newReplicaSetStatus.AvailableReplicas += status.AvailableReplicas
		newReplicaSetStatus.FullyLabeledReplicas += status.FullyLabeledReplicas
		newReplicaSetStatus.ReadyReplicas += status.ReadyReplicas
		newReplicaSetStatus.Replicas += status.Replicas
		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newReplicaSetStatus.Conditions = append(newReplicaSetStatus.Conditions, cond)
		}
		if status.ObservedGeneration > maxGeneration {
			maxGeneration = status.ObservedGeneration
			newReplicaSetStatus.ObservedGeneration = status.ObservedGeneration
		}
	}
	// this is for ArgoCD to mark replicaset as "Healthy". We update status.observedGeneration but there are cases when
	// object in workload cluster has generation X and status.observedGeneration X
	// but object in control plane has generation X+1 so if we just update the status with status.observedGeneration X
	// ArgoCD will mark Replicaset as "Progressing" because Argo controller considers object "Healthy"
	// when .metadata.generation == .status.observedGeneration
	if managedObj.GetGeneration() > newReplicaSetStatus.ObservedGeneration {
		newReplicaSetStatus.ObservedGeneration = managedObj.GetGeneration()
	}

	return setUnstructuredStatus(managedObj, newReplicaSetStatus)
}

func mergeJobStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*batchv1.JobStatus, len(statusList.Items))
	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &batchv1.JobStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newJobStatus := &batchv1.JobStatus{}
	newJobStatus.Conditions = make([]batchv1.JobCondition, 0)

	for clusterName, status := range statuses {
		newJobStatus.Active += status.Active
		newJobStatus.Failed += status.Failed
		newJobStatus.Succeeded += status.Succeeded

		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newJobStatus.Conditions = append(newJobStatus.Conditions, cond)
		}
	}

	totalPods, totalSucceeded, latestCompletionTime, earliestStartTime := processJobStatuses(statuses)

	// Job is considered complete only when all pods have succeeded
	if totalPods > 0 && totalSucceeded == totalPods {
		var existingCompletionTime *metav1.Time
		if ct, found, _ := unstructured.NestedString(managedObj.Object, "status", "completionTime"); found && ct != "" {
			if t, err := time.Parse(time.RFC3339, ct); err == nil {
				mt := metav1.NewTime(t)
				existingCompletionTime = &mt
			}
		}
		handleJobCompletion(existingCompletionTime, newJobStatus, latestCompletionTime, earliestStartTime, totalSucceeded)
	}

	return setUnstructuredStatus(managedObj, newJobStatus)
}

// processJobStatuses processes all job statuses and get data
func processJobStatuses(statuses map[string]*batchv1.JobStatus) (int32, int32, *metav1.Time, *metav1.Time) {
	var totalPods, totalSucceeded int32
	var latestCompletionTime, earliestStartTime *metav1.Time

	for _, status := range statuses {
		totalPods += status.Active + status.Succeeded + status.Failed
		totalSucceeded += status.Succeeded

		// Track the latest completion time
		if status.CompletionTime != nil && (latestCompletionTime == nil || status.CompletionTime.After(latestCompletionTime.Time)) {
			latestCompletionTime = status.CompletionTime
		}

		// Track the earliest start time
		if status.StartTime != nil && (earliestStartTime == nil || status.StartTime.Before(earliestStartTime)) {
			earliestStartTime = status.StartTime
		}
	}

	return totalPods, totalSucceeded, latestCompletionTime, earliestStartTime
}

// handleJobCompletion updates the job status when it's complete.
func handleJobCompletion(existingCompletionTime *metav1.Time, newJobStatus *batchv1.JobStatus, latestCompletionTime *metav1.Time, earliestStartTime *metav1.Time, totalSucceeded int32) {
	// Only set completionTime if it's not already set in the existing status
	if existingCompletionTime == nil && latestCompletionTime != nil {
		newJobStatus.CompletionTime = latestCompletionTime
	} else if existingCompletionTime != nil {
		// Preserve the existing completion time if it's already set
		newJobStatus.CompletionTime = existingCompletionTime
	}

	if earliestStartTime != nil {
		newJobStatus.StartTime = earliestStartTime
	}

	// No active pods when job is complete
	newJobStatus.Active = 0
	newJobStatus.Succeeded = totalSucceeded
	newJobStatus.Failed = 0

	// Ensure we have both Complete and SuccessCriteriaMet conditions
	hasComplete := false
	hasSuccessCriteriaMet := false
	now := metav1.Now()

	for _, cond := range newJobStatus.Conditions {
		switch cond.Type {
		case batchv1.JobComplete:
			if cond.Status == corev1.ConditionTrue {
				hasComplete = true
			}
		case batchv1.JobSuccessCriteriaMet:
			if cond.Status == corev1.ConditionTrue {
				hasSuccessCriteriaMet = true
			}
		}
	}

	// Add SuccessCriteriaMet condition if missing
	if !hasSuccessCriteriaMet {
		newJobStatus.Conditions = append(newJobStatus.Conditions, batchv1.JobCondition{
			Type:               batchv1.JobSuccessCriteriaMet,
			Status:             corev1.ConditionTrue,
			LastProbeTime:      now,
			LastTransitionTime: now,
			Reason:             "JobSucceeded",
			Message:            "Job completed successfully in at least one workload cluster",
		})
	}

	// Add Complete condition if missing
	if !hasComplete {
		newJobStatus.Conditions = append(newJobStatus.Conditions, batchv1.JobCondition{
			Type:               batchv1.JobComplete,
			Status:             corev1.ConditionTrue,
			LastProbeTime:      now,
			LastTransitionTime: now,
			Reason:             "CompletedInWorkloadCluster",
			Message:            "Job completed in at least one workload cluster",
		})
	}
}

func mergeServiceStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*corev1.ServiceStatus, len(statusList.Items))

	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &corev1.ServiceStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newServiceStatus := &corev1.ServiceStatus{}
	newServiceStatus.Conditions = make([]metav1.Condition, 0)
	for clusterName, status := range statuses {
		newServiceStatus.LoadBalancer.Ingress = append(newServiceStatus.LoadBalancer.Ingress, status.LoadBalancer.Ingress...)
		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newServiceStatus.Conditions = append(newServiceStatus.Conditions, cond)
		}
	}
	return setUnstructuredStatus(managedObj, newServiceStatus)
}

func mergeNIMServiceStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*nimv1alpha1.NIMServiceStatus, len(statusList.Items))

	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &nimv1alpha1.NIMServiceStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newServiceStatus := &nimv1alpha1.NIMServiceStatus{}
	newServiceStatus.Conditions = make([]metav1.Condition, 0)
	statesCounts := make(map[string]int, len(statuses))
	for clusterName, status := range statuses {
		statesCounts[status.State]++
		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newServiceStatus.Conditions = append(newServiceStatus.Conditions, cond)
		}
	}
	// Default case not needed below, okay for newServiceStatus.State to be empty initially
	// https://github.com/NVIDIA/k8s-nim-operator/blob/main/api/apps/v1alpha1/nimservice_types.go
	switch {
	case statesCounts[nimv1alpha1.NIMServiceStatusFailed] > 0:
		newServiceStatus.State = nimv1alpha1.NIMServiceStatusFailed
	case statesCounts[nimv1alpha1.NIMServiceStatusPending] > 0:
		newServiceStatus.State = nimv1alpha1.NIMServiceStatusPending
	case statesCounts[nimv1alpha1.NIMServiceStatusNotReady] > 0:
		newServiceStatus.State = nimv1alpha1.NIMServiceStatusNotReady
	case statesCounts[nimv1alpha1.NIMServiceStatusReady] > 0:
		newServiceStatus.State = nimv1alpha1.NIMServiceStatusReady
	}
	return setUnstructuredStatus(managedObj, newServiceStatus)
}

func mergeNIMCacheStatus(statusList *corev1.ConfigMapList, managedObj *unstructured.Unstructured) *unstructured.Unstructured {
	statuses := make(map[string]*nimv1alpha1.NIMCacheStatus, len(statusList.Items))

	for _, scm := range statusList.Items {
		dataDecoded := decodeStatusData(scm)
		if dataDecoded == nil {
			continue
		}
		status := &nimv1alpha1.NIMCacheStatus{}
		err := json.Unmarshal(*dataDecoded, &status)
		if err != nil {
			klog.Errorf("error converting to unstructured from string in configmap %s err %s", scm.GetName(), err)
			continue
		}
		statuses[scm.GetLabels()[MergeStatusClusterOrigin]] = status
	}

	newServiceStatus := &nimv1alpha1.NIMCacheStatus{}
	newServiceStatus.Conditions = make([]metav1.Condition, 0)
	statesCounts := make(map[string]int, len(statuses))
	readyPVC := ""
	for clusterName, status := range statuses {
		statesCounts[status.State]++
		if status.State == nimv1alpha1.NimCacheStatusReady {
			readyPVC = status.PVC
		}
		for _, cond := range status.Conditions {
			cond.Message = fmt.Sprintf("%s(synced from %s cluster)", cond.Message, clusterName)
			newServiceStatus.Conditions = append(newServiceStatus.Conditions, cond)
		}
	}
	// Default case not needed below, okay for newServiceStatus.State to be empty initially
	// https://github.com/NVIDIA/k8s-nim-operator/blob/main/api/apps/v1alpha1/nimcache_types.go
	switch {
	case statesCounts[nimv1alpha1.NimCacheStatusFailed] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusFailed
	case statesCounts[nimv1alpha1.NimCacheStatusPending] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusPending
	case statesCounts[nimv1alpha1.NimCacheStatusStarted] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusStarted
	case statesCounts[nimv1alpha1.NimCacheStatusInProgress] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusInProgress
	case statesCounts[nimv1alpha1.NimCacheStatusPVCCreated] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusPVCCreated
	case statesCounts[nimv1alpha1.NimCacheStatusNotReady] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusNotReady
	case statesCounts[nimv1alpha1.NimCacheStatusReady] > 0:
		newServiceStatus.State = nimv1alpha1.NimCacheStatusReady
		newServiceStatus.PVC = readyPVC
	}
	return setUnstructuredStatus(managedObj, newServiceStatus)
}
