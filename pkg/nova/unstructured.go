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
	"reflect"
	"slices"
	"strings"

	nimv1alpha1 "github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1"
	nimservicev1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/nimservice/v1alpha1"
	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// stripUnnecessaryField deletes API server managed metadata fields and status field
// (Pawel 05/24) These are deleted because they are automatically assigned by workload cluster
// k8s controllers and an attempt to create a resource with them already set will fail.
func stripUnnecessaryField(unstr *unstructured.Unstructured) {

	metadataFields := []string{
		"creationTimestamp",
		"deletionTimestamp",
		"deletionGracePeriodSeconds",
		"generation",
		"managedFields",
		"resourceVersion",
		"selfLink",
		"uid",
		"ownerReferences",
	}

	for _, field := range metadataFields {
		unstructured.RemoveNestedField(unstr.Object, "metadata", field)
	}

	unstructured.RemoveNestedField(unstr.Object, "status")

	stripUnnecessaryFieldFromJob(unstr)

	stripUnnecessaryFieldFromService(unstr)

	stripUnnecessaryFieldFromServiceAccount(unstr)

	stripNodeName(unstr)

}

func stripNodeName(unstr *unstructured.Unstructured) {
	switch unstr.GetKind() {
	case ReplicaSetKind, DeploymentKind, StatefulSetKind, JobKind:
		unstructured.RemoveNestedField(unstr.Object, "spec", "template", "spec", "nodeName")
	case PodKind:
		unstructured.RemoveNestedField(unstr.Object, "spec", "nodeName")
	}
}

func stripUnnecessaryFieldFromJob(unstr *unstructured.Unstructured) {
	if unstr.GetKind() == JobKind {
		// only strip fields if spec.manualSelector is true
		// https://kubernetes.io/docs/concepts/workloads/controllers/job/#specifying-your-own-pod-selector
		manualSelect, found, _ := unstructured.NestedBool(unstr.Object, "spec", "manualSelector")
		if !manualSelect || !found {
			unstructured.RemoveNestedField(unstr.Object, "spec", "selector")

			// remove metadata
			unstructured.RemoveNestedField(unstr.Object, "metadata", "labels", "batch.kubernetes.io/controller-uid")
			unstructured.RemoveNestedField(unstr.Object, "metadata", "labels", "controller-uid")
			unstructured.RemoveNestedField(unstr.Object, "metadata", "labels", "batch.kubernetes.io/job-name")
			unstructured.RemoveNestedField(unstr.Object, "metadata", "labels", "job-name")

			// remove template metadata
			unstructured.RemoveNestedField(unstr.Object, "spec", "template", "metadata", "labels", "batch.kubernetes.io/controller-uid")
			unstructured.RemoveNestedField(unstr.Object, "spec", "template", "metadata", "labels", "controller-uid")
			unstructured.RemoveNestedField(unstr.Object, "spec", "template", "metadata", "labels", "batch.kubernetes.io/job-name")
			unstructured.RemoveNestedField(unstr.Object, "spec", "template", "metadata", "labels", "job-name")
		}
	}
}

func stripUnnecessaryFieldFromService(unstr *unstructured.Unstructured) {
	// we don't need assigned clusterIPs in the workload cluster
	if unstr.GetKind() == ServiceKind {
		clusterIP, exist, _ := unstructured.NestedString(unstr.Object, "spec", "clusterIP")
		// headless service should not be stripped: https://kubernetes.io/docs/concepts/services-networking/service/#headless-services
		if exist && clusterIP != corev1.ClusterIPNone {
			unstructured.RemoveNestedField(unstr.Object, "spec", "clusterIP")
			unstructured.RemoveNestedField(unstr.Object, "spec", "clusterIPs")
		}
	}
}

func stripUnnecessaryFieldFromServiceAccount(unstr *unstructured.Unstructured) {
	// we run serviceaccount-token controller in controller-manager, which generates tokens for service accounts in
	// nova control plane, but are not needed in workload cluster
	if unstr.GetKind() == ServiceAccountKind {
		secrets, _, _ := unstructured.NestedSlice(unstr.Object, "secrets")
		if secrets == nil {
			return
		}
		generatedTokenPrefix := fmt.Sprintf("%s-token-", unstr.GetName())
		var newSecrets []interface{}

		for _, secret := range secrets {
			if !strings.HasPrefix(secret.(map[string]interface{})["name"].(string), generatedTokenPrefix) {
				newSecrets = append(newSecrets, secret)
			}
		}
		_ = unstructured.SetNestedSlice(unstr.Object, newSecrets, "secrets")
	}
}

const (
	placeholderSuffix    = "a"
	pauseImage           = "registry.access.redhat.com/ubi8/pause:latest" // "registry.k8s.io/pause" is not multi-arch
	placeholderFinalizer = "nova.elotl.co/ray-placeholder"
)

// Create placeholder pod for unschedulable Ray worker pod, to allow interoperation with KubeRay, which will see placeholder pod as
// Ray worker.  Placeholder presents no inhibitors to scheduling; has 0 resource requests and uses the pause image.  Placeholder
// records target cluster on which the worker pod was rescheduled, to support cleanup on deletion.  Placeholder doesn't contain the
// spread-onto annotation (since the placeholder doesn't need Nova spreading). Placeholder doesn't include the RayServe label,
// because placeholder would fail the the ray service networking response probe.
func MakeRayWorkerPlaceholderPod(unstr *unstructured.Unstructured, reschedCluster string) (*corev1.Pod, *corev1.Pod, error) {
	stripUnnecessaryField(unstr)
	uc := unstr.UnstructuredContent()
	pod := &corev1.Pod{}
	err := runtime.DefaultUnstructuredConverter.FromUnstructured(uc, pod)
	if err != nil {
		return nil, nil, err
	}
	placeholderPod := pod.DeepCopy()
	placeholderPod.Name += placeholderSuffix
	controllerutil.AddFinalizer(placeholderPod, placeholderFinalizer)
	placeholderPod.Spec.Containers = []corev1.Container{{Name: "pause", Image: pauseImage}}
	placeholderPod.Spec.InitContainers = nil
	placeholderPodAnnotations := addAnnotation(placeholderPod.Annotations, ReschedToAnnotation, reschedCluster)
	placeholderPodAnnotations = delAnnotation(placeholderPodAnnotations, SpreadAcrossAnnotation)
	placeholderPod.Annotations = placeholderPodAnnotations
	delete(placeholderPod.Labels, RayServe)
	return placeholderPod, pod, nil
}

func getRayClusterName(u *unstructured.Unstructured) string {
	switch u.GroupVersionKind().Kind {
	case RayClusterKind:
		// Name is a top-level metadata field — no conversion needed.
		return u.GetName()
	case RayJobKind:
		// Extract status.rayClusterName directly from the unstructured map.
		name, _, _ := unstructured.NestedString(u.Object, "status", "rayClusterName")
		return name
	case RayServiceKind:
		// Try active service status first, then pending.
		name, _, _ := unstructured.NestedString(u.Object, "status", "activeServiceStatus", "rayClusterName")
		if name == EmptyClusterName {
			name, _, _ = unstructured.NestedString(u.Object, "status", "pendingServiceStatus", "rayClusterName")
		}
		return name
	case PodKind:
		// Labels are already available via the unstructured getter.
		return u.GetLabels()[RayClusterName]
	default:
		klog.V(2).Infof("getRayClusterName called on kind %s", u.GroupVersionKind().Kind)
		return EmptyClusterName
	}
}

func removePodFinalizers(ctx context.Context, clusterClient client.Client, pod *corev1.Pod) (*corev1.Pod, error) {
	if len(pod.Finalizers) == 0 {
		return pod, nil
	}
	base := pod.DeepCopyObject().(client.Object)
	patch := client.MergeFrom(base)
	pod.Finalizers = nil
	return pod, clusterClient.Patch(ctx, pod, patch)
}

func CleanupNIMServiceGlobalServiceSpread(
	ctx context.Context,
	cpClient client.Client,
	cpClusterClient elotlclientset.Interface,
	clusterLister clusterlisterv1alpha1.ClusterLister,
	clusterName string,
	workload *unstructured.Unstructured,
) {
	uc := workload.UnstructuredContent()
	nimService := &nimv1alpha1.NIMService{}
	err := runtime.DefaultUnstructuredConverter.FromUnstructured(uc, nimService)
	if err != nil {
		klog.Warningf("error converting NIMService for workload (%s) %s/%s: %s",
			workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), err)
		return
	}
	annotations := nimService.Spec.Expose.Service.Annotations
	if annotations[CiliumGlobalServiceAnnotation] == "true" {
		klog.V(1).Infof("workload (%s) %s/%s is global NIMService; cleanup spread services",
			workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName())
		clusterList, err := clusterLister.List(labels.Everything())
		if err != nil {
			klog.Warningf("error getting cluster list for NIMService global service cleanup (%s) %s/%s: %s",
				workload.GroupVersionKind(), workload.GetNamespace(), workload.GetName(), err)
			return
		}
		for _, cluster := range clusterList {
			if cluster.Name != clusterName {
				err := deleteSchedule(ctx, cpClient, cluster.GetName(), ServiceKind,
					workload.GetNamespace(), workload.GetName())
				if err != nil {
					klog.Warningf("Error deleting service %s/%s on cluster %s: %s",
						workload.GetNamespace(), workload.GetName(), cluster.GetName(), err)
				}
			}
		}
	}
}

func CleanupRayMultiClusterSpreadObjects(
	ctx context.Context,
	cpClient, clusterClient client.Client,
	clusterName string,
	runningWorkload *unstructured.Unstructured,
) error {
	workloadNamespace := runningWorkload.GetNamespace()
	workloadName := runningWorkload.GetName()
	workloadSpreadAnnotationVal := runningWorkload.GetAnnotations()[SpreadAcrossAnnotation]

	rayClusterName := getRayClusterName(runningWorkload)
	if len(rayClusterName) == 0 {
		return fmt.Errorf("%s/%s has no ray cluster name label", workloadNamespace, workloadName)
	}

	serviceName := rayClusterName + "-head-svc"
	_, _, targetClustersWithAnyValues, _ := parseSpreadOntoAnnotation(workloadSpreadAnnotationVal)
	targetClustersReplicas := getTargetClustersReplicas(targetClustersWithAnyValues, 0, RayWorkerPod)
	for targetCluster := range targetClustersReplicas {
		if targetCluster != clusterName {
			klog.V(2).Infof("Cleaning up service %s/%s on cluster %s", workloadNamespace, serviceName, targetCluster)
			err := deleteSchedule(ctx, cpClient, targetCluster, ServiceKind, workloadNamespace, serviceName)
			if err != nil {
				klog.Warningf("Error deleting service %s/%s on cluster %s: %s",
					workloadNamespace, serviceName, targetCluster, err)
			}
		}
	}

	placeholderPods, err := getRayClusterPlaceholderPods(ctx, clusterClient, workloadNamespace, rayClusterName)
	if err != nil {
		return err
	}
	klog.V(2).Infof("Cleaning up %s/%s placeholder and spread pods for ray cluster name %s",
		workloadNamespace, workloadName, rayClusterName)
	delRayClusterPlaceholderPods(ctx, cpClient, clusterClient, clusterName, placeholderPods, len(placeholderPods))
	return nil
}

func delRayClusterPlaceholderPods(
	ctx context.Context,
	cpClient, clusterClient client.Client,
	clusterName string,
	placeholderPods []*corev1.Pod,
	maxCount int,
) {
	for ind, pod := range placeholderPods {
		if ind >= maxCount {
			break
		}
		reschedCluster := pod.GetAnnotations()[ReschedToAnnotation]
		delPod := PrepareForPlaceholderDelete(ctx, cpClient, clusterClient, clusterName, reschedCluster, pod)
		klog.V(2).Infof("Deleting placeholder pod %s/%s", delPod.GetNamespace(), delPod.GetName())
		err := clusterClient.Delete(ctx, delPod)
		if err != nil {
			klog.Warningf("Error deleting placeholder pod %s/%s on cluster %s: %s", pod.GetNamespace(),
				pod.GetName(), clusterName, err)
		}
	}
}

func getRayClusterPlaceholderPods(
	ctx context.Context,
	clusterClient client.Client,
	workloadNamespace, rayClusterName string,
) (placeholderPods []*corev1.Pod, err error) {
	podList := &corev1.PodList{}
	labelSelector, err := labels.Parse(fmt.Sprintf("%s=%s", RayClusterName, rayClusterName))
	if err != nil {
		return placeholderPods, err
	}
	err = clusterClient.List(ctx, podList, &client.ListOptions{Namespace: workloadNamespace, LabelSelector: labelSelector})
	if err != nil {
		return placeholderPods, err
	}
	klog.V(3).Infof("Found %d pods for ray cluster %s", len(podList.Items), rayClusterName)
	for _, pod := range podList.Items {
		annotationVal := pod.GetAnnotations()[SpreadAcrossAnnotation]
		reschedCluster := pod.GetAnnotations()[ReschedToAnnotation]
		if (len(annotationVal) != 0) || (len(reschedCluster) == 0) {
			continue
		}
		podCopy := pod
		placeholderPods = append(placeholderPods, &podCopy)
	}
	klog.V(3).Infof("Found %d placeholder pods for ray cluster %s", len(placeholderPods), rayClusterName)
	return placeholderPods, nil
}

func PrepareForPlaceholderDelete(
	ctx context.Context,
	cpClient, clusterClient client.Client,
	clusterName, reschedCluster string,
	pod *corev1.Pod,
) *corev1.Pod {
	klog.V(2).Infof("Cleaning up spread rescheduled pod and finalizers for %s/%s", pod.GetNamespace(), pod.GetName())
	origPodName := strings.TrimSuffix(pod.GetName(), placeholderSuffix)
	err := deleteSchedule(ctx, cpClient, reschedCluster, PodKind, pod.GetNamespace(), origPodName)
	if err != nil {
		klog.Warningf("Error deleting rescheduled pod %s/%s on cluster %s: %s",
			pod.GetNamespace(), origPodName, reschedCluster, err)
	}
	delPod, err := removePodFinalizers(ctx, clusterClient, pod)
	if err != nil {
		klog.Warningf("Error deleting finalizer on placeholder pod %s/%s on cluster %s: %s",
			pod.GetNamespace(), pod.GetName(), clusterName, err)
	}
	return delPod
}

// addLabel adds label to unstructured object
func addLabel(unstr *unstructured.Unstructured, k string, v string) {
	labels := unstr.GetLabels()

	if labels == nil {
		labels = make(map[string]string, 1)
	}
	labels[k] = v
	unstr.SetLabels(labels)
}

// toUnstructured converts the runtime object to unstructured
// toUnstructured converts a runtime.Object to Unstructured.
//
// When obj is already *unstructured.Unstructured (e.g. straight from an
// informer store), the converter returns the underlying map WITHOUT copying —
// the result aliases the informer cache. Treat it as read-only and DeepCopy
// before any mutation, or the cache gets corrupted.
func toUnstructured(obj runtime.Object) (*unstructured.Unstructured, error) {
	unstructuredObj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)

	if err != nil {
		return nil, err
	}

	return &unstructured.Unstructured{Object: unstructuredObj}, nil
}

// hasStatusChanged checks whether the status has changed from oldObject to newObject
func hasStatusChanged(oldObject *unstructured.Unstructured, newObject *unstructured.Unstructured) bool {
	oldMap, inOld, err := unstructured.NestedMap(oldObject.Object, "status")
	if err != nil {
		return false
	}
	newMap, inNew, err := unstructured.NestedMap(newObject.Object, "status")
	if err != nil {
		return false
	}

	// if the status field exists in one object and not in the other
	// we conclude that the status has changed
	if (!inOld && inNew) || (!inNew && inOld) {
		return true
	}

	return !reflect.DeepEqual(oldMap, newMap)
}

// jobIsTerminal returns true if the CP Job has a Complete=True or Failed=True
// condition (terminal states where status is immutable).
func jobIsTerminal(obj *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		cm, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if (cm["type"] == "Complete" || cm["type"] == "Failed") && cm["status"] == "True" {
			return true
		}
	}
	return false
}

func copyStatus(fromObject *unstructured.Unstructured, toObject *unstructured.Unstructured) {
	// Early exit if status hasn't changed to avoid unnecessary map allocations.
	// However, we must still proceed if there's a generation mismatch that needs
	// the ArgoCD-specific observedGeneration update (see below).
	fromGeneration := fromObject.GetGeneration()
	toGeneration := toObject.GetGeneration()
	if !hasStatusChanged(fromObject, toObject) && fromGeneration == toGeneration {
		return
	}

	status, found, err := unstructured.NestedMap(fromObject.Object, "status")
	if !found || err != nil {
		return
	}

	// Note: ArgoCD expects .metadata.generation to be equal to .status.observedGeneration for a k8s object to be
	// considered synced. Code below is thus a workaround to allow Nova to interoperate with ArgoCD.

	observedGeneration, found, err := unstructured.NestedInt64(status, "observedGeneration")
	if found && err == nil {
		// this is for ArgoCD to mark replicaset as "Healthy". We update status.observedGeneration but there are cases when
		// object in workload cluster has generation X and status.observedGeneration X
		// but object in control plane has generation X+1 so if we just update the status with status.observedGeneration X
		// ArgoCD will mark Replicaset as "Progressing" because Argo controller considers object "Healthy"
		// when .metadata.generation == .status.observedGeneration
		if observedGeneration == fromObject.GetGeneration() && toObject.GetGeneration() != fromObject.GetGeneration() {
			// this is ArgoCD specific hack so we show resource as Healthy
			klog.V(3).Infof("fromObject %s generation & observedGeneration is %v but toObject generation is %v", fromObject.GetName(), observedGeneration, toObject.GetGeneration())
			err := unstructured.SetNestedField(status, toObject.GetGeneration(), "observedGeneration")
			if err != nil {
				klog.Warningf("cannot update observedGeneration to %v", toObject.GetGeneration())
			}
		}
	}
	// Terminal Jobs (Complete=True or Failed=True) have immutable status;
	// overwriting with a re-created workload's status violates Kubernetes invariants.
	if toObject.GetKind() == JobKind && jobIsTerminal(toObject) {
		return
	}

	_ = unstructured.SetNestedMap(toObject.Object, status, "status")
}

// isNamespaced returns false if no namespace field exists
func isObjectNamespaced(obj *unstructured.Unstructured) bool {
	// TODO: think of a better way to check if a kind is namespaced
	_, found, err := unstructured.NestedString(obj.UnstructuredContent(), "metadata", "namespace")
	return err == nil && found // only true if found without error (string field "namespace" found)
}

// newEmptyUnstructured creates a new, empty unstructured object
func newEmptyUnstructured(gvk schema.GroupVersionKind) *unstructured.Unstructured {
	unstr := &unstructured.Unstructured{
		Object: map[string]interface{}{},
	}

	unstr.SetGroupVersionKind(gvk)
	return unstr
}

func delAnnotation(annotations map[string]string, annotationKey string) map[string]string {
	if annotations == nil {
		return annotations
	}
	delete(annotations, annotationKey)
	return annotations
}

func addAnnotation(annotations map[string]string, annotationKey, annotationVal string) map[string]string {
	if annotations == nil {
		annotations = make(map[string]string, 1)
	}
	annotations[annotationKey] = annotationVal
	return annotations
}

func AddRayPodAnnotations(rayClusterSpec *rayv1.RayClusterSpec, annotationKey, annotationVal string) {
	serviceAnnotations := addAnnotation(rayClusterSpec.HeadServiceAnnotations, annotationKey, annotationVal)
	rayClusterSpec.HeadServiceAnnotations = serviceAnnotations
	headAnnotations := addAnnotation(rayClusterSpec.HeadGroupSpec.Template.GetAnnotations(), annotationKey, annotationVal)
	rayClusterSpec.HeadGroupSpec.Template.SetAnnotations(headAnnotations)
	for ind := range rayClusterSpec.WorkerGroupSpecs {
		workerAnnotations := addAnnotation(rayClusterSpec.WorkerGroupSpecs[ind].Template.GetAnnotations(), annotationKey, annotationVal)
		rayClusterSpec.WorkerGroupSpecs[ind].Template.SetAnnotations(workerAnnotations)
	}
}

func AddAnnotationToPodSpecs(
	u *unstructured.Unstructured, gvk schema.GroupVersionKind, annotationKey, annotationVal string,
) *unstructured.Unstructured {
	uc := u.UnstructuredContent()
	switch gvk.Kind {
	case RayClusterKind:
		klog.V(4).Infof("Adding annotations for RayCluster")
		rayCluster := &rayv1.RayCluster{}
		_ = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, rayCluster)
		AddRayPodAnnotations(&rayCluster.Spec, annotationKey, annotationVal)
		newu, _ := toUnstructured(rayCluster)
		return newu
	case RayJobKind:
		klog.V(4).Infof("Adding annotations for RayJob")
		rayJob := &rayv1.RayJob{}
		_ = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, rayJob)
		if rayJob.Spec.RayClusterSpec != nil {
			AddRayPodAnnotations(rayJob.Spec.RayClusterSpec, annotationKey, annotationVal)
			newu, _ := toUnstructured(rayJob)
			return newu
		}
	case RayServiceKind:
		klog.V(4).Infof("Adding annotations for RayService")
		rayService := &rayv1.RayService{}
		_ = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, rayService)
		AddRayPodAnnotations(&rayService.Spec.RayClusterSpec, annotationKey, annotationVal)
		newu, _ := toUnstructured(rayService)
		return newu
	default:
		klog.Warningf("AddAnnotationToPodSpecs called for unexpected kind %s (ignored)", gvk.Kind)
	}
	return u
}

func addJobSubmitterTemplateResourcesToPodRequest(podRequest *PodRequest, submitterTemplate *corev1.PodTemplateSpec) {
	var submitterRequests, submitterLimits corev1.ResourceList

	if submitterTemplate == nil {
		// Default job submitter resource requests and limits
		submitterRequests = corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("200Mi")}
		submitterLimits = corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")}
	} else {
		submitterRequests, submitterLimits = PodRequestsAndLimits(&submitterTemplate.Spec)
	}

	if len(podRequest.PodSpec.Containers) == 0 {
		return
	}
	headContainer := podRequest.PodSpec.Containers[0]
	addResourceList(headContainer.Resources.Requests, submitterRequests)
	addResourceList(headContainer.Resources.Limits, submitterLimits)
}

func addAutoscalerSidecarResourcesToPodRequest(podRequest *PodRequest, rayClusterSpec rayv1.RayClusterSpec) {
	if rayClusterSpec.EnableInTreeAutoscaling != nil && *rayClusterSpec.EnableInTreeAutoscaling &&
		len(podRequest.PodSpec.Containers) > 0 { // Increase head resources by autoscaler sidecar request/limit

		// Default autoscaler resource requests and limits
		autoscalerRequests := corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi")}
		autoscalerLimits := corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("512Mi")}

		if rayClusterSpec.AutoscalerOptions != nil && rayClusterSpec.AutoscalerOptions.Resources != nil {
			if rayClusterSpec.AutoscalerOptions.Resources.Requests != nil {
				autoscalerRequests = rayClusterSpec.AutoscalerOptions.Resources.Requests
			}
			if rayClusterSpec.AutoscalerOptions.Resources.Limits != nil {
				autoscalerLimits = rayClusterSpec.AutoscalerOptions.Resources.Limits
			}
		}

		headContainer := podRequest.PodSpec.Containers[0]
		addResourceList(headContainer.Resources.Requests, autoscalerRequests)
		addResourceList(headContainer.Resources.Limits, autoscalerLimits)
	}
}

// rayWorkerPodRequestName returns the name of the pod request for worker group groupName of the Ray cluster rayName
// (a RayCluster, or the RayJob or RayService that creates one) in rayNamespace.
func rayWorkerPodRequestName(rayName, groupName, rayNamespace string) string {
	return componentPodRequestName(RayWorkerPod, rayName, groupName, rayNamespace)
}

// componentPodRequestName returns the name of the pod request of type podReqType for component componentName (e.g. a
// Ray worker group, a Dynamo service, a JobSet replicated job or a Milvus component) of the object objName in
// objNamespace.  Component names are unique only within an object, so the name includes objName; "/" cannot occur in
// either name, so the two stay separable.
func componentPodRequestName(podReqType, objName, componentName, objNamespace string) string {
	return podReqType + ":" + objName + "/" + componentName + ":" + objNamespace
}

// componentPodRequestTypes are the pod request types named by componentPodRequestName, which formerly were named
// <type>:<component>:<namespace>, without the object name.
var componentPodRequestTypes = map[string]bool{
	RayWorkerPod:              true,
	DynamoGraphDeploymentKind: true,
	JobSetKind:                true,
	MilvusKind:                true,
}

// upgradeLegacyComponentPodRequestName returns podReqName, a pod request name of the object objName, with the name of
// a component pod request in the form used before it included the object name, <type>:<component>:<namespace>, as
// written in the spread annotations of objects placed by older versions, replaced by its current form.  Other names
// are returned unchanged.
func upgradeLegacyComponentPodRequestName(objName, podReqName string) string {
	parts := strings.Split(podReqName, ":")
	if len(parts) != 3 || !componentPodRequestTypes[parts[0]] || strings.Contains(parts[1], "/") {
		return podReqName
	}
	return componentPodRequestName(parts[0], objName, parts[1], parts[2])
}

// Return the pod requests that comprise rayClusterSpec.
// If currentClusterName !empty, set available and desired worker replicas to those in the ray cluster status field.
// If returnPlacedReqs=true, return placed head and worker pods in clusterPlacedPodReqs and the rest in podRequests,
// Else return all pods in podRequests.
func addRayPodRequests(
	podRequests []*PodRequest,
	clusterPlacedPodReqs map[string]map[string]*PodRequest,
	rayName, rayNamespace string,
	rayClusterSpec rayv1.RayClusterSpec,
	rayJobSubmissionMode *rayv1.JobSubmissionMode,
	rayJobSubmitterPodTemplate *corev1.PodTemplateSpec,
	rayClusterStatus rayv1.RayClusterStatus,
	currentClusterName string,
	returnPlacedReqs bool,
) ([]*PodRequest, map[string]map[string]*PodRequest) {

	placedPodReqs := make(map[string]*PodRequest, 1)

	headPodRequest := PodRequest{PodSpec: &rayClusterSpec.HeadGroupSpec.Template.Spec, Replicas: 1,
		Labels: rayClusterSpec.HeadGroupSpec.Template.Labels,
		Name:   RayHeadPod + ":" + rayName + ":" + rayNamespace}
	addAutoscalerSidecarResourcesToPodRequest(&headPodRequest, rayClusterSpec)

	if rayJobSubmissionMode != nil && *rayJobSubmissionMode == rayv1.K8sJobMode {
		klog.V(4).Info("Rayjob to run job submitter as pod; add needed resources to Ray cluster head")
		addJobSubmitterTemplateResourcesToPodRequest(&headPodRequest, rayJobSubmitterPodTemplate)
	}

	availableWorkerReplicas := int32(0)
	desiredWorkerReplicas := int32(0)
	if currentClusterName != EmptyClusterName {
		availableWorkerReplicas = rayClusterStatus.AvailableWorkerReplicas
		desiredWorkerReplicas = rayClusterStatus.DesiredWorkerReplicas
	}

	if returnPlacedReqs && currentClusterName != EmptyClusterName {
		// Assumes head pod is always able to be scheduled on current cluster.
		placedPodReqs[headPodRequest.Name] = &headPodRequest
	} else {
		podRequests = append(podRequests, &headPodRequest)
	}

	for _, workerGroup := range rayClusterSpec.WorkerGroupSpecs {
		workerSpecReplicas := *workerGroup.Replicas
		numRequested := max(workerSpecReplicas, desiredWorkerReplicas)
		numAvail := min(availableWorkerReplicas, numRequested)
		if returnPlacedReqs && numAvail > 0 { // numAvail > 0 -> currentClusterName != EmptyClusterName
			workerPodRequest := PodRequest{PodSpec: &workerGroup.Template.Spec, Replicas: numAvail,
				Labels: workerGroup.Template.Labels,
				Name:   rayWorkerPodRequestName(rayName, workerGroup.GroupName, rayNamespace)}
			placedPodReqs[workerPodRequest.Name] = &workerPodRequest
			numRequested -= numAvail
			availableWorkerReplicas -= numAvail
		}
		if numRequested > 0 {
			workerPodRequest := PodRequest{PodSpec: &workerGroup.Template.Spec, Replicas: numRequested,
				Labels: workerGroup.Template.Labels,
				Name:   rayWorkerPodRequestName(rayName, workerGroup.GroupName, rayNamespace)}
			podRequests = append(podRequests, &workerPodRequest)
		}
	}

	if len(placedPodReqs) > 0 {
		clusterPlacedPodReqs[currentClusterName] = placedPodReqs
	}
	return podRequests, clusterPlacedPodReqs
}

// Note: Currently, github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1 is using the v2.0.1 version to avoid
// build problems with v3; the v2 version of NIMService does not include v3 fields, most notably draResources.
// Hence, this code is using a local gocode version of the v3.1.0 NIMService CRD.
func getNIMServiceDRAResourceClaims(uc map[string]any) []corev1.PodResourceClaim {
	resourceClaims := make([]corev1.PodResourceClaim, 0)

	nimServiceDra := &nimservicev1alpha1.NIMService{}
	nimServiceDraErr := runtime.DefaultUnstructuredConverter.FromUnstructured(uc, nimServiceDra)
	if nimServiceDraErr != nil {
		klog.Warningf("Ignoring error %s in decoding NIMService %+v", nimServiceDraErr, uc)
		return resourceClaims
	}
	klog.V(4).Infof("NIMService v3.1.0: %+v", nimServiceDra)
	if len(nimServiceDra.Spec.DraResources) == 0 {
		return resourceClaims
	}

	for _, draRes := range nimServiceDra.Spec.DraResources {
		// Exactly one of ResourceClaimName, ResourceClaimTemplateName, ClaimCreationSpec is non-nil.
		switch {
		case draRes.ResourceClaimName != nil:
			resourceClaims = append(resourceClaims,
				corev1.PodResourceClaim{ResourceClaimName: draRes.ResourceClaimName})
		case draRes.ResourceClaimTemplateName != nil:
			resourceClaims = append(resourceClaims,
				corev1.PodResourceClaim{ResourceClaimTemplateName: draRes.ResourceClaimTemplateName})
		case draRes.ClaimCreationSpec != nil:
			klog.Warningf("ClaimCreationSpec currently unsupported, ignoring in NIMService %+v", uc)
		}
	}
	return resourceClaims
}

// extractPodSpecAndReplicas extracts just the PodSpec and replica count directly
// from the unstructured map, avoiding full typed object conversion. This is
// significantly cheaper than FromUnstructured for Deployment/StatefulSet/Job/etc.
func extractPodSpecAndReplicas(uc map[string]interface{}, kind string) (*corev1.PodSpec, int32, error) {
	var podSpecMap map[string]interface{}
	var found bool
	var err error
	if kind == CronJobKind {
		podSpecMap, found, err = nestedMapNoCopy(uc, "spec", "jobTemplate", "spec", "template", "spec")
	} else {
		podSpecMap, found, err = nestedMapNoCopy(uc, "spec", "template", "spec")
	}
	if err != nil || !found {
		return nil, 0, fmt.Errorf("cannot extract pod spec from %s: err=%v found=%v", kind, err, found)
	}
	podSpec := &corev1.PodSpec{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(podSpecMap, podSpec); err != nil {
		return nil, 0, fmt.Errorf("converting pod spec for %s: %w", kind, err)
	}

	var replicas int32
	switch kind {
	case JobKind:
		p, found, err := unstructured.NestedInt64(uc, "spec", "parallelism")
		if err != nil || !found {
			// parallelism absent defaults to 1 per Kubernetes API semantics.
			replicas = 1
		} else {
			replicas = int32(p)
		}
	case CronJobKind:
		p, found, err := unstructured.NestedInt64(uc, "spec", "jobTemplate", "spec", "parallelism")
		if err != nil || !found {
			// parallelism absent defaults to 1 per Kubernetes API semantics.
			replicas = 1
		} else {
			replicas = int32(p)
		}
	case DaemonSetKind:
		// DaemonSet runs on every eligible node; use sentinel value.
		replicas = -100
	default:
		// Deployment, StatefulSet, ReplicaSet: read spec.replicas.
		r, found, err := unstructured.NestedInt64(uc, "spec", "replicas")
		if err != nil || !found {
			// replicas absent defaults to 1 per Kubernetes API semantics.
			replicas = 1
		} else {
			replicas = int32(r)
		}
	}

	return podSpec, replicas, nil
}

// extractPodTemplateLabels returns the labels in the pod template of a Deployment/StatefulSet/Job/etc.
func extractPodTemplateLabels(uc map[string]interface{}, kind string) map[string]string {
	path := []string{"spec", "template", "metadata", "labels"}
	if kind == CronJobKind {
		path = []string{"spec", "jobTemplate", "spec", "template", "metadata", "labels"}
	}
	podLabels, _, _ := unstructured.NestedStringMap(uc, path...)
	return podLabels
}

// Return true if k8s kind includes a pod request; all kinds here should be handled in GetPodRequestsFromObject
func IsPodRequestKind(kind string) bool {
	podRequestKinds := []string{
		PodKind,
		DeploymentKind,
		StatefulSetKind,
		JobKind,
		CronJobKind,
		DaemonSetKind,
		ReplicaSetKind,
		NIMCacheKind,
		NIMServiceKind,
		RayClusterKind,
		RayJobKind,
		RayServiceKind,
		DynamoGraphDeploymentKind,
		LeaderWorkerSetKind,
		KServeInferenceServiceKind,
		PyTorchJobKind,
		JobSetKind,
		MilvusKind,
	}
	return slices.Contains(podRequestKinds, kind)
}

// Return podRequests associated with the specified object of gvk kind.
// If currentClusterName !empty, set available and desired Ray worker replicas to those in the ray cluster status field.
// If returnPlacedReqs=true, return placed head and worker pods in clusterPlacedPodReqs and the rest in podRequests,
// Else return all pods in podRequests.
// nolint:cyclop
func GetPodRequestsFromObject(
	ctx context.Context,
	u *unstructured.Unstructured,
	gvk schema.GroupVersionKind,
	currentClusterName string,
	returnPlacedReqs bool,
) (podRequests []*PodRequest, clusterPlacedPodReqs map[string]map[string]*PodRequest) {
	clusterPlacedPodReqs = make(map[string]map[string]*PodRequest, 1)
	if !IsPodRequestKind(gvk.Kind) {
		klog.V(4).Infof("kind %s assumed to have no pod spec", gvk.Kind)
		return podRequests, clusterPlacedPodReqs
	}

	uc := u.UnstructuredContent()
	var err error
	switch gvk.Kind {
	case PodKind:
		// Convert full Pod — PodSpec is the Pod's own spec, no shortcut possible.
		pod := &corev1.Pod{}
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, pod)
		if err == nil {
			podRequest := PodRequest{PodSpec: &pod.Spec, Replicas: 1, Labels: pod.Labels,
				Name: PodKind + ":" + pod.Name + ":" + pod.Namespace}
			podRequests = append(podRequests, &podRequest)
		}
	case DeploymentKind, StatefulSetKind, JobKind, CronJobKind, DaemonSetKind, ReplicaSetKind:
		// Extract PodSpec and replicas directly from the unstructured map,
		// avoiding full typed object conversion (Deployment/StatefulSet/etc.).
		// This eliminates reflection overhead for unused fields like selector,
		// strategy, revisionHistoryLimit, etc.
		podSpec, replicas, reqErr := extractPodSpecAndReplicas(uc, gvk.Kind)
		if reqErr == nil {
			name := u.GetName()
			namespace := u.GetNamespace()
			podRequest := PodRequest{PodSpec: podSpec, Replicas: replicas,
				Labels: extractPodTemplateLabels(uc, gvk.Kind),
				Name:   gvk.Kind + ":" + name + ":" + namespace}
			podRequests = append(podRequests, &podRequest)
		} else {
			err = reqErr
		}
	case NIMCacheKind:
		klog.V(4).Infof("Adding pod request for NIMCache")
		nodeSelector, _, _ := unstructured.NestedStringMap(uc, "spec", "nodeSelector")
		tolerationsRaw, _, _ := nestedSliceNoCopy(uc, "spec", "tolerations")
		var nimCacheResources corev1.ResourceRequirements
		if resourcesRaw, found, _ := nestedMapNoCopy(uc, "spec", "resources"); found {
			rl := parseResourceList(resourcesRaw)
			nimCacheResources = corev1.ResourceRequirements{Requests: rl, Limits: rl.DeepCopy()}
		}
		klog.V(4).Infof("NIMCache: resources=%+v", nimCacheResources)
		podSpec := corev1.PodSpec{
			Containers:   []corev1.Container{{Resources: nimCacheResources}},
			NodeSelector: nodeSelector,
			Tolerations:  parseUnstructuredTolerations(tolerationsRaw),
		}
		podRequests = append(podRequests, &PodRequest{PodSpec: &podSpec, Replicas: 1,
			Name: NIMCacheKind + ":" + u.GetName() + ":" + u.GetNamespace()})
	case NIMServiceKind:
		klog.V(4).Infof("Adding pod requests for NIMService")
		nodeSelector, _, _ := unstructured.NestedStringMap(uc, "spec", "nodeSelector")
		tolerationsRaw, _, _ := nestedSliceNoCopy(uc, "spec", "tolerations")
		replicas, _, _ := unstructured.NestedInt64(uc, "spec", "replicas")
		var resources corev1.ResourceRequirements
		if reqRaw, found, _ := nestedMapNoCopy(uc, "spec", "resources", "requests"); found {
			resources.Requests = parseResourceList(reqRaw)
		}
		if limRaw, found, _ := nestedMapNoCopy(uc, "spec", "resources", "limits"); found {
			resources.Limits = parseResourceList(limRaw)
		}
		klog.V(4).Infof("NIMService: replicas=%d resources=%+v", replicas, resources)
		podSpec := corev1.PodSpec{
			Containers:     []corev1.Container{{Resources: resources}},
			NodeSelector:   nodeSelector,
			Tolerations:    parseUnstructuredTolerations(tolerationsRaw),
			ResourceClaims: getNIMServiceDRAResourceClaims(uc),
			Affinity:       parseUnstructuredNodeAffinity(uc, "spec", "affinity", "nodeAffinity"),
		}
		podRequests = append(podRequests, &PodRequest{PodSpec: &podSpec, Replicas: int32(replicas),
			Name: NIMServiceKind + ":" + u.GetName() + ":" + u.GetNamespace()})
	case RayClusterKind:
		klog.V(4).Infof("Adding pod requests for RayCluster")
		rayCluster := &rayv1.RayCluster{}
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, rayCluster)
		if err == nil {
			podRequests, clusterPlacedPodReqs = addRayPodRequests(podRequests, clusterPlacedPodReqs,
				rayCluster.Name, rayCluster.Namespace, rayCluster.Spec,
				nil, nil,
				rayCluster.Status, currentClusterName, returnPlacedReqs)
		}
	case RayJobKind:
		klog.V(4).Infof("Adding pod requests for RayJob")
		rayJob := &rayv1.RayJob{}
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, rayJob)
		if err == nil {
			if rayJob.Spec.RayClusterSpec != nil {
				podRequests, clusterPlacedPodReqs = addRayPodRequests(podRequests, clusterPlacedPodReqs,
					rayJob.Name, rayJob.Namespace, *rayJob.Spec.RayClusterSpec,
					&rayJob.Spec.SubmissionMode, rayJob.Spec.SubmitterPodTemplate,
					rayJob.Status.RayClusterStatus, currentClusterName, returnPlacedReqs)
			}
		}
	case RayServiceKind:
		klog.V(4).Infof("Adding pod requests for RayService")
		rayService := &rayv1.RayService{}
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, rayService)
		if err == nil {
			clusterStatus := rayService.Status.ActiveServiceStatus.RayClusterStatus
			if rayService.Status.PendingServiceStatus.RayClusterName != "" {
				clusterStatus = rayService.Status.PendingServiceStatus.RayClusterStatus
			}
			podRequests, clusterPlacedPodReqs = addRayPodRequests(podRequests, clusterPlacedPodReqs,
				rayService.Name, rayService.Namespace, rayService.Spec.RayClusterSpec,
				nil, nil,
				clusterStatus, currentClusterName, returnPlacedReqs)
		}
	case DynamoGraphDeploymentKind:
		klog.V(4).Infof("Adding pod requests for DynamoGraphDeployment")
		dgdPodRequests, dgdErr := GetDGDPodRequests(ctx, u)
		if dgdErr == nil {
			podRequests = append(podRequests, dgdPodRequests...)
		} else {
			err = dgdErr
		}
	case LeaderWorkerSetKind:
		klog.V(4).Infof("Adding pod requests for LeaderWorkerSet")
		lwsPodRequests, lwsErr := GetLWSPodRequests(ctx, u)
		if lwsErr == nil {
			podRequests = append(podRequests, lwsPodRequests...)
		} else {
			err = lwsErr
		}
	case KServeInferenceServiceKind:
		klog.V(4).Infof("Adding pod requests for KServe InferenceService")
		kservePodRequests, kserveErr := GetKServePodRequests(ctx, u)
		if kserveErr == nil {
			podRequests = append(podRequests, kservePodRequests...)
		} else {
			err = kserveErr
		}
	case PyTorchJobKind:
		klog.V(4).Infof("Adding pod requests for PyTorchJob")
		pyTorchJobPodRequests, pyTorchErr := GetPyTorchJobPodRequests(ctx, u)
		if pyTorchErr == nil {
			podRequests = append(podRequests, pyTorchJobPodRequests...)
		} else {
			err = pyTorchErr
		}
	case JobSetKind:
		klog.V(4).Infof("Adding pod requests for JobSet")
		jobSetPodRequests, jobSetErr := GetJobSetPodRequests(ctx, u)
		if jobSetErr == nil {
			podRequests = append(podRequests, jobSetPodRequests...)
		} else {
			err = jobSetErr
		}
	case MilvusKind:
		klog.V(4).Infof("Adding pod requests for Milvus")
		milvusPodRequests, milvusErr := GetMilvusPodRequests(ctx, u)
		if milvusErr == nil {
			podRequests = append(podRequests, milvusPodRequests...)
		} else {
			err = milvusErr
		}
	default:
		klog.V(4).Infof("kind %s assumed to have no pod spec", gvk.Kind)
	}
	if err != nil {
		klog.Warningf("GetPodRequestsFromObject ignoring error: %s", err)
	}
	for ind, podReq := range podRequests {
		klog.V(4).Infof("placement podRequest %d %+v", ind, *podReq)
	}
	return podRequests, clusterPlacedPodReqs
}

// parseResourceList converts a flat unstructured resource map (e.g. {"cpu": "4", "memory": "16Gi",
// "nvidia.com/gpu": "1"}) into a corev1.ResourceList. Unknown or unparseable entries are skipped.
func parseResourceList(raw map[string]interface{}) corev1.ResourceList {
	rl := make(corev1.ResourceList, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			if q, err := resource.ParseQuantity(s); err == nil {
				rl[corev1.ResourceName(k)] = q
			}
		}
	}
	return rl
}

// parseUnstructuredNodeAffinity returns an Affinity holding only the node affinity found at the given
// path in obj, or nil if it is absent or malformed.
func parseUnstructuredNodeAffinity(obj map[string]interface{}, path ...string) *corev1.Affinity {
	raw, found, err := nestedMapNoCopy(obj, path...)
	if !found || err != nil {
		return nil
	}
	nodeAffinity := &corev1.NodeAffinity{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, nodeAffinity); err != nil {
		klog.V(4).Infof("ignoring malformed node affinity at %v: %v", path, err)
		return nil
	}
	return &corev1.Affinity{NodeAffinity: nodeAffinity}
}

// nestedMapNoCopy is unstructured.NestedMap without the deep copy. The returned map aliases obj (which
// may be an informer-cache object), so callers must treat it as read-only.
func nestedMapNoCopy(obj map[string]interface{}, fields ...string) (map[string]interface{}, bool, error) {
	val, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if !found || err != nil {
		return nil, found, err
	}
	m, ok := val.(map[string]interface{})
	if !ok {
		return nil, false, fmt.Errorf("%v accessor error: %v is of the type %T, expected map[string]interface{}", fields, val, val)
	}
	return m, true, nil
}

// nestedSliceNoCopy is unstructured.NestedSlice without the deep copy. The returned slice aliases obj
// (which may be an informer-cache object), so callers must treat it as read-only.
func nestedSliceNoCopy(obj map[string]interface{}, fields ...string) ([]interface{}, bool, error) {
	val, found, err := unstructured.NestedFieldNoCopy(obj, fields...)
	if !found || err != nil {
		return nil, found, err
	}
	s, ok := val.([]interface{})
	if !ok {
		return nil, false, fmt.Errorf("%v accessor error: %v is of the type %T, expected []interface{}", fields, val, val)
	}
	return s, true, nil
}

// parseUnstructuredTolerations converts a []interface{} toleration slice from an
// unstructured object into []corev1.Toleration, skipping malformed entries.
func parseUnstructuredTolerations(raw []interface{}) []corev1.Toleration {
	tolerations := make([]corev1.Toleration, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		t := corev1.Toleration{}
		if v, ok := m["key"].(string); ok {
			t.Key = v
		}
		if v, ok := m["operator"].(string); ok {
			t.Operator = corev1.TolerationOperator(v)
		}
		if v, ok := m["value"].(string); ok {
			t.Value = v
		}
		if v, ok := m["effect"].(string); ok {
			t.Effect = corev1.TaintEffect(v)
		}
		if v, ok := m["tolerationSeconds"].(int64); ok {
			t.TolerationSeconds = &v
		}
		tolerations = append(tolerations, t)
	}
	return tolerations
}

// Called when workload that requires NVIDIA GPUs is to be launched on cluster w/addNvidiaRuntimeClass set;
// Sets runtimeClassName:nvidia in workload podSpec.  Initially only supported for standard K8s objects,
// not for custom resource objects.
func AddNvidiaRuntimeClassName(workload *unstructured.Unstructured) error {
	switch workload.GetKind() {
	case PodKind:
		return unstructured.SetNestedField(workload.UnstructuredContent(), "nvidia", "spec", "runtimeClassName")
	case DeploymentKind, StatefulSetKind, JobKind, DaemonSetKind, ReplicaSetKind:
		return unstructured.SetNestedField(workload.UnstructuredContent(), "nvidia", "spec", "template", "spec", "runtimeClassName")
	case CronJobKind:
		return unstructured.SetNestedField(workload.UnstructuredContent(), "nvidia", "spec", "jobTemplate", "spec", "template", "spec", "runtimeClassName")
	case NIMCacheKind, NIMServiceKind, RayClusterKind, RayJobKind, RayServiceKind, DynamoGraphDeploymentKind, LeaderWorkerSetKind, KServeInferenceServiceKind, PyTorchJobKind, JobSetKind, MilvusKind:
		return fmt.Errorf("placement of object %v using NVIDIA GPUs on cluster w/addNvidiaRuntimeClass set unsupported", workload)
	default:
		return fmt.Errorf("placement of object %v using NVIDIA GPUs on cluster w/addNvidiaRuntimeClass set unexpected", workload)
	}
}
