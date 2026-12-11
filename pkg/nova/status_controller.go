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
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
)

// StatusController runs as part of the Nova agent on all workload clusters
// and is responsible for sending status of workloads to the Nova CP
// It is triggered whenever there is an update to the workload status (i.e.
// the reconcile function is invoked). Triggers are defined in the
// WithControllerManager method of this controller. Changes to Spec of a workload
// will not trigger reconciliation by this controller
type StatusController struct {

	// clusterClient is the client to access workload cluster's API server
	clusterClient client.Client

	// cpClient is the client to access Nova control plane's API server
	cpClient client.Client

	// cpClusterClient is the client used to fetch Nova cluster information
	cpClusterClient elotlclientset.Interface

	// gvk is the GroupVersionKind of the k8s object that this instance of the status controller monitors
	gvk schema.GroupVersionKind

	// name is passed to controller-runtime's Named() so that a status controller for a
	// gvk can be torn down (e.g. its backing CRD was deleted from the workload cluster,
	// see RemoveControllerForGvk) and later re-added without colliding with
	// controller-runtime's process-global controller name registry, which never forgets
	// a name once used and would otherwise reject a second controller for the same gvk.
	name string

	// clusterName is the name of the workload cluster on which this status controller is running
	clusterName string

	recorder events.EventRecorder

	// AgentMetrics track number of workload actions and reschedule actions initiated by
	// Nova on all k8s objects managed by this Status Controller on the workload cluster it is running on.
	// So, this makes the Status controller responsible for:
	// a) status of k8s objects scheduled on its workload cluster
	// b) triggering reschedule action based on statuses it observes
	// c) recording of reschedule actions performed by this status controller for all the k8s objects that
	//    it manages
	// Note: This status controller only updates RescheduleActions field of these metrics and doesn't
	// update WorkloadActions field of AgentMetrics
	// AgentMetrics could also be thought of as WorkloadClusterSpecificSchedulingMetrics
	// TBD: When this controller gets restarted, will the metrics values be reset or does the Prometheus
	// export handle this in some way?
	metrics *AgentMetrics

	clusterLister clusterlisterv1alpha1.ClusterLister

	// reschedulingEnabled controls whether the agent triggers rescheduling to a new cluster
	// when a workload has insufficient resources on the current cluster.
	reschedulingEnabled bool

	// rescheduleInitialDelay overrides RescheduleInitialDelay when non-zero.
	rescheduleInitialDelay time.Duration
}

func (s *StatusController) getRescheduleInitialDelay() time.Duration {
	if s.rescheduleInitialDelay > 0 {
		return s.rescheduleInitialDelay
	}
	return RescheduleInitialDelay
}

type RescheduleErr struct {
	err error
}

func (re *RescheduleErr) Error() string {
	return fmt.Sprintf("schedule reconciling failed with: %s", re.err.Error())
}

const (
	RescheduleRequeue   = 30 * time.Second
	ReschedToAnnotation = "nova.elotl.co/rescheduled-to"

	// Set true for a Cilium ClusterMesh global service, i.e., one requesting cross-cluster visibility
	CiliumGlobalServiceAnnotation = "service.cilium.io/global"

	// Set on Cilium ClusterMesh global service when duplicated from source cluster
	GlobalServiceDupeAnnotation = "nova.elotl.co/global-service-dupe"

	// Well-known label indicating the name of a higher-level application that this K8s object is part of.
	AppPartOfLabel = "app.kubernetes.io/part-of"

	// Label value for objects derived from a NIMService
	NIMServiceAppLabelValue = "nim-service"

	// Label key for objects derived from custom resource name
	LeaderWorkerSetNameLabel       = "leaderworkerset.sigs.k8s.io/name"
	DynamoGraphDeploymentNameLabel = "nvidia.com/dynamo-graph-deployment-name"
	JobsetNameLabel                = "jobset.sigs.k8s.io/jobset-name"
	PyTorchJobNameLabel            = "training.kubeflow.org/job-name"
	InferenceServiceNameLabel      = "serving.kserve.io/inferenceservice"

	// Luna adds a pod "NodeAddRequest" event when it issues a cloud request to add a node to the cluster.
	// Luna adds a pod "NodeAddRequestWarning" event when it can't find an appropriate node type to add to the cluster.
	LunaNodeAddRqstEventName   = "NodeAddRequest"
	LunaNoNodeAddRqstEventName = "NodeAddRequestWarning"
)

// For workload objects existing in the workload cluster, agent status controller Reconcile method comprises 3 tasks:
//
//	Handles various workload multi-cluster spread scenarios
//	Updates workload object status in control plane (not relevant to event objects, which are used in resched trigger)
//	Checks if status change in a nova-scheduled object or related event should trigger group placement rescheduling.
//
// nolint:cyclop
func (s *StatusController) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	klog.V(3).Infof("Reconciling status of (%s) %s", s.gvk, req.NamespacedName)

	// ******************************
	// Fetch workload (nova-scheduled k8s object) if exists in workload cluster; else skip reconcile

	workloadObject := newEmptyUnstructured(s.gvk)
	workloadName := types.NamespacedName{
		Namespace: req.Namespace,
		Name:      req.Name,
	}

	if err := s.clusterClient.Get(ctx, workloadName, workloadObject); err != nil {
		if apierrors.IsNotFound(err) {
			// This may happen if workload was deleted immediately after status change
			klog.V(3).Infof("workload object %s not found in workload cluster", workloadName.String())
			// if it's deleted in workload cluster, we need to remove a statusCM from CP cluster
			cmSelector := labels.Everything()
			nameReq, err := labels.NewRequirement(MergeStatusLabelOrigin, selection.Equals, []string{elotlk8s.ComputeHashFromString(workloadName.Name)})
			if err != nil {
				klog.Error(err)
				return reconcile.Result{}, err
			}
			namespaceReq, err := labels.NewRequirement(MergeStatusLabelNamespace, selection.Equals, []string{workloadName.Namespace})
			if err != nil {
				klog.Error(err)
				return reconcile.Result{}, err
			}
			clusterOriginReq, err := labels.NewRequirement(MergeStatusClusterOrigin, selection.Equals, []string{s.clusterName})
			if err != nil {
				klog.Error(err)
				return reconcile.Result{}, err
			}
			cmSelector = cmSelector.Add(*nameReq, *namespaceReq, *clusterOriginReq)
			err = s.cpClient.DeleteAllOf(ctx, &corev1.ConfigMap{}, &client.DeleteAllOfOptions{
				ListOptions: client.ListOptions{
					Namespace:     SpecialNamespaceForStatusCMs,
					LabelSelector: cmSelector,
				},
			})
			if err != nil {
				klog.Warningf("deleteAllOf %s failed with %s", cmSelector, err)
			} else {
				klog.V(2).Infof("all configmaps matching %s selector deleted (workload: (%s) %s)", cmSelector.String(), s.gvk, req.NamespacedName)
			}
			return controllerruntime.Result{}, nil
		}
		klog.V(2).Infof("re-queueing %s because of err %s", req.NamespacedName, err)
		return controllerruntime.Result{}, err
	}

	// ******************************
	// Handle various workload multi-cluster spread scenarios

	workloadSpreadAcrossAnnotationVal := workloadObject.GetAnnotations()[SpreadAcrossAnnotation]

	// If Ray multi-cluster spread worker, relocate if unschedulable and should be on another cluster
	if isRayMultiClusterSpreadWorker(workloadObject) {
		triggered, _ := podRescheduleTriggerPending(workloadObject)
		if !triggered {
			return controllerruntime.Result{}, nil
		}
		workloadObject.SetAnnotations(delAnnotation(workloadObject.GetAnnotations(), SpreadAcrossAnnotation))
		err := s.relocateMultiClusterRayWorker(ctx, workloadObject, workloadName.String(), workloadSpreadAcrossAnnotationVal)
		return controllerruntime.Result{}, err
	}

	// If Ray multi-cluster spread head service, dupe to other workload clusters expected to run workers
	if isRayMultiClusterSpreadHeadService(workloadObject) {
		workloadObject.SetAnnotations(delAnnotation(workloadObject.GetAnnotations(), SpreadAcrossAnnotation))
		err := s.spreadMultiClusterRayHeadService(ctx, workloadObject, workloadName.String(), workloadSpreadAcrossAnnotationVal)
		return controllerruntime.Result{}, err
	}

	// If placeholder pod being deleted, remove corresponding remote pod and finalizer from placeholder pod
	if !workloadObject.GetDeletionTimestamp().IsZero() && slices.Contains(workloadObject.GetFinalizers(), placeholderFinalizer) {
		reschedCluster := workloadObject.GetAnnotations()[ReschedToAnnotation]
		if len(reschedCluster) > 0 {
			uc := workloadObject.UnstructuredContent()
			pod := &corev1.Pod{}
			_ = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, pod)
			_ = PrepareForPlaceholderDelete(ctx, s.cpClient, s.clusterClient, s.clusterName, reschedCluster, pod)
		}
		return controllerruntime.Result{}, nil
	}

	// If Nova-scheduled multi-cluster spread Ray object, check for pending pods or desired scale-down
	if IsRayMultiClusterSpreadObject(workloadObject) {
		requeue, pendingPods := s.getRayClusterPendingPods(ctx, workloadObject.GetName(), workloadObject.GetNamespace())
		if requeue {
			return controllerruntime.Result{RequeueAfter: time.Second * 5}, nil
		}
		// Handle pending worker pods deployed before multicluster schedule
		if len(pendingPods) > 0 {
			podsRelocated := false
			for _, pod := range pendingPods {
				podSpreadAnnotationVal := pod.GetAnnotations()[SpreadAcrossAnnotation]
				if !IsRayMultiClusterSpreadAnnotation(podSpreadAnnotationVal) {
					klog.V(2).Infof("Handle pending pod %s in multi-cluster Ray object not marked for spread",
						pod.Name)
					unstrPod, _ := toUnstructured(pod)
					unstrPod.SetKind(PodKind)
					unstrPod.SetAPIVersion("v1")
					err := s.relocateMultiClusterRayWorker(ctx, unstrPod, pod.Name, workloadSpreadAcrossAnnotationVal)
					if err == nil {
						podsRelocated = true
					}
				}
			}
			if podsRelocated {
				rayHeadService, err := s.getRayHeadService(ctx, workloadObject.GetName(), workloadObject.GetNamespace())
				if err != nil {
					klog.Errorf("Error getting ray head service for workload %s: %s", workloadName.String(), err)
				} else {
					klog.V(2).Info("Handle service for pending pods in multi-cluster Ray obj not marked for spread")
					unstrService, _ := toUnstructured(rayHeadService)
					unstrService.SetKind(ServiceKind)
					unstrService.SetAPIVersion("v1")
					err := s.spreadMultiClusterRayHeadService(ctx, unstrService, rayHeadService.Name,
						workloadSpreadAcrossAnnotationVal)
					if err != nil {
						klog.Errorf("Error spreading ray head service for workload %s: %s",
							workloadName.String(), err)
					}
				}
			}
		}
		if len(pendingPods) == 0 {
			desiredWorkers, availableWorkers := getDesiredAndAvailableRayWorkers(workloadObject)
			if desiredWorkers < availableWorkers {
				excessReplicas := availableWorkers - desiredWorkers
				rayClusterName := getRayClusterName(workloadObject)
				placeholderPods, err := getRayClusterPlaceholderPods(
					ctx, s.clusterClient, workloadObject.GetNamespace(), rayClusterName)
				if err == nil {
					klog.V(2).Infof("Scale-down of %d workers for multi-cluster raycluster %s w/%d placeholders",
						excessReplicas, rayClusterName, len(placeholderPods))
					delRayClusterPlaceholderPods(
						ctx, s.cpClient, s.clusterClient, s.clusterName, placeholderPods, int(excessReplicas))
				}
			}
		}
	}

	// If workload object is non-duplicate service associated w/a NIMService that has the cilium global annotation,
	// then dupe the service w/GlobalServiceDupeAnnotation added to the other workload clusters.
	if isNIMServiceGlobalService(workloadObject) {
		klog.V(2).Infof("Duplicating NIMService global service %s/%s to other workload clusters",
			workloadObject.GetNamespace(), workloadObject.GetName())
		clusterList, err := s.clusterLister.List(labels.Everything())
		if err != nil {
			klog.Warningf("error getting cluster list for NIMService global service duplication (%s) %s/%s: %s",
				workloadObject.GetKind(), workloadObject.GetNamespace(), workloadObject.GetName(), err)
		} else {
			annotations := workloadObject.GetAnnotations()
			annotations[GlobalServiceDupeAnnotation] = s.clusterName
			workloadObject.SetAnnotations(annotations)
			for _, cluster := range clusterList {
				if cluster.Name != s.clusterName {
					klog.V(2).Infof("Duplicating NIMService global service %s/%s to workload cluster %s",
						workloadObject.GetNamespace(), workloadObject.GetName(), cluster.GetName())
					if err := s.schedMultiClusterWorkloadObject(ctx, workloadObject, workloadObject.GetName(),
						cluster.Name); err != nil {
						klog.Warningf("error duplicating NIMService global service %s/%s to workload cluster %s: %s",
							workloadObject.GetNamespace(), workloadObject.GetName(), cluster.Name, err)
					}
				}
			}
		}
	}

	// ******************************
	// Update workload object status in control plane (not relevant to event objects, which are used in resched trigger))

	if workloadObject.GetKind() != EventKind {
		// check if nova-scheduled k8s object exists in CP cluster
		cpWorkloadObject := newEmptyUnstructured(s.gvk)
		cpWorkloadName := workloadName
		if workloadObject.GetKind() == StatefulSetKind &&
			IsMultiClusterSpreadAnnotation(workloadObject.GetAnnotations()[SpreadAcrossAnnotation]) {
			// StatefulSets spread across multiple clusters have clusterName suffixes in each cluster
			cpWorkloadName.Name = strings.TrimSuffix(workloadName.Name, "-"+s.clusterName)
		}
		if err := s.cpClient.Get(ctx, cpWorkloadName, cpWorkloadObject); err != nil {
			if apierrors.IsNotFound(err) {
				klog.V(3).Infof("workload %s not found in nova cluster", cpWorkloadName.String())
				return controllerruntime.Result{}, nil
			}
			klog.V(2).Infof("re-queueing %s because of err %s", req.NamespacedName, err)
			return controllerruntime.Result{}, err
		}

		// if object was spread product, let's not update it's status directly,
		// instead we will create a status ConfigMap in Nova Control Plane
		// elotl-status-merges namespace.
		// Note: (Pawel 05/24) Status configmap is created for each spread object scheduled through Nova
		// The elotl-status-merges namespace is used instead of the workload cluster's namespace
		// on the Nova control plane, because for status merging from spread objects on different
		// clusters, we don't want to have to access different namespaces.
		if _, ok := workloadObject.GetAnnotations()[MergeStatusTrialAnnotation]; ok {
			klog.V(3).Infof("workload (%s) %s is spread across multiple clusters, creating statusCM", s.gvk, cpWorkloadName)
			err := s.createOrUpdateStatusCM(ctx, cpWorkloadName.Name, workloadObject)
			if err != nil {
				klog.Errorf("s.createOrUpdateStatusCM: %s", err)
			}
			return reconcile.Result{}, err
		}

		// Note: In v1, status handling for spread and non-spread objects has been unified
		// and is not different like in Nova v0

		// Handling status for non-spread k8s objects

		if !cpWorkloadObject.GetDeletionTimestamp().IsZero() {
			// if workload object in nova is in the middle of deletion, there is no reason to update status
			klog.V(3).Infof("workload object (%s) %s is being deleted in the Nova Control Plane", s.gvk, cpWorkloadName)
			return controllerruntime.Result{}, nil
		}

		// check if schedule for this object for this workload cluster still exists
		scheduleName := scheduleName(cpWorkloadObject.GetKind(), cpWorkloadObject.GetNamespace(), cpWorkloadObject.GetName())
		cm := &corev1.ConfigMap{}
		err := s.cpClient.Get(ctx, types.NamespacedName{Name: scheduleName, Namespace: clusterNamespace(s.clusterName)}, cm)
		if err != nil {
			if apierrors.IsNotFound(err) {
				// if Schedule does not exist, we skip any updates to Status of this k8s object
				return controllerruntime.Result{}, nil
			}
			// if there is an error retrieving Schedule for this current k8s object whose status changes
			// we requeue event
			return controllerruntime.Result{}, err
		}

		// Copy status of object from workload cluster to control plane for non-spread objects
		copyStatus(workloadObject, cpWorkloadObject)

		// Update workload object in Nova CP with new status
		klog.V(2).Infof("detected change of workload (%s) %s status in the workload cluster", s.gvk, cpWorkloadName)
		err = s.cpClient.Status().Update(ctx, cpWorkloadObject)
		if err != nil {
			// Handle conflict errors by re-fetching and retrying
			if apierrors.IsConflict(err) {
				klog.Infof("Conflict updating workload %s status, re-fetching and retrying", cpWorkloadName)

				// Re-fetch the latest version of the control plane object
				latestCpWorkloadObject := cpWorkloadObject.DeepCopy()
				if fetchErr := s.cpClient.Get(ctx, cpWorkloadName, latestCpWorkloadObject); fetchErr != nil {
					klog.Errorf("failed to re-fetch workload %s after conflict: %s", cpWorkloadName, fetchErr)
					return controllerruntime.Result{}, fetchErr
				}

				// Re-copy status with the latest object
				copyStatus(workloadObject, latestCpWorkloadObject)

				// Retry the status update
				retryErr := s.cpClient.Status().Update(ctx, latestCpWorkloadObject)
				if retryErr != nil {
					klog.Errorf("retrying status update for workload %s still failed: %s", cpWorkloadName, retryErr)
					return controllerruntime.Result{}, retryErr
				}

				klog.Infof("Status update retried successfully for workload %s after conflict", cpWorkloadName)
				return controllerruntime.Result{}, nil
			}

			// Handle specific Job status condition errors
			if isInvalidStatusConditionError(err) && cpWorkloadObject.GetKind() == JobKind {
				klog.Infof("Retrying Job %s status update with valid condition fallback", cpWorkloadObject.GetName())

				if fixErr := correctJobConditionsUnstructured(cpWorkloadObject); fixErr != nil {
					klog.Errorf("failed to correct conditions for Job %s: %s", cpWorkloadObject.GetName(), fixErr)
					return controllerruntime.Result{}, fixErr
				}

				retryErr := s.cpClient.Status().Update(ctx, cpWorkloadObject)
				if retryErr != nil {
					klog.Errorf("retrying status update for workload %s still failed: %s", cpWorkloadName, retryErr)
					return controllerruntime.Result{}, retryErr
				}

				klog.Infof("Status update retried successfully for Job %s", cpWorkloadObject.GetName())
				return controllerruntime.Result{}, nil
			}

			klog.Errorf("updating workload %s status failed: %s", cpWorkloadName, err)
			return controllerruntime.Result{}, err
		}
	}

	// ******************************
	// Check if status change in a nova-scheduled object or related event should trigger rescheduling.  Retrigger
	// is handled in Nova agent rather than cp since info on engendered objects is available there.

	if s.reschedulingEnabled {
		cluster := &clusterv1alpha1.Cluster{}
		err := s.cpClient.Get(ctx, types.NamespacedName{Name: s.clusterName}, cluster)
		clusterAutoscaled := err == nil && cluster.Status.Autoscaled
		requeue, err := s.checkAndTriggerGroupRescheduling(ctx, workloadObject, clusterAutoscaled)
		if err != nil {
			klog.Errorf("rescheduling schedule policy group failed: %s", err)
			return controllerruntime.Result{}, err
		}
		if requeue {
			klog.V(2).Infof("requeuing status update of %s to handle rescheduling", workloadName)
			return controllerruntime.Result{RequeueAfter: RescheduleRequeue}, nil
		}
	}

	klog.V(2).Infof("workload (%s) %s status updated in the Nova Control Plane", s.gvk, workloadName)
	return controllerruntime.Result{}, nil
}

func (s *StatusController) schedMultiClusterWorkloadObject(
	ctx context.Context, workloadObject *unstructured.Unstructured, workloadNameString, targetCluster string,
) error {
	newSchedule, err := newScheduleForWorkload(targetCluster, workloadObject, nil, nil)
	if err != nil {
		klog.Errorf("error getting schedule for workload object %s to cluster %s: %s",
			workloadNameString, targetCluster, err)
		return err
	}
	klog.V(3).Infof("newSchedule=%v", newSchedule)
	err = s.cpClient.Create(ctx, newSchedule)
	if err != nil {
		klog.Errorf("error scheduling workload object %s to cluster %s: %s",
			workloadNameString, targetCluster, err)
		return err
	}
	return nil
}

func (s *StatusController) spreadMultiClusterRayHeadService(
	ctx context.Context, workloadObject *unstructured.Unstructured, workloadNameString, annotationVal string,
) error {
	klog.V(2).Infof("found ray multi-cluster spread head service %s, annotation=%s",
		workloadNameString, annotationVal)
	klog.V(3).Infof("ray head service is %+v", workloadObject)

	_, _, targetClustersWithAnyValues, _ := parseSpreadOntoAnnotation(annotationVal)
	targetClustersReplicas := getTargetClustersReplicas(targetClustersWithAnyValues, 0, RayWorkerPod)
	delete(targetClustersReplicas, s.clusterName)
	for targetCluster := range targetClustersReplicas {
		klog.V(2).Infof("duplicating ray head service %s to cluster %s",
			workloadNameString, targetCluster)
		err := s.schedMultiClusterWorkloadObject(ctx, workloadObject, workloadNameString, targetCluster)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *StatusController) getRayHeadService(ctx context.Context, name, namespace string) (rayHeadService *corev1.Service, err error) {
	serviceSelector := labels.Everything()
	labelReq, err := labels.NewRequirement(RayClusterName, selection.Exists, []string{})
	if err != nil {
		return rayHeadService, err
	}
	serviceSelector.Add(*labelReq)

	serviceList := &corev1.ServiceList{}
	err = s.clusterClient.List(ctx, serviceList, &client.ListOptions{
		LabelSelector: serviceSelector,
		Namespace:     namespace,
	})
	if err != nil {
		return rayHeadService, err
	}
	klog.V(3).Infof("found %d services with the %s label", len(serviceList.Items), RayClusterName)

	serviceSelectPrefix := name
	for _, service := range serviceList.Items {
		serviceLabelValue := service.GetLabels()[RayClusterName]
		klog.V(3).Infof("checking if service label value %s has %s prefix", serviceLabelValue, serviceSelectPrefix)
		if strings.HasPrefix(serviceLabelValue, serviceSelectPrefix) {
			serviceRayNodeType := service.GetLabels()[RayNodeType]
			if serviceRayNodeType == "head" {
				serviceCopy := service
				rayHeadService = &serviceCopy
				break
			}
		}
	}
	return rayHeadService, nil
}

func (s *StatusController) chooseReschedCluster(
	ctx context.Context,
	workloadNamespace, rayClusterName string,
	targetClustersReplicas map[string]int64,
) (string, error) {
	targetClusters := slices.Collect(maps.Keys(targetClustersReplicas))
	numTargetClusters := len(targetClusters)
	klog.V(3).Infof("For multi-cluster spread worker, found %d target clusters", numTargetClusters)
	switch numTargetClusters {
	case 0:
		return EmptyClusterName, nil
	case 1:
		return targetClusters[0], nil
	}

	placeholderPods, err := getRayClusterPlaceholderPods(ctx, s.clusterClient, workloadNamespace, rayClusterName)
	if err != nil {
		return EmptyClusterName, err
	}
	numPlaceholderPods := len(placeholderPods)
	klog.V(3).Infof("Found %d placeholder pods for ray cluster %s", numPlaceholderPods, rayClusterName)
	if numPlaceholderPods == 0 {
		return targetClusters[0], nil
	}

	targetClustersPlaceholders := make(map[string]int64, len(targetClusters))
	for _, pod := range placeholderPods {
		reschedCluster := pod.GetAnnotations()[ReschedToAnnotation]
		targetClustersPlaceholders[reschedCluster]++
	}
	for _, targetCluster := range targetClusters {
		klog.V(3).Infof("For multi-cluster target %s, found %d replicas and %d placeholders",
			targetCluster, targetClustersReplicas[targetCluster], targetClustersPlaceholders[targetCluster])
		if targetClustersReplicas[targetCluster] > targetClustersPlaceholders[targetCluster] {
			return targetCluster, nil
		}
	}
	return EmptyClusterName, nil
}

func (s *StatusController) relocateMultiClusterRayWorker(
	ctx context.Context, workloadObject *unstructured.Unstructured, workloadNameString, annotationVal string,
) error {
	klog.V(2).Infof("found unschedulable ray multi-cluster spread worker %s, annotation=%s",
		workloadNameString, annotationVal)
	klog.V(3).Infof("ray worker pod is %+v", workloadObject)

	_, _, targetClustersWithAnyValues, _ := parseSpreadOntoAnnotation(annotationVal)
	targetClustersReplicas := getTargetClustersReplicas(targetClustersWithAnyValues, 0, RayWorkerPod)
	delete(targetClustersReplicas, s.clusterName)
	rayClusterName := getRayClusterName(workloadObject)
	reschedCluster, err := s.chooseReschedCluster(ctx, workloadObject.GetNamespace(), rayClusterName, targetClustersReplicas)
	if err != nil {
		return err
	}
	if reschedCluster == EmptyClusterName {
		return fmt.Errorf("failed to get alternative cluster to reschedule ray worker: %s", workloadNameString)
	}

	klog.V(2).Infof("rescheduling pod %s to cluster %s + add scheduled label to workloadObject",
		workloadNameString, reschedCluster)
	err = s.schedMultiClusterWorkloadObject(ctx, workloadObject, workloadNameString, reschedCluster)
	if err != nil {
		return err
	}

	// Add 0-resource placeholder pod for rescheduled worker that is pending in current K8s cluster
	// and then delete the pending pod, so KubeRay in current cluster sees the requested worker count
	// and no pending pods marks RayCluster ready.
	placeholderPod, pendingPod, err := MakeRayWorkerPlaceholderPod(workloadObject, reschedCluster)
	if err != nil {
		klog.Errorf("error making placeholder for pod %s: %s", workloadNameString, err)
		return err
	}
	err = s.clusterClient.Create(ctx, placeholderPod)
	if err != nil {
		klog.Errorf("error creating placeholder for pod %s: %s", workloadNameString, err)
		return err
	}
	klog.V(2).Infof("created placeholder for rescheduled pod %s", workloadNameString)
	err = s.clusterClient.Delete(ctx, pendingPod)
	if err != nil {
		klog.Errorf("error deleting pending pod %s: %s", workloadNameString, err)
		return err
	}
	klog.V(2).Infof("deleted pending rescheduled pod %s", workloadNameString)
	return nil
}

// Note: Code below uses strings rather than batchv1.JobConditionTypes, both since unstructured
// interface does not know their type and since K8s did not implement deep copy for them.
func correctJobConditionsUnstructured(u *unstructured.Unstructured) error {
	now := time.Now().Format(time.RFC3339)

	conds, _, err := unstructured.NestedSlice(u.Object, "status", "conditions")
	if err != nil {
		return fmt.Errorf("failed to get status.conditions: %w", err)
	}

	newConds := make([]interface{}, 0, len(conds))
	hasFailed := false

	for _, c := range conds {
		condMap, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		t := condMap["type"]
		switch t {
		case "SuccessCriteriaMet": // batchv1.JobSuccessCriteriaMet
			continue // will add below as needed
		case "Complete": // batchv1.JobComplete
			continue // will add below as needed
		case "Failed": // batchv1.JobFailed
			hasFailed = true
		}
		newConds = append(newConds, condMap)
	}

	// Get success/failure counts
	succeeded, _, _ := unstructured.NestedInt64(u.Object, "status", "succeeded")
	failed, _, _ := unstructured.NestedInt64(u.Object, "status", "failed")

	// Add condition as needed.
	if succeeded > 0 {
		newConds = append(newConds, map[string]interface{}{
			"type":               "SuccessCriteriaMet", // batchv1.JobSuccessCriteriaMet
			"status":             "True",
			"reason":             "JobSucceeded",
			"message":            "Job completed successfully",
			"lastProbeTime":      now,
			"lastTransitionTime": now,
		})
		newConds = append(newConds, map[string]interface{}{
			"type":               "Complete", // batchv1.JobComplete
			"status":             "True",
			"reason":             "JobCompleted",
			"message":            "Job completed",
			"lastProbeTime":      now,
			"lastTransitionTime": now,
		})
	} else if failed > 0 && !hasFailed {
		newConds = append(newConds, map[string]interface{}{
			"type":               "Failed", // batchv1.JobFailed
			"status":             "True",
			"reason":             "JobFailed",
			"message":            "Job failed",
			"lastProbeTime":      now,
			"lastTransitionTime": now,
		})
	}

	if err := unstructured.SetNestedSlice(u.Object, newConds, "status", "conditions"); err != nil {
		return fmt.Errorf("failed to set status.conditions: %w", err)
	}

	return nil
}

// Error is reported if only one of status conditions Complete=True and SuccessCriteriaMet=true is set.
func isInvalidStatusConditionError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "cannot set SuccessCriteriaMet") || strings.Contains(msg, "cannot set Complete=True")
}

type ReschedulingEventCtxKey string

// For input workloadObj, which is a LunaNoNodeAddRqstEvent pod event, return the highest-level
// owner for the pod in the event, which is expected to be a Nova-scheduled workload object.
func (s *StatusController) getNovaWorkloadObjForPodEvent(
	ctx context.Context,
	workloadObj *unstructured.Unstructured,
) (novaWorkloadObj *unstructured.Unstructured, novaObjectKind string, err error) {
	novaWorkloadObj = workloadObj
	novaObjectKind = EventKind

	// Get pod for which LunaNoNodeAddRqstEvent pod event is reported
	// Use NestedMap instead of direct .Object access to avoid potential nil panics.
	regarding, _, err := unstructured.NestedMap(workloadObj.Object, "regarding")
	if err != nil {
		return novaWorkloadObj, novaObjectKind,
			fmt.Errorf("cannot get regarding field from LunaNoNodeAddRqstEvent: %w", err)
	}
	podName, _, err := unstructured.NestedString(regarding, "name")
	if err != nil || podName == "" {
		return novaWorkloadObj, novaObjectKind,
			fmt.Errorf("missing or invalid name field in LunaNoNodeAddRqstEvent regarding")
	}
	podNamespace := workloadObj.GetNamespace()
	klog.V(2).Infof("Found LunaNoNodeAddRqstEvent for pod %s/%s", podNamespace, podName)

	// Check highest-level owner of that pod
	unplacedPod := &corev1.Pod{}
	err = s.clusterClient.Get(ctx, types.NamespacedName{Name: podName, Namespace: podNamespace}, unplacedPod)
	if err != nil {
		return novaWorkloadObj, novaObjectKind, err
	}
	unplacedObj, _ := toUnstructured(unplacedPod)
	unplacedKind := PodKind
	for len(unplacedObj.GetOwnerReferences()) > 0 {
		if len(unplacedObj.GetOwnerReferences()) > 1 {
			return novaWorkloadObj, novaObjectKind,
				fmt.Errorf("ignoring LunaNoNodeAddRqstEvent for %s/%s w/len(OwnerReferences)>1 (%d)",
					unplacedObj.GetNamespace(), unplacedObj.GetName(), len(unplacedObj.GetOwnerReferences()))
		}
		ownerRef := unplacedObj.GetOwnerReferences()[0]
		ownerKind := ownerRef.Kind
		ownerGv, err := schema.ParseGroupVersion(ownerRef.APIVersion)
		if err != nil {
			return novaWorkloadObj, novaObjectKind, err
		}
		ownerGvk := ownerGv.WithKind(ownerKind)
		ownerObject := newEmptyUnstructured(ownerGvk)
		ownerObjectName := types.NamespacedName{
			Namespace: unplacedObj.GetNamespace(),
			Name:      ownerRef.Name,
		}
		err = s.clusterClient.Get(ctx, ownerObjectName, ownerObject)
		if err != nil {
			return novaWorkloadObj, novaObjectKind, err
		}
		unplacedObj, _ = toUnstructured(ownerObject)
		unplacedKind = ownerKind
	}

	// Check that highest-level owner is Nova-scheduled object
	_, foundScheduleLabelKey := unplacedObj.GetLabels()[ScheduleLabelKey]
	if !foundScheduleLabelKey {
		return novaWorkloadObj, novaObjectKind,
			fmt.Errorf("ignoring LunaNoNodeAddRqstEvent for %s/%s w/top-level owner unscheduled",
				unplacedObj.GetNamespace(), unplacedObj.GetName())
	}

	novaWorkloadObj = unplacedObj
	novaObjectKind = unplacedKind
	return novaWorkloadObj, novaObjectKind, nil
}

// checkAndTriggerGroupRescheduling checks if the given k8s object's status indicates that a rescheduling
// is needed. This check is Kind-specific and has been implemented for Pods, Deployments, StatefulSets,
// Jobs, and Ray and NIMService custom resources.  It triggers reschedule if
// object has insufficient capacity.
// nolint:cyclop
func (s *StatusController) checkAndTriggerGroupRescheduling(
	ctx context.Context,
	workloadObj *unstructured.Unstructured,
	clusterAutoscaled bool,
) (requeue bool, err error) {
	objectKind := s.gvk.Kind
	var triggered bool
	var reason string

	// If object = event reporting Luna cannot allocate a pod's node, reschedule associated placement group
	if isLunaNoNodeAddRqstEvent(workloadObj) {
		workloadObj, objectKind, err = s.getNovaWorkloadObjForPodEvent(ctx, workloadObj)
		if err != nil {
			return false, err
		}
		klog.V(2).Infof("For LunaNoNodeAddRqstEvent pod event, trigger reschedule kind %s %s/%s",
			objectKind, workloadObj.GetNamespace(), workloadObj.GetName())
		triggered = true
		reason = fmt.Sprintf("no node added for pod in %s/%s", workloadObj.GetNamespace(), workloadObj.GetName())
	}

	if !triggered {
		switch objectKind {
		case PodKind:
			if !clusterAutoscaled {
				triggered, reason = podRescheduleTriggerPending(workloadObj)
			} else {
				triggered, reason = podRescheduleTriggerNoScaleUnstr(ctx, s.clusterClient, workloadObj)
			}
		case DeploymentKind:
			// Note: deployment reschedule for scale up is only considered when its status hits MinimumReplicasUnavailable
			var podSelector *metav1.LabelSelector
			if triggered, reason, podSelector = deploymentRescheduleTrigger(workloadObj); triggered {
				// Additional check to verify if pods were scheduled and containers are being created
				// It may take a while if image sizes for containers are bigger
				if s.checkIfPodsHaveContainerCreatingStatuses(ctx, podSelector, workloadObj.GetNamespace()) {
					klog.V(2).Infof(
						"deployment %s/%s is unavailable, but pods are creating containers. "+
							"Probably deployment will get available soon, so we don't reschedule.",
						workloadObj.GetNamespace(), workloadObj.GetName(),
					)
					triggered = false
				} else if clusterAutoscaled && !s.checkIfPodsHaveNoScale(ctx, podSelector, workloadObj.GetNamespace()) {
					triggered = false
				}
			}
		case NIMServiceKind:
			if triggered, reason = nimServiceRescheduleTrigger(workloadObj); triggered {
				var unplacedPods []*corev1.Pod
				if !clusterAutoscaled {
					requeue, unplacedPods = s.getNIMServicePendingPods(ctx, workloadObj.GetName(), workloadObj.GetNamespace())
				} else {
					requeue, unplacedPods = s.getNIMServiceNoScalePods(ctx, workloadObj.GetName(), workloadObj.GetNamespace())
				}
				if !requeue && len(unplacedPods) == 0 {
					klog.V(2).Infof(
						"NIMService %s/%s is unavailable, but no cluster pods are unplaced, so we don't reschedule.",
						workloadObj.GetNamespace(), workloadObj.GetName(),
					)
					triggered = false
				}
			}
		case RayServiceKind, RayJobKind, RayClusterKind:
			if triggered, reason = rayObjectRescheduleTrigger(workloadObj); triggered {
				var unplacedPods []*corev1.Pod
				if !clusterAutoscaled {
					requeue, unplacedPods = s.getRayClusterPendingPods(ctx, workloadObj.GetName(), workloadObj.GetNamespace())
				} else {
					requeue, unplacedPods = s.getRayClusterNoScalePods(ctx, workloadObj.GetName(), workloadObj.GetNamespace())
				}
				if !requeue && len(unplacedPods) == 0 {
					klog.V(2).Infof(
						"ray CR %s/%s is unavailable, but no cluster pods are unplaced, so we don't reschedule.",
						workloadObj.GetNamespace(), workloadObj.GetName(),
					)
					triggered = false
				}
			}
		case ReplicaSetKind:
			// replicasets most likely does not exist in CP cluster,
			// because we don't run a controller which creates Replicasets from Deployments etc. there.
			// Should we resolve owner reference then and check for deployment etc. ?
		case StatefulSetKind:
			var podSelector *metav1.LabelSelector
			if triggered, reason, podSelector = statefulSetRescheduleTrigger(workloadObj); triggered {
				if !s.checkIfPodsHavePending(ctx, podSelector, workloadObj.GetNamespace()) {
					klog.V(2).Infof(
						"statefulSet %s/%s is unavailable, but no pods are pending, so we don't reschedule.",
						workloadObj.GetNamespace(), workloadObj.GetName(),
					)
					triggered = false
				} else if clusterAutoscaled && !s.checkIfPodsHaveNoScale(ctx, podSelector, workloadObj.GetNamespace()) {
					triggered = false
				}
			}
		case JobKind:
			var podSelector *metav1.LabelSelector
			if triggered, reason, podSelector = jobRescheduleTrigger(workloadObj); triggered {
				if !s.checkIfPodsHavePending(ctx, podSelector, workloadObj.GetNamespace()) {
					klog.V(2).Infof(
						"job %s/%s is not complete, but no pods are pending, so we don't reschedule.",
						workloadObj.GetNamespace(), workloadObj.GetName(),
					)
					triggered = false
				} else if clusterAutoscaled && !s.checkIfPodsHaveNoScale(ctx, podSelector, workloadObj.GetNamespace()) {
					triggered = false
				}
			}
		case LeaderWorkerSetKind:
			if triggered, reason = lwsRescheduleTrigger(workloadObj); triggered {
				// Passing setRequeueIfNotTriggered=true since LWS CR offloads associated pod updates
				requeue, triggered = s.unplacedPodsRescheduleTrigger(ctx, workloadObj, objectKind,
					LeaderWorkerSetNameLabel, clusterAutoscaled, true)
			}
		case DynamoGraphDeploymentKind:
			if triggered, reason = dgdRescheduleTrigger(workloadObj); triggered {
				requeue, triggered = s.unplacedPodsRescheduleTrigger(ctx, workloadObj, objectKind,
					DynamoGraphDeploymentNameLabel, clusterAutoscaled, false)
			}
		case JobSetKind:
			if triggered, reason = jobsetRescheduleTrigger(workloadObj); triggered {
				requeue, triggered = s.unplacedPodsRescheduleTrigger(ctx, workloadObj, objectKind,
					JobsetNameLabel, clusterAutoscaled, false)
			}
		case KServeInferenceServiceKind:
			if triggered, reason = inferenceServiceRescheduleTrigger(workloadObj); triggered {
				requeue, triggered = s.unplacedPodsRescheduleTrigger(ctx, workloadObj, objectKind,
					InferenceServiceNameLabel, clusterAutoscaled, false)
			}
		case PyTorchJobKind:
			if triggered, reason = pyTorchJobRescheduleTrigger(workloadObj); triggered {
				requeue, triggered = s.unplacedPodsRescheduleTrigger(ctx, workloadObj, objectKind,
					PyTorchJobNameLabel, clusterAutoscaled, false)
			}
		default:
			if IsPodRequestKind(objectKind) {
				klog.V(3).Infof("Reschedule for object %s/%s of kind %v not currently considered",
					workloadObj.GetNamespace(), workloadObj.GetName(), objectKind)
			}
		}
	}

	if triggered {
		childCtx := context.WithValue(ctx, ReschedulingEventCtxKey(workloadObj.GetName()), reason)
		requeue, err = s.findScheduleGroupAndMarkUnscheduled(childCtx, workloadObj, true)
	} else {
		klog.V(3).Infof("Not triggering reschedule for object %s/%s of kind %v",
			workloadObj.GetNamespace(), workloadObj.GetName(), objectKind)
	}
	return requeue, err
}

// listPods lists pods in namespace matching podSelector. requeue is true if listing failed and the
// caller should retry; the returned pods are unset in that case.
func (s *StatusController) listPods(
	ctx context.Context, podSelector labels.Selector, namespace string,
) (requeue bool, pods []*corev1.Pod) {
	podList := &corev1.PodList{}
	err := s.clusterClient.List(ctx, podList, &client.ListOptions{
		LabelSelector: podSelector,
		Namespace:     namespace,
	})
	if err != nil {
		klog.Error(err)
		requeue = true
		return requeue, pods // requeueing expected to be worthwhile
	}
	for _, pod := range podList.Items {
		podCopy := pod
		pods = append(pods, &podCopy)
	}
	return requeue, pods
}

func (s *StatusController) getRayClusterPods(
	ctx context.Context, name, namespace string,
) (requeue bool, pods []*corev1.Pod) {
	podSelector := labels.Everything()
	labelReq, err := labels.NewRequirement(RayClusterName, selection.Exists, []string{})
	if err != nil {
		klog.Error(err)
		return requeue, pods // requeueing not expected to be worthwhile
	}
	podSelector = podSelector.Add(*labelReq)

	requeue, candidatePods := s.listPods(ctx, podSelector, namespace)
	if requeue {
		return requeue, pods
	}
	klog.V(3).Infof("found %d pods with the %s label", len(candidatePods), RayClusterName)

	podSelectPrefix := name
	for _, pod := range candidatePods {
		podLabelValue := pod.GetLabels()[RayClusterName]
		klog.V(3).Infof("checking if pod label value %s has %s prefix", podLabelValue, podSelectPrefix)
		if strings.HasPrefix(podLabelValue, podSelectPrefix) {
			pods = append(pods, pod)
		}
	}
	klog.V(3).Infof("found %d pods with the %s label having %s prefix", len(pods), RayClusterName, podSelectPrefix)
	return requeue, pods
}

func (s *StatusController) getNIMServicePods(
	ctx context.Context, name, namespace string,
) (requeue bool, pods []*corev1.Pod) {
	labelReq1, err := labels.NewRequirement(AppPartOfLabel, selection.Equals, []string{NIMServiceAppLabelValue})
	if err != nil {
		klog.Error(err)
		return requeue, pods // requeueing not expected to be worthwhile
	}
	labelReq2, err := labels.NewRequirement("app.kubernetes.io/instance", selection.Equals, []string{name})
	if err != nil {
		klog.Error(err)
		return requeue, pods // requeueing not expected to be worthwhile
	}
	podSelector := labels.NewSelector().Add(*labelReq1, *labelReq2)

	requeue, pods = s.listPods(ctx, podSelector, namespace)
	klog.V(3).Infof("found %d %s pods in namespace %s with %s instance label",
		len(pods), NIMServiceAppLabelValue, namespace, name)
	return requeue, pods
}

func (s *StatusController) getPendingPods(
	ctx context.Context, pods []*corev1.Pod,
) (requeue bool, pendingPods []*corev1.Pod) {
	for _, pod := range pods {
		_, condition := elotlk8s.GetPodCondition(&pod.Status, corev1.PodScheduled)
		klog.V(3).Infof("checking if pod %s/%s condition %v is pending", pod.Namespace, pod.Name, condition)
		if condition == nil {
			requeue = true
		} else if condition.Status == corev1.ConditionFalse &&
			condition.Reason == corev1.PodReasonUnschedulable {
			pendingPods = append(pendingPods, pod)
		}
	}
	return requeue, pendingPods
}

func (s *StatusController) getRayClusterPendingPods(
	ctx context.Context, name, namespace string,
) (requeue bool, pendingPods []*corev1.Pod) {
	var pods []*corev1.Pod
	requeue, pods = s.getRayClusterPods(ctx, name, namespace)
	if requeue || len(pods) == 0 {
		return requeue, pendingPods
	}
	return s.getPendingPods(ctx, pods)
}

func (s *StatusController) getNIMServicePendingPods(
	ctx context.Context, name, namespace string,
) (requeue bool, pendingPods []*corev1.Pod) {
	var pods []*corev1.Pod
	requeue, pods = s.getNIMServicePods(ctx, name, namespace)
	if requeue || len(pods) == 0 {
		return requeue, pendingPods
	}
	return s.getPendingPods(ctx, pods)
}

func (s *StatusController) getNoScalePods(
	ctx context.Context, pods []*corev1.Pod,
) (noScalePods []*corev1.Pod) {
	for _, pod := range pods {
		klog.V(3).Infof("checking if pod %s/%s has no-scale event", pod.Namespace, pod.Name)
		if noScale, _ := podRescheduleTriggerNoScale(ctx, s.clusterClient, pod); noScale {
			noScalePods = append(noScalePods, pod)
		}
	}
	return noScalePods
}

func (s *StatusController) getRayClusterNoScalePods(
	ctx context.Context, name, namespace string,
) (requeue bool, noScalePods []*corev1.Pod) {
	var pods []*corev1.Pod
	requeue, pods = s.getRayClusterPods(ctx, name, namespace)
	if requeue || len(pods) == 0 {
		return requeue, noScalePods
	}
	noScalePods = s.getNoScalePods(ctx, pods)
	return requeue, noScalePods
}

func (s *StatusController) getNIMServiceNoScalePods(
	ctx context.Context, name, namespace string,
) (requeue bool, noScalePods []*corev1.Pod) {
	var pods []*corev1.Pod
	requeue, pods = s.getNIMServicePods(ctx, name, namespace)
	if requeue || len(pods) == 0 {
		return requeue, noScalePods
	}
	noScalePods = s.getNoScalePods(ctx, pods)
	return requeue, noScalePods
}

// Called if pod controller status indicates to trigger reschedule if associated pods cannot be scheduled due to insufficient resources.
func (s *StatusController) unplacedPodsRescheduleTrigger(
	ctx context.Context,
	workloadObj *unstructured.Unstructured,
	objectKind, nameLabel string,
	clusterAutoscaled bool,
	setRequeueIfNotTriggered bool,
) (requeue, triggered bool) {
	triggered = true

	var unplacedPods []*corev1.Pod
	if !clusterAutoscaled {
		requeue, unplacedPods = s.getNameLabelPendingPods(ctx, workloadObj.GetName(), workloadObj.GetNamespace(), nameLabel)
	} else {
		requeue, unplacedPods = s.getNameLabelNoScalePods(ctx, workloadObj.GetName(), workloadObj.GetNamespace(), nameLabel)
	}

	if !requeue && len(unplacedPods) == 0 {
		klog.V(2).Infof(
			"%s CR %s/%s is unavailable, but no cluster pods unplaced, so we don't trigger reschedule.",
			objectKind, workloadObj.GetNamespace(), workloadObj.GetName(),
		)
		triggered = false
		if setRequeueIfNotTriggered {
			requeue = true
		}
	}

	return requeue, triggered
}

func (s *StatusController) getNameLabelPods(
	ctx context.Context, name, namespace, nameLabel string,
) (requeue bool, pods []*corev1.Pod) {
	labelReq, err := labels.NewRequirement(nameLabel, selection.Equals, []string{name})
	if err != nil {
		klog.Error(err)
		return requeue, pods // requeueing not expected to be worthwhile
	}
	podSelector := labels.NewSelector().Add(*labelReq)

	requeue, pods = s.listPods(ctx, podSelector, namespace)
	klog.V(3).Infof("found %d %s pods in namespace %s with %s instance label",
		len(pods), nameLabel, namespace, name)
	return requeue, pods
}

func (s *StatusController) getNameLabelPendingPods(
	ctx context.Context, name, namespace, nameLabel string,
) (requeue bool, pendingPods []*corev1.Pod) {
	var pods []*corev1.Pod
	requeue, pods = s.getNameLabelPods(ctx, name, namespace, nameLabel)
	if requeue || len(pods) == 0 {
		return requeue, pendingPods
	}
	return s.getPendingPods(ctx, pods)
}

func (s *StatusController) getNameLabelNoScalePods(
	ctx context.Context, name, namespace, nameLabel string,
) (requeue bool, noScalePods []*corev1.Pod) {
	var pods []*corev1.Pod
	requeue, pods = s.getNameLabelPods(ctx, name, namespace, nameLabel)
	if requeue || len(pods) == 0 {
		return requeue, noScalePods
	}
	noScalePods = s.getNoScalePods(ctx, pods)
	return requeue, noScalePods
}

func (s *StatusController) getPodSelectorPods(
	ctx context.Context, podSelector *metav1.LabelSelector, namespace string,
) (*corev1.PodList, error) {
	podList := &corev1.PodList{}

	// A nil or empty selector would match every pod in the namespace, which is
	// never the intent here. Guard against absent spec.selector on the workload.
	if podSelector == nil || (len(podSelector.MatchLabels) == 0 && len(podSelector.MatchExpressions) == 0) {
		return podList, nil
	}

	// Use LabelSelectorAsSelector instead of LabelSelectorAsMap so that
	// MatchExpressions with operators like Exists/NotIn are handled correctly.
	sel, err := metav1.LabelSelectorAsSelector(podSelector)
	if err != nil {
		return podList, err
	}
	options := &metav1.ListOptions{
		LabelSelector: sel.String(),
	}

	err = s.clusterClient.List(ctx, podList, &client.ListOptions{
		Raw:       options,
		Namespace: namespace,
	})
	return podList, err
}

func (s *StatusController) checkIfPodsHavePending(
	ctx context.Context, podSelector *metav1.LabelSelector, namespace string,
) bool {
	podList, err := s.getPodSelectorPods(ctx, podSelector, namespace)
	if err != nil {
		klog.Error(err)
		return false
	}

	for _, pod := range podList.Items {
		if elotlk8s.IsPodUnschedulable(&pod.Status) {
			return true
		}
	}

	return false
}

func (s *StatusController) checkIfPodsHaveNoScale(
	ctx context.Context, podSelector *metav1.LabelSelector, namespace string,
) bool {
	podList, err := s.getPodSelectorPods(ctx, podSelector, namespace)
	if err != nil {
		klog.Error(err)
		return false
	}

	for _, pod := range podList.Items {
		if noScale, _ := podRescheduleTriggerNoScale(ctx, s.clusterClient, &pod); noScale {
			return true
		}
	}

	return false
}

func (s *StatusController) checkIfPodsHaveContainerCreatingStatuses(
	ctx context.Context, podSelector *metav1.LabelSelector, namespace string,
) bool {
	podList, err := s.getPodSelectorPods(ctx, podSelector, namespace)
	if err != nil {
		klog.Error(err)
		return false
	}

	for _, pod := range podList.Items {
		for _, containerStatus := range pod.Status.ContainerStatuses {
			if waitStatus := containerStatus.State.Waiting; waitStatus != nil {
				if waitStatus.Reason == "ContainerCreating" || waitStatus.Reason == "PodInitializing" {
					return true
				}
			}
		}
	}
	return false

}

// RescheduleInitialDelay can be parameterized on scheduler/policy level in the future if needed,
const RescheduleInitialDelay = 90 * time.Second

// findScheduleGroupAndMarkUnscheduled determines Schedule Group that the given k8s object belongs to
// and sets its Scheduled field to false to allow it to be rescheduled to a different target cluster
func (s *StatusController) findScheduleGroupAndMarkUnscheduled(
	ctx context.Context, workloadObj *unstructured.Unstructured, delayRescheduling bool,
) (requeue bool, err error) {
	klog.V(3).Infof("obj %s is about to trigger reschedule", workloadObj.GetName())
	objRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   workloadObj.GroupVersionKind().Group,
			Version: workloadObj.GroupVersionKind().Version,
			Kind:    workloadObj.GroupVersionKind().Kind,
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: workloadObj.GetNamespace(),
			Name:      workloadObj.GetName(),
		},
	}

	// find schedule group to which this object belongs to
	// a. find list of schedule groups in CP
	// b. check which of these Schedule groups contains this object as Obj Ref
	groupList := &policyv1alpha1.ScheduleGroupList{}
	err = s.cpClient.List(ctx, groupList)
	if err != nil {
		klog.Errorf("error in listing schedule policies in CP %s", err)
		return false, err
	}
	// trigger rescheduling
	// look for schedulepolicy which has objRef in objRefs
	for _, group := range groupList.Items {
		if GroupHasObjectRefAlready(&group, objRef) {
			// get schedule policy
			sp := &policyv1alpha1.SchedulePolicy{}
			policyName := group.Policy.Name
			err = s.cpClient.Get(ctx, types.NamespacedName{Name: policyName}, sp)
			if err != nil {
				if apierrors.IsNotFound(err) {
					// The policy was deleted, leaving an orphaned schedule
					// group. We don't need the policy to mark the group for
					// reschedule, so log a warning and continue instead of
					// aborting the reschedule.
					klog.Warningf(
						"schedule policy %s not found for group %s; "+
							"marking group for reschedule anyway",
						policyName,
						group.GetName(),
					)
				} else {
					return false, fmt.Errorf(
						"cannot get schedule policy %s: %s", policyName, err,
					)
				}
			}
			klog.V(1).Infof(
				"matched schedule group %s (policy: %s) for workload (%s) %s/%s",
				group.GetName(),
				policyName,
				workloadObj.GroupVersionKind().Kind,
				workloadObj.GetNamespace(),
				workloadObj.GetName(),
			)

			// The below code assumes the workload and control plane clusters are running in the same timezone,
			// which is expected since by default K8s clusters and their pods all run in UTC+0 timezone.
			initialDelay := s.getRescheduleInitialDelay()
			groupAge := time.Since(group.LastStatusUpdate.Time)
			if groupAge < initialDelay && delayRescheduling {
				// This is to avoid situations when new group gets scheduled, pods are getting ready
				// but aren't ready yet: in this case, we don't want to reschedule immediately, otherwise we can end up
				// bouncing a group between clusters. This could happen only for pod controllers (e.g. Deployment).
				// In case if reschedule trigger was pod failure, we want to reschedule immediately.
				klog.V(2).Infof("skipping %s group reschedule, because group was updated less than %v ago",
					group.GetName(), initialDelay)
				return true, nil
			}
			if markErr := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				return markScheduleGroupAsNotScheduled(ctx, s.cpClient, &group, PlacementFailRescheduleKey)
			}); markErr != nil {
				klog.Errorf("updating schedulegroup.status.scheduled=false failed with: %s", markErr)
				return false, markErr
			}
			msg, _ := ctx.Value(ReschedulingEventCtxKey(workloadObj.GetName())).(string)
			s.recorder.Eventf(
				&group, nil,
				corev1.EventTypeWarning,
				EventReasonReschedulingTriggered,
				"schedule",
				msg,
			)
			s.metrics.RescheduleActions.With(map[string]string{"triggered_from_cluster": s.clusterName}).Add(1)
			return false, nil
		} // if
	} // for
	return false, nil
}

func isObjectScheduled(object client.Object) bool {
	labels := object.GetLabels()
	if labels[ScheduleLabelKey] != "" {
		return true
	}
	if object.GetAnnotations()[ClusterAnnotationKey] != "" {
		return true
	}
	obj, _ := toUnstructured(object)
	if obj == nil {
		return false
	}
	if isRayMultiClusterSpreadWorker(obj) || isRayMultiClusterSpreadHeadService(obj) ||
		isLunaNoNodeAddRqstEvent(obj) || isNIMServiceGlobalService(obj) {
		return true
	}
	klog.V(4).Infof("%s/%s: not scheduled (no matching labels, annotations, or spread markers)",
		object.GetNamespace(), object.GetName())
	return false
}

// isLunaNoNodeAddRqstEvent checks if the object is a LunaNoNodeAddRqstEvent.
func isLunaNoNodeAddRqstEvent(obj *unstructured.Unstructured) bool {
	if obj.GetKind() != EventKind {
		return false
	}
	reason, _, _ := unstructured.NestedString(obj.Object, "reason")
	return reason == LunaNoNodeAddRqstEventName
}

// If Nova is run with the --multi-cluster-capacity option, it may choose to spread the pods comprising a Ray Custom
// Resource across multiple clusters.  In that case, it adds the SpreadAcrossAnnotation to the pods with the annotation
// being in a particular RayMultiClusterSpread format.
func IsRayMultiClusterSpreadObject(obj *unstructured.Unstructured) bool {
	annotationVal := obj.GetAnnotations()[SpreadAcrossAnnotation]
	return IsRayMultiClusterSpreadAnnotation(annotationVal)
}

// A RayCluster deployed by KubeRay from a Ray Custom Resource may contain multiple Ray worker pods.  This method
// returns true if the object is a Ray worker pod (i.e., it is a pod kind w/ a RayNodeType label whose value is
// "worker") for a Ray CR that Nova intends to be spread across multiple clusters.
func isRayMultiClusterSpreadWorker(obj *unstructured.Unstructured) bool {
	rayNodeType := obj.GetLabels()[RayNodeType]
	return (obj.GetKind() == PodKind) && IsRayMultiClusterSpreadObject(obj) && (rayNodeType == "worker")
}

// A RayCluster deployed by KubeRay from a Ray Custom Resource includes a service via which Ray workers communicate
// with the Ray head.  This method returns true if the object is a Ray head service (i.e., it is a service kind w/
// a RayNodeType label whose value is "head") for a Ray CR that Nova intends to be spread across multiple clusters.
func isRayMultiClusterSpreadHeadService(obj *unstructured.Unstructured) bool {
	rayNodeType := obj.GetLabels()[RayNodeType]
	return (obj.GetKind() == ServiceKind) && IsRayMultiClusterSpreadObject(obj) && (rayNodeType == "head")
}

// Non-duplicate service deployed by nim-operator from a NIMService custom resource marked as a Cilium global service
func isNIMServiceGlobalService(obj *unstructured.Unstructured) bool {
	return obj.GetKind() == ServiceKind &&
		obj.GetLabels()[AppPartOfLabel] == NIMServiceAppLabelValue &&
		obj.GetAnnotations()[CiliumGlobalServiceAnnotation] == "true" &&
		len(obj.GetAnnotations()[GlobalServiceDupeAnnotation]) == 0
}

func (s *StatusController) WithControllerManager(mgr controllerruntime.Manager) error {
	if s.name == "" {
		s.name = nextStatusControllerName(s.gvk)
	}
	return controllerruntime.NewControllerManagedBy(mgr).
		Named(s.name).
		For(newEmptyUnstructured(s.gvk)).
		WithEventFilter(predicate.NewPredicateFuncs(isObjectScheduled)).
		WithEventFilter(predicate.Funcs{

			// reconciler will be triggered for status changes to scheduled k8s objects or for Ray object scheduling change
			UpdateFunc: func(event event.UpdateEvent) bool {
				oldObject, _ := toUnstructured(event.ObjectOld)
				newObject, _ := toUnstructured(event.ObjectNew)
				return hasStatusChanged(oldObject, newObject) ||
					(!IsRayMultiClusterSpreadObject(oldObject) && IsRayMultiClusterSpreadObject(newObject))
			},
			// reconciler triggered for Ray worker pod or head service creation w/multi-cluster spread, for Luna no node add event,
			// or for NIMService global service create event
			CreateFunc: func(event event.CreateEvent) bool {
				obj, _ := toUnstructured(event.Object)
				return isRayMultiClusterSpreadWorker(obj) || isRayMultiClusterSpreadHeadService(obj) ||
					isLunaNoNodeAddRqstEvent(obj) || isNIMServiceGlobalService(obj)
			},
			// reconciler will be triggered for spread-scheduled k8s object deletions
			DeleteFunc: func(event event.DeleteEvent) bool {
				obj, _ := toUnstructured(event.Object)
				_, ok := obj.GetLabels()[SpreadProductLabel]
				return ok
			},
		}).
		Complete(s)
}

// statusControllerSeq makes each StatusController's controller-runtime name unique
// (see StatusController.name), including across repeated add/remove cycles for the
// same gvk within one process.
var statusControllerSeq int64

func nextStatusControllerName(gvk schema.GroupVersionKind) string {
	seq := atomic.AddInt64(&statusControllerSeq, 1)
	return fmt.Sprintf("status-controller-%s-%d", strings.ToLower(gvk.Kind), seq)
}

func NewStatusControllerFactory(
	workloadControllerManager controllerruntime.Manager,
	workloadClusterClient, controlPlaneClient client.Client,
	controlPlaneClusterClient elotlclientset.Interface,
	clusterName string,
	recorder events.EventRecorder, metrics *AgentMetrics,
	clusterLister clusterlisterv1alpha1.ClusterLister,
	reschedulingEnabled bool,
	rescheduleInitialDelay time.Duration,
) *ControllerFactory {
	return NewControllerFactory(func(gvk schema.GroupVersionKind) (Controller, error) {
		statusController := &StatusController{
			clusterClient:          workloadClusterClient,
			cpClient:               controlPlaneClient,
			cpClusterClient:        controlPlaneClusterClient,
			gvk:                    gvk,
			name:                   nextStatusControllerName(gvk),
			clusterName:            clusterName,
			recorder:               recorder,
			metrics:                metrics,
			clusterLister:          clusterLister,
			reschedulingEnabled:    reschedulingEnabled,
			rescheduleInitialDelay: rescheduleInitialDelay,
		}

		return statusController, statusController.WithControllerManager(workloadControllerManager)
	})
}
