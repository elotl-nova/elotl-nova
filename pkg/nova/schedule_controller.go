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
	"time"

	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const ScheduleFinalizer = "nova.elotl.co/agent"

// NamespaceNotReadyRequeueInterval is how long to wait before retrying placement of a
// namespaced workload whose namespace doesn't exist in the workload cluster.  This may be
// because the namespace is a member of the same scheduling group but is not yet scheduled.
const NamespaceNotReadyRequeueInterval = 4 * time.Second

type ScheduleController struct {
	clusterName           string
	clusterClient         client.Client
	cpClient              client.Client
	cpClusterClient       elotlclientset.Interface
	controllerFactory     *ControllerFactory
	eventRecorder         events.EventRecorder
	metrics               *AgentMetrics
	clusterLister         clusterlisterv1alpha1.ClusterLister
	orchestrationEnabled  bool
	addNvidiaRuntimeClass bool
}

func NewScheduleController(
	clusterClient,
	cpClient client.Client,
	cpClusterClient elotlclientset.Interface,
	clusterName string,
	controllerFactory *ControllerFactory,
	recorder events.EventRecorder,
	metrics *AgentMetrics,
	clusterLister clusterlisterv1alpha1.ClusterLister,
	orchestrationEnabled bool,
	addNvidiaRuntimeClass bool,
) *ScheduleController {
	return &ScheduleController{
		clusterName:           clusterName,
		clusterClient:         clusterClient,
		cpClient:              cpClient,
		cpClusterClient:       cpClusterClient,
		controllerFactory:     controllerFactory,
		eventRecorder:         recorder,
		metrics:               metrics,
		clusterLister:         clusterLister,
		orchestrationEnabled:  orchestrationEnabled,
		addNvidiaRuntimeClass: addNvidiaRuntimeClass,
	}
}

func getWorkloadFromSchedule(schedule *corev1.ConfigMap) (*unstructured.Unstructured, error) {
	manifestData, err := base64.StdEncoding.DecodeString(schedule.Data["manifest"])
	if err != nil {
		klog.Warningf("Cannot decode schedule.Data[manifest] from %s.%s: %s", schedule.GetNamespace(), schedule.GetName(), err)
		return nil, err
	}

	workload := &unstructured.Unstructured{}
	err = workload.UnmarshalJSON(manifestData)
	if err != nil {
		klog.Warningf("Cannot unmarshall schedule.Data[manifest] from %s.%s: %s", schedule.GetNamespace(), schedule.GetName(), err)
		return nil, err
	}
	return workload, nil
}

func (c *ScheduleController) Reconcile(ctx context.Context, req controllerruntime.Request) (controllerruntime.Result, error) {
	klog.V(3).Infof("Reconciling schedule %s", req.NamespacedName)
	schedule := &corev1.ConfigMap{}
	if err := c.cpClient.Get(ctx, req.NamespacedName, schedule); err != nil {
		// schedule no longer exist
		if errors.IsNotFound(err) {
			// We don't need to do anything
			klog.Warningf("%s not found %s", req.NamespacedName, err)
			return controllerruntime.Result{}, nil
		}
		klog.Errorf("cannot get %s : %s, re-queueing", req.NamespacedName, err)

		return controllerruntime.Result{}, err
	}

	workload, err := getWorkloadFromSchedule(schedule)
	if err != nil {
		if !schedule.DeletionTimestamp.IsZero() {
			klog.Warningf("Cannot decode deleting schedule %s: %v", req.NamespacedName, err)
			// Remove all finalizers on schedule. This way it can get deleted.
			if clearErr := c.clearScheduleFinalizers(ctx, schedule); clearErr != nil {
				klog.Warningf("cannot remove finalizers from deleting schedule %s: %v", req.NamespacedName, clearErr)
			} else {
				err = nil
			}
		}
		return controllerruntime.Result{}, err
	}

	if !schedule.DeletionTimestamp.IsZero() {
		klog.V(3).Infof("deleting objects associated with schedule %s", req.NamespacedName)
		result, err := c.DeleteWorkloadAndSchedule(ctx, schedule, workload)
		if err != nil {
			klog.Warningf("error in deleting workload: %v", err)
		}
		return result, err
	}

	klog.V(1).Infof("reconciling workload: (%s) %s/%s", workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName())

	if !c.orchestrationEnabled {
		klog.V(3).Infof("orchestration disabled; skipping apply for (%s) %s/%s",
			workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName())
		if err := c.addStatusControllerForSchedule(schedule); err != nil {
			return controllerruntime.Result{}, err
		}
		scheduleCopy := schedule.DeepCopy()
		patch := client.MergeFrom(schedule)
		scheduleCopy.Data["status"] = ScheduleDelegated
		if err := c.cpClient.Patch(ctx, scheduleCopy, patch); err != nil && !errors.IsNotFound(err) {
			return controllerruntime.Result{}, err
		}
		c.eventRecorder.Eventf(
			workload,
			nil,
			corev1.EventTypeNormal,
			EventReasonWorkloadScheduleDelegated,
			"schedule",
			"workload placement for %s/%s delegated to external orchestrator on cluster %s",
			workload.GetNamespace(), workload.GetName(), c.clusterName,
		)
		c.metrics.WorkloadActions.With(
			map[string]string{
				MetricLabelActionType:  MetricActionTypeScheduleDelegated,
				MetricLabelClusterName: c.clusterName,
			}).Add(1)
		return controllerruntime.Result{}, nil
	}

	klog.V(3).Infof("updating objects associated with schedule %s", req.NamespacedName)
	result, err := c.ApplyWorkloadAndSchedule(ctx, schedule, workload)
	if err != nil {
		c.eventRecorder.Eventf(
			workload,
			nil,
			corev1.EventTypeWarning,
			EventReasonWorkloadSchedulingFailed,
			"schedule",
			"workload scheduling in %s cluster failed with: %s", c.clusterName, err.Error(),
		)
		c.metrics.WorkloadActions.With(
			map[string]string{
				MetricLabelActionType:  MetricActionTypeScheduleFailed,
				MetricLabelClusterName: c.clusterName,
			}).Add(1)
		klog.Errorf(
			"applying schedule (%s) for workload (%s) %s/%s failed with: %s",
			req.NamespacedName, workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), err,
		)
		return result, err
	}

	if result.RequeueAfter > 0 {
		// The workload wasn't actually placed yet; requeue and retry later rather
		// than adding a status controller for a workload that doesn't exist yet.
		return result, nil
	}

	klog.V(3).Infof("checking whether to add status controller...")
	// only add the status controller after the workload is successfully applied
	// this makes sure the workload gvk is valid
	if err = c.addStatusControllerForSchedule(schedule); err != nil {
		return controllerruntime.Result{}, err
	} else {
		return controllerruntime.Result{}, nil
	}
}

func (c *ScheduleController) addStatusControllerForSchedule(schedule *corev1.ConfigMap) error {
	gvk := schema.GroupVersionKind{
		Group:   schedule.Data["group"],
		Version: schedule.Data["version"],
		Kind:    schedule.Data["kind"],
	}

	if !c.controllerFactory.DoesControllerExistForGvk(gvk) {
		klog.V(1).Infof("creating status controller for %s", gvk.String())
		return c.controllerFactory.AddControllerForGvk(gvk)
	}
	return nil
}

func (c *ScheduleController) DeleteWorkloadAndSchedule(
	ctx context.Context,
	schedule *corev1.ConfigMap,
	workload *unstructured.Unstructured,
) (controllerruntime.Result, error) {
	klog.V(3).Infof("attempting to delete schedule %s/%s and workload (%s) %s/%s", schedule.GetNamespace(),
		schedule.GetName(), workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName())

	runningWorkloadName := types.NamespacedName{Namespace: workload.GetNamespace(), Name: workload.GetName()}
	if workload.GetKind() == StatefulSetKind &&
		IsMultiClusterSpreadAnnotation(workload.GetAnnotations()[SpreadAcrossAnnotation]) {
		// StatefulSets spread across multiple clusters need different names in each cluster
		runningWorkloadName.Name = workload.GetName() + "-" + c.clusterName
		workload.SetName(runningWorkloadName.Name)
	}
	runningWorkload := workload.DeepCopy() // Need copy for Get operation to avoid modifying original
	runningWorkloadErr := c.clusterClient.Get(ctx, runningWorkloadName, runningWorkload)

	// Use background propagation to ensure all sub-objects are deleted.
	if err := c.clusterClient.Delete(
		ctx,
		workload,
		client.PropagationPolicy(metav1.DeletePropagationBackground),
	); err != nil {
		// if not found, we need to continue rather than return an error here
		if !errors.IsNotFound(err) {
			klog.Warningf("error (%s) during deleting workload %s, requeueing", err, workload.GetName())
			return controllerruntime.Result{}, err
		}
		klog.V(3).Infof("Deleted workload successfully (%s) %s/%s", workload.GroupVersionKind(),
			workload.GetNamespace(), workload.GetName())
	}
	klog.V(1).Infof(
		"workload (%s) %s/%s deleted from workload cluster",
		workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(),
	)

	if IsRayMultiClusterSpreadObject(workload) && runningWorkloadErr == nil {
		klog.V(1).Infof("workload (%s) %s/%s is Ray multi-cluster spread; cleanup spread objects",
			workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName())
		err := CleanupRayMultiClusterSpreadObjects(ctx, c.cpClient, c.clusterClient, c.clusterName, runningWorkload)
		if err != nil {
			klog.Warningf("error cleaning up Ray multi-cluster spread for workload (%s) %s/%s: %s",
				workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), err)
		}
	}

	// If NIMService w/global service annotation, cleanup the service dupes on other workload clusters
	if workload.GetKind() == NIMServiceKind {
		CleanupNIMServiceGlobalServiceSpread(ctx, c.cpClient, c.cpClusterClient, c.clusterLister, c.clusterName, workload)
	}

	if len(schedule.Finalizers) > 0 {
		if err := c.clearScheduleFinalizers(ctx, schedule); err != nil {
			return controllerruntime.Result{}, err
		}
	}
	// Skip emitting the event if the workload's namespace is itself being torn down
	// concurrently (e.g., as another member of the same scheduling group).  The Event
	// object would be created in that namespace too, the API server rejects it as
	// forbidden, and client-go's structured event recorder logs that rejection as an
	// Error unconditionally (unlike the legacy recorder, it does not special-case
	// NamespaceTerminating), producing log noise for an expected race.
	if !c.isNamespaceTerminating(ctx, workload.GetNamespace()) {
		c.eventRecorder.Eventf(
			workload,
			nil,
			corev1.EventTypeNormal,
			EventReasonWorkloadScheduleDeleted,
			"schedule",
			"workload scheduled deleted in %s cluster", c.clusterName,
		)
	}
	c.metrics.WorkloadActions.With(
		map[string]string{
			MetricLabelActionType:  MetricActionTypeScheduleDeleted,
			MetricLabelClusterName: c.clusterName,
		}).Add(1)

	return controllerruntime.Result{}, nil
}

// isNamespaceTerminating reports whether namespace (in the workload cluster) is
// missing or has a DeletionTimestamp set. A cluster-scoped workload has an empty
// namespace and is treated as not terminating.
func (c *ScheduleController) isNamespaceTerminating(ctx context.Context, namespace string) bool {
	if namespace == "" {
		return false
	}
	ns := &corev1.Namespace{}
	if err := c.clusterClient.Get(ctx, types.NamespacedName{Name: namespace}, ns); err != nil {
		// Treat "can't confirm the namespace is alive" (NotFound or otherwise) the
		// same as terminating, since we're about to emit an event scoped to it.
		return true
	}
	return ns.DeletionTimestamp != nil
}

// isNamespaceMissingError reports whether err is the API server rejecting an
// object create specifically because its target namespace is unavailable
// (rather than some other creation failure) -- either because the namespace
// doesn't exist at all, or because it exists but is terminating. The
// kube-apiserver's namespace lifecycle admission plugin returns a NotFound
// StatusError with Details.Kind == "namespaces" in the first case, and a
// Forbidden StatusError with a NamespaceTerminatingCause status cause in the
// second.
func isNamespaceMissingError(err error, namespace string) bool {
	if namespace == "" {
		return false
	}
	if errors.HasStatusCause(err, corev1.NamespaceTerminatingCause) {
		return true
	}
	if !errors.IsNotFound(err) {
		return false
	}
	statusErr, ok := err.(*errors.StatusError)
	if !ok || statusErr.ErrStatus.Details == nil {
		return false
	}
	return statusErr.ErrStatus.Details.Kind == "namespaces"
}

func (c *ScheduleController) clearScheduleFinalizers(ctx context.Context, schedule *corev1.ConfigMap) error {
	patch := client.MergeFrom(schedule.DeepCopy())
	schedule.Finalizers = nil
	if err := c.cpClient.Patch(ctx, schedule, patch); err != nil {
		return err
	}
	klog.V(1).Infof(
		"finalizer %s removed from schedule %s/%s in the Nova Control Plane",
		ScheduleFinalizer, schedule.GetNamespace(), schedule.GetName(),
	)
	return nil
}

// nolint:cyclop
func (c *ScheduleController) ApplyWorkloadAndSchedule(ctx context.Context, schedule *corev1.ConfigMap, workload *unstructured.Unstructured) (controllerruntime.Result, error) {

	// if c.addNvidiaRuntimeClass and workload requires NVIDIA GPU resources, add runtimeClassName:nvidia to workload.
	// Note that the field is being added to the incoming workload object so that it will be added on the Create path
	// and retained on the Update path.  On the create path, the Agent creates the workload item in the cluster w/the
	// field injected.  On the update path, the Agent sees the incoming workload from the CP as already having the field
	// (which it does on the target cluster) and hence only considers updating other fields that are supported for update.
	if c.addNvidiaRuntimeClass && IsPodRequestKind(workload.GetKind()) {
		returnPlacedReqs := false
		podRequests, _ := // Note: second return value not populated when returnPlacedReqs is false
			GetPodRequestsFromObject(ctx, workload, workload.GroupVersionKind(), c.clusterName, returnPlacedReqs)

		for _, podRequest := range podRequests {
			_, limits := PodRequestsAndLimits(podRequest.PodSpec)
			if gpuNvidiaLimit, ok := limits[kubernetes.NvidiaGPULabel]; (ok && gpuNvidiaLimit.Value() > 0) ||
				totalMIGRequested(limits) > 0 { // TODO: add check for NVIDIA GPU DRA requests?
				klog.V(3).Infof("Workload %v requires NVIDIA GPUs; adding runtimeClassName:nvidia", workload)
				err := AddNvidiaRuntimeClassName(workload)
				if err != nil {
					klog.Warningf("Adding runtimeClassName:nvidia to workload %s/%s failed: %s",
						workload.GetNamespace(), workload.GetName(), err)
				}
			}
		}
	}

	obj := workload.DeepCopy()

	objName := types.NamespacedName{
		Namespace: obj.GetNamespace(),
		Name:      obj.GetName(),
	}
	if workload.GetKind() == StatefulSetKind &&
		IsMultiClusterSpreadAnnotation(workload.GetAnnotations()[SpreadAcrossAnnotation]) {
		// StatefulSets spread across multiple clusters need different names in each cluster
		objName.Name = obj.GetName() + "-" + c.clusterName
		obj.SetName(objName.Name)
	}

	if err := c.clusterClient.Get(ctx, objName, obj); err != nil {
		if !errors.IsNotFound(err) {
			return controllerruntime.Result{}, err
		}

		// create new workload if not found

		if err := c.clusterClient.Create(ctx, obj); err != nil {
			if isNamespaceMissingError(err, objName.Namespace) {
				// The workload's namespace doesn't exist in the workload cluster.
				// This may be because another member of the same scheduling group
				// (e.g., the Namespace object itself) hasn't been placed yet, which is
				// an expected, transient race rather than a failure.  Avoid reporting
				// this as a "creation failed" error, which would trigger a noisy
				// WorkloadSchedulingFailed Warning event and a "Reconciler error" log
				// from controller-runtime on every expontial-backoff error retry; instead
				// requeueAfter a time delay with an info log until the namespace is available.
				klog.V(2).Infof(
					"namespace %q for workload (%s) %s/%s not available in %s cluster; requeueing",
					objName.Namespace, workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), c.clusterName,
				)
				return controllerruntime.Result{RequeueAfter: NamespaceNotReadyRequeueInterval}, nil
			}
			return controllerruntime.Result{}, fmt.Errorf("workload (%s) %s/%s creation failed with: %w",
				workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), err,
			)
		}
		klog.V(1).Infof("workload (%s) %s/%s created in the workload cluster",
			workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName())
		c.eventRecorder.Eventf(
			workload,
			nil,
			corev1.EventTypeNormal,
			EventReasonWorkloadScheduleCreated,
			"schedule",
			"workload scheduled successfully in %s cluster", c.clusterName,
		)
		c.metrics.WorkloadActions.With(
			map[string]string{
				MetricLabelActionType:  MetricActionTypeScheduleCreated,
				MetricLabelClusterName: c.clusterName,
			}).Add(1)

	} else if _, existingObjIsNovaScheduled := obj.GetLabels()[ScheduleLabelKey]; existingObjIsNovaScheduled {
		// else if running workload was Nova-scheduled, update the workload
		klog.V(4).Infof("Updating obj(%+v) to workload(%+v)", obj, workload)
		workload.SetResourceVersion(obj.GetResourceVersion())
		klog.V(3).Infof(
			"updating workload (%s) %s/%s",
			workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(),
		)
		switch workload.GetKind() {
		case JobKind:
			if err := c.updateJobSpec(ctx, obj, workload); err != nil {
				klog.Warningf("updating Job %s/%s failed: %s",
					workload.GetNamespace(), workload.GetName(), err)
				return controllerruntime.Result{}, nil
			}

		case PodKind:
			if err := c.updatePodSpec(ctx, obj, workload); err != nil {
				klog.Warningf("updating Pod %s/%s failed: %s",
					workload.GetNamespace(), workload.GetName(), err)
				return controllerruntime.Result{}, nil
			}

		case PersistentVolumeClaimKind:
			if err := c.updatePVCSpec(ctx, obj, workload); err != nil {
				klog.Warningf("updating PersistentVolumeClaim %s/%s failed: %s",
					workload.GetNamespace(), workload.GetName(), err)
				return controllerruntime.Result{}, nil
			}

		default:
			patch := client.MergeFrom(obj.DeepCopy())
			if err := c.clusterClient.Patch(ctx, workload, patch); err != nil {
				klog.V(4).Infof("Error updating obj(%+v) to workload(%+v)", obj, workload)
				return controllerruntime.Result{}, fmt.Errorf("updating workload (%s) %s/%s in the workload cluster failed: %w",
					workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), err)
			}
		}

		c.eventRecorder.Eventf(
			workload,
			nil,
			corev1.EventTypeNormal,
			EventReasonWorkloadScheduleUpdated,
			"schedule",
			"workload updated in %s cluster", c.clusterName,
		)
		c.metrics.WorkloadActions.With(
			map[string]string{
				MetricLabelActionType:  MetricActionTypeScheduleUpdated,
				MetricLabelClusterName: c.clusterName,
			}).Add(1)
	} else {
		// Existing object being adopted by Nova; only update labels and annotations
		klog.V(2).Infof("Existing object %s/%s being adopted by Nova", obj.GetNamespace(), obj.GetName())
		mutableFields := []string{}
		err := c.updateObjSpec(ctx, obj, workload, mutableFields)
		if err != nil {
			klog.Warningf("updating existing object %s/%s being adopted by Nova failed: %s",
				obj.GetNamespace(), obj.GetName(), err)
			return controllerruntime.Result{}, nil
		}
	}

	hasFinalizer := controllerutil.ContainsFinalizer(schedule, ScheduleFinalizer)
	statusApplied := schedule.Data != nil && schedule.Data["status"] == ScheduleApplied
	if hasFinalizer && statusApplied {
		klog.V(4).Infof("schedule %s/%s already has finalizer and status is %s, skipping update",
			schedule.Namespace, schedule.Name, ScheduleApplied)
		return controllerruntime.Result{}, nil
	}

	// Create a copy for modification
	scheduleCopy := schedule.DeepCopy()
	patch := client.MergeFrom(schedule)
	scheduleCopy.Data["status"] = ScheduleApplied
	controllerutil.AddFinalizer(scheduleCopy, ScheduleFinalizer)

	if err := c.cpClient.Patch(ctx, scheduleCopy, patch); err != nil {
		if errors.IsNotFound(err) {
			// Schedule was deleted, nothing to do
			return controllerruntime.Result{}, nil
		}
		// Requeue on conflict or any other error
		return controllerruntime.Result{},
			fmt.Errorf("failed to update schedule: %w", err)
	}

	return controllerruntime.Result{}, nil
}

func (c *ScheduleController) updateObjSpec(
	ctx context.Context,
	existingObj, newObj *unstructured.Unstructured,
	mutableFields []string,
) error {
	// Create patch BEFORE modifying the object
	patch := client.MergeFrom(existingObj.DeepCopy())

	// Update labels and annotations
	existingObj.SetLabels(newObj.GetLabels())
	existingObj.SetAnnotations(newObj.GetAnnotations())

	existingSpec, _, err := unstructured.NestedMap(existingObj.Object, "spec")
	if err != nil {
		return fmt.Errorf("error getting existing obj spec: %v", err)
	}

	newSpec, _, err := unstructured.NestedMap(newObj.Object, "spec")
	if err != nil {
		return fmt.Errorf("error getting new obj spec: %v", err)
	}

	// Update mutable scalar fields
	for _, field := range mutableFields {
		if value, found := newSpec[field]; found {
			existingSpec[field] = value
		}
	}

	if existingObj.GetKind() == PodKind {
		// Update container images
		if err := updateContainerImages(existingSpec, newSpec, "containers"); err != nil {
			return fmt.Errorf("error updating containers: %v", err)
		}
		if err := updateContainerImages(existingSpec, newSpec, "initContainers"); err != nil {
			return fmt.Errorf("error updating initContainers: %v", err)
		}
	}

	if err := unstructured.SetNestedMap(existingObj.Object, existingSpec, "spec"); err != nil {
		return fmt.Errorf("error setting updated obj spec: %v", err)
	}

	return c.clusterClient.Patch(ctx, existingObj, patch)
}

func (c *ScheduleController) updateJobSpec(ctx context.Context, existingJob, newJob *unstructured.Unstructured) error {
	mutableFields := []string{
		"parallelism",
		"backoffLimit",
		"activeDeadlineSeconds",
		"ttlSecondsAfterFinished",
	}
	// TODO: handle special case mutability for indexed jobs completions and suspended jobs

	return c.updateObjSpec(ctx, existingJob, newJob, mutableFields)
}

func (c *ScheduleController) updatePodSpec(ctx context.Context, existingPod, newPod *unstructured.Unstructured) error {
	mutableFields := []string{
		"activeDeadlineSeconds",
		"tolerations",
		"terminationGracePeriodSeconds",
	}

	return c.updateObjSpec(ctx, existingPod, newPod, mutableFields)
}

func (c *ScheduleController) updatePVCSpec(ctx context.Context, existingPVC, newPVC *unstructured.Unstructured) error {
	// Create patch BEFORE modifying the object
	patch := client.MergeFrom(existingPVC.DeepCopy())

	// For bound PVCs, only resources.requests and volumeAttributesClassName are mutable
	mutableFields := []string{
		"volumeAttributesClassName",
	}

	// Handle resources.requests specially - it's a nested field
	existingSpec, _, err := unstructured.NestedMap(existingPVC.Object, "spec")
	if err != nil {
		return fmt.Errorf("error getting existing PVC spec: %v", err)
	}

	newSpec, _, err := unstructured.NestedMap(newPVC.Object, "spec")
	if err != nil {
		return fmt.Errorf("error getting new PVC spec: %v", err)
	}

	// Update mutable scalar fields
	for _, field := range mutableFields {
		if value, found := newSpec[field]; found {
			existingSpec[field] = value
		}
	}

	// Handle resources.requests
	updatePVCResourceRequests(existingSpec, newSpec)

	if err := unstructured.SetNestedMap(existingPVC.Object, existingSpec, "spec"); err != nil {
		return fmt.Errorf("error setting updated PVC spec: %v", err)
	}

	return c.clusterClient.Patch(ctx, existingPVC, patch)
}

// updatePVCResourceRequests updates the resource requests from newSpec to existingSpec
func updatePVCResourceRequests(existingSpec, newSpec map[string]interface{}) {
	newResources, found := newSpec["resources"]
	if !found {
		return
	}

	newResourcesMap, ok := newResources.(map[string]interface{})
	if !ok {
		return
	}

	existingResources, found := existingSpec["resources"]
	if !found {
		return
	}

	existingResourcesMap, ok := existingResources.(map[string]interface{})
	if !ok {
		return
	}

	mergePVCResourceRequests(existingResourcesMap, newResourcesMap)
}

// mergePVCResourceRequests merges the new resource requests into existing ones
func mergePVCResourceRequests(existingResourcesMap, newResourcesMap map[string]interface{}) {
	newRequests, found := newResourcesMap["requests"]
	if !found {
		return
	}

	newRequestsMap, ok := newRequests.(map[string]interface{})
	if !ok {
		if existingResourcesMap["requests"] == nil {
			existingResourcesMap["requests"] = make(map[string]interface{})
		}
		return
	}

	if existingResourcesMap["requests"] == nil {
		existingResourcesMap["requests"] = make(map[string]interface{}, len(newRequestsMap))
	}

	existingRequests, ok := existingResourcesMap["requests"].(map[string]interface{})
	if !ok {
		return
	}

	for key, value := range newRequestsMap {
		existingRequests[key] = value
	}
}

func updateContainerImages(existingSpec, newSpec map[string]interface{}, containerType string) error {
	existingContainers, _, _ := unstructured.NestedSlice(existingSpec, containerType)
	newContainers, _, _ := unstructured.NestedSlice(newSpec, containerType)

	if len(existingContainers) != len(newContainers) {
		return nil
	}

	for i := range existingContainers {
		existing := existingContainers[i].(map[string]interface{})
		new := newContainers[i].(map[string]interface{})

		if newImage, ok := new["image"]; ok {
			existing["image"] = newImage
		}
	}

	if err := unstructured.SetNestedSlice(existingSpec, existingContainers, containerType); err != nil {
		return fmt.Errorf("error setting %s: %v", containerType, err)
	}
	return nil
}

func (c *ScheduleController) WithControllerManager(mgr controllerruntime.Manager) error {
	return controllerruntime.NewControllerManagedBy(mgr).
		For(&corev1.ConfigMap{}).
		WithEventFilter(predicate.ResourceVersionChangedPredicate{}).
		WithEventFilter(shouldTriggerScheduling(c.clusterName)).
		Named("schedule-configmap").
		Complete(c)
}

func shouldTrigger(schedule *corev1.ConfigMap, clusterName string) bool {
	if schedule.GetNamespace() != clusterNamespace(clusterName) {
		// the schedule object is for some other cluster, we should ignore it in this cluster
		return false
	}
	pendingStatus := schedule.Data != nil && schedule.Data["status"] == SchedulePending
	isMarkedDeletion := !schedule.DeletionTimestamp.IsZero()
	return pendingStatus || isMarkedDeletion
}

func shouldTriggerScheduling(clusterName string) predicate.Funcs {
	return predicate.Funcs{
		CreateFunc: func(event event.CreateEvent) bool {
			schedule := event.Object.(*corev1.ConfigMap)
			klog.V(3).Infof("%s is created", schedule.Name)
			return shouldTrigger(schedule, clusterName)
		},
		UpdateFunc: func(event event.UpdateEvent) bool {
			schedule := event.ObjectNew.(*corev1.ConfigMap)
			klog.V(3).Infof("%s is updated", schedule.Name)
			return shouldTrigger(schedule, clusterName)
		},
		DeleteFunc: func(event event.DeleteEvent) bool {
			schedule := event.Object.(*corev1.ConfigMap)
			klog.V(3).Infof("%s is deleted, ignore", schedule.Name)
			return false
		},
	}
}
