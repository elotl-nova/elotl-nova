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
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	nimv1alpha1 "github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

func SetScheduleGroupFieldsForReschedule(groupFresh *policyv1alpha1.ScheduleGroup, markUnscheduledKey string) {
	groupFresh.Scheduled = false
	groupFresh.LastStatusUpdate = metav1.Now()
	groupLabels := groupFresh.GetLabels()
	if groupLabels == nil {
		groupLabels = make(map[string]string, 1)
	}
	groupLabels[markUnscheduledKey] = "true"
	groupFresh.SetLabels(groupLabels)
}

// markScheduleGroupAsNotScheduled unsets the Scheduled field in a ScheduleGroup to indicate
// that a new target cluster for this Schedule group needs to be determined.
// (Pawel): Changing the ScheduleGroup.scheduled from true to false will trigger reconcile of the ScheduleGroup
// and the workload cleanup will be handled there (in schedule_group_controller.go#ScheduleGroupController.Reconcile() )
func markScheduleGroupAsNotScheduled(
	ctx context.Context, c client.Client, group *policyv1alpha1.ScheduleGroup, markUnscheduledKey string,
) error {
	groupFresh := &policyv1alpha1.ScheduleGroup{}
	err := c.Get(ctx, types.NamespacedName{Name: group.GetName(), Namespace: group.GetNamespace()}, groupFresh)
	if err != nil {
		klog.Errorf("cannot get schedule group %s: %s", group.GetName(), err)
		return err
	}
	// keep .ObjectRefs unchanged
	SetScheduleGroupFieldsForReschedule(groupFresh, markUnscheduledKey)
	if err := c.Update(ctx, groupFresh); err != nil {
		return err
	}
	klog.Infof("marking schedule group %s for reschedule with key %s set true", groupFresh.GetName(), markUnscheduledKey)
	return nil
}

func getSpecifiedPodEventsSorted(
	ctx context.Context, c client.Client, pod *v1.Pod, eventName string,
) (*v1.EventList, error) {
	namespace := pod.Namespace
	podName := pod.Name
	podUid := string(pod.UID)

	eventList := &v1.EventList{}
	fieldSelector, err := fields.ParseSelector("involvedObject.name=" + podName + ",involvedObject.uid=" +
		podUid + ",involvedObject.kind=Pod,reason=" + eventName)
	if err != nil {
		return eventList, err
	}
	err = c.List(ctx, eventList, &client.ListOptions{
		FieldSelector: fieldSelector,
		Namespace:     namespace,
	})
	if err != nil {
		return eventList, err
	}

	// Sort events by LastTimestamp
	sort.SliceStable(eventList.Items, func(i, j int) bool {
		return eventList.Items[i].LastTimestamp.Before(&eventList.Items[j].LastTimestamp)
	})
	return eventList, nil
}

func podRescheduleTriggerNoScaleUnstr(
	ctx context.Context, c client.Client, unstr *unstructured.Unstructured,
) (bool, string) {
	uc := unstr.UnstructuredContent()
	pod := &v1.Pod{}
	_ = runtime.DefaultUnstructuredConverter.FromUnstructured(uc, pod)
	return podRescheduleTriggerNoScale(ctx, c, pod)
}

func podRescheduleTriggerNoScale(
	ctx context.Context, c client.Client, pod *v1.Pod,
) (bool, string) {
	nodeAddEvents, err := getSpecifiedPodEventsSorted(ctx, c, pod, LunaNodeAddRqstEventName)
	if err != nil {
		return false, ""
	}
	nodeNoAddEvents, err := getSpecifiedPodEventsSorted(ctx, c, pod, LunaNoNodeAddRqstEventName)
	if err != nil {
		return false, ""
	}
	if len(nodeNoAddEvents.Items) > 0 {
		latestNoAddEvent := nodeNoAddEvents.Items[len(nodeNoAddEvents.Items)-1]
		if len(nodeAddEvents.Items) == 0 ||
			nodeAddEvents.Items[len(nodeAddEvents.Items)-1].LastTimestamp.Before(&latestNoAddEvent.LastTimestamp) {
			return true, fmt.Sprintf("no node added for pod %s/%s", pod.GetNamespace(), pod.GetName())
		}
	}
	return false, ""
}

func podRescheduleTriggerPending(unstr *unstructured.Unstructured) (bool, string) {
	// trigger on
	// "status": {
	//        "conditions": [
	//            {
	//                "lastProbeTime": null,
	//                "lastTransitionTime": "2022-09-09T12:04:44Z",
	//                "message": "0/1 nodes are available: 1 node(s) were unschedulable.",
	//                "reason": "Unschedulable",
	//                "status": "False",
	//                "type": "PodScheduled"
	//            }
	//        ],
	//        "phase": "Pending",
	//        "qosClass": "Burstable"
	conditions, _, _ := unstructured.NestedSlice(unstr.Object, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if cond["type"] == "PodScheduled" && cond["status"] == "False" && cond["reason"] == "Unschedulable" {
			return true, fmt.Sprintf("pod %s/%s is Unschedulable", unstr.GetNamespace(), unstr.GetName())
		}
	}
	return false, ""
}

func deploymentRescheduleTrigger(unstr *unstructured.Unstructured) (bool, string, *metav1.LabelSelector) {
	// Extract only status.conditions and spec.selector from unstructured data to avoid allocating unused nested structs.
	conditions, _, _ := unstructured.NestedSlice(unstr.Object, "status", "conditions")
	for _, cond := range conditions {
		condMap, ok := cond.(map[string]interface{})
		if !ok {
			continue
		}
		if condMap["type"] == string(appsv1.DeploymentAvailable) &&
			condMap["status"] == string(v1.ConditionFalse) &&
			condMap["reason"] == "MinimumReplicasUnavailable" {
			selector := selectorFromUnstructured(unstr)
			return true, fmt.Sprintf("deployment %s/%s does not have minimum replicas available", unstr.GetNamespace(), unstr.GetName()), selector
		}
	}
	return false, "", nil
}

func statefulSetRescheduleTrigger(unstr *unstructured.Unstructured) (bool, string, *metav1.LabelSelector) {
	replicas, _, _ := unstructured.NestedInt64(unstr.Object, "status", "replicas")
	available, _, _ := unstructured.NestedInt64(unstr.Object, "status", "availableReplicas")
	ready, _, _ := unstructured.NestedInt64(unstr.Object, "status", "readyReplicas")
	current, _, _ := unstructured.NestedInt64(unstr.Object, "status", "currentReplicas")
	updated, _, _ := unstructured.NestedInt64(unstr.Object, "status", "updatedReplicas")

	if replicas > 0 && replicas == available && available == ready && ready == current && current == updated {
		return false, "", nil
	}

	return true, fmt.Sprintf("statefulSet %s/%s requested replicas are not available+ready+current+updated+non-zero",
		unstr.GetNamespace(), unstr.GetName()), selectorFromUnstructured(unstr)
}

// jobRescheduleTrigger reports whether a Job's status indicates it may need
// rescheduling to a different cluster. A terminal Job (Complete or Failed) has
// either succeeded or exhausted its retries, so it is not a capacity problem
// and is not rescheduled. A non-terminal Job is reported as triggered; the
// caller is responsible for confirming there are unschedulable pods before
// rescheduling, mirroring the StatefulSet path.
func jobRescheduleTrigger(unstr *unstructured.Unstructured) (bool, string, *metav1.LabelSelector) {
	if jobIsTerminal(unstr) {
		return false, "", nil
	}
	return true, fmt.Sprintf(
		"job %s/%s is not complete",
		unstr.GetNamespace(),
		unstr.GetName(),
	), selectorFromUnstructured(unstr)
}

func selectorFromUnstructured(u *unstructured.Unstructured) *metav1.LabelSelector {
	matchLabels, _, _ := unstructured.NestedStringMap(u.Object, "spec", "selector", "matchLabels")
	matchExpressionsRaw, _, _ := unstructured.NestedSlice(u.Object, "spec", "selector", "matchExpressions")
	matchExpressions := make([]metav1.LabelSelectorRequirement, 0, len(matchExpressionsRaw))
	for _, expr := range matchExpressionsRaw {
		exprMap, ok := expr.(map[string]interface{})
		if !ok {
			continue
		}
		key, _ := exprMap["key"].(string)
		operator, _ := exprMap["operator"].(string)
		valuesRaw, _ := exprMap["values"].([]interface{})
		var values []string
		for _, v := range valuesRaw {
			if s, ok := v.(string); ok {
				values = append(values, s)
			}
		}
		matchExpressions = append(matchExpressions, metav1.LabelSelectorRequirement{
			Key:      key,
			Operator: metav1.LabelSelectorOperator(operator),
			Values:   values,
		})
	}
	return &metav1.LabelSelector{
		MatchLabels:      matchLabels,
		MatchExpressions: matchExpressions,
	}
}

func isNIMServiceReady(u *unstructured.Unstructured) bool {
	state, _, _ := unstructured.NestedString(u.Object, "status", "state")
	return state == nimv1alpha1.NIMServiceStatusReady
}

func getDesiredAndAvailableRayWorkers(u *unstructured.Unstructured) (desiredWorkers, availableWorkers int32) {
	switch u.GroupVersionKind().Kind {
	case RayClusterKind:
		d, _, _ := unstructured.NestedInt64(u.Object, "status", "desiredWorkerReplicas")
		a, _, _ := unstructured.NestedInt64(u.Object, "status", "availableWorkerReplicas")
		desiredWorkers, availableWorkers = int32(d), int32(a)
		klog.V(3).Infof("rayCluster desired=%d available=%d", desiredWorkers, availableWorkers)
	case RayJobKind:
		d, _, _ := unstructured.NestedInt64(u.Object, "status", "rayClusterStatus", "desiredWorkerReplicas")
		a, _, _ := unstructured.NestedInt64(u.Object, "status", "rayClusterStatus", "availableWorkerReplicas")
		desiredWorkers, availableWorkers = int32(d), int32(a)
		klog.V(3).Infof("rayJob desired=%d available=%d", desiredWorkers, availableWorkers)
	case RayServiceKind:
		pendingName, _, _ := unstructured.NestedString(u.Object, "status", "pendingServiceStatus", "rayClusterName")
		prefix := "activeServiceStatus"
		if pendingName != "" {
			prefix = "pendingServiceStatus"
		}
		d, _, _ := unstructured.NestedInt64(u.Object, "status", prefix, "rayClusterStatus", "desiredWorkerReplicas")
		a, _, _ := unstructured.NestedInt64(u.Object, "status", prefix, "rayClusterStatus", "availableWorkerReplicas")
		desiredWorkers, availableWorkers = int32(d), int32(a)
		klog.V(3).Infof("rayService prefix=%s desired=%d available=%d", prefix, desiredWorkers, availableWorkers)
	}
	return desiredWorkers, availableWorkers
}

func rayObjectRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("ray object %s/%s being checked for group reschedule trigger", u.GetNamespace(), u.GetName())
	if IsRayMultiClusterSpreadObject(u) {
		klog.V(2).Infof("ray object %s/%s has multi-cluster spread scheduling; reschedule triggering skipped",
			u.GetNamespace(), u.GetName())
		return false, ""
	}
	desiredWorkers, availableWorkers := getDesiredAndAvailableRayWorkers(u)
	if availableWorkers < desiredWorkers {
		return true, fmt.Sprintf("%s %s/%s does not have desired worker replicas available",
			u.GetKind(), u.GetNamespace(), u.GetName())
	}
	return false, ""
}

func nimServiceRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("NIMService %s/%s being checked for group reschedule trigger", u.GetNamespace(), u.GetName())
	if isMultiClusterSpreadObject(u) {
		return false, ""
	}
	if !isNIMServiceReady(u) {
		return true, fmt.Sprintf("%s %s/%s is not ready", u.GetKind(), u.GetNamespace(), u.GetName())
	}
	return false, ""
}

// isMultiClusterSpreadObject reports (and logs) whether u is spread across multiple clusters, in which
// case group-reschedule triggering (which assumes single-cluster placement) should be skipped for it.
func isMultiClusterSpreadObject(u *unstructured.Unstructured) bool {
	if IsMultiClusterSpreadAnnotation(u.GetAnnotations()[SpreadAcrossAnnotation]) {
		klog.V(2).Infof("%s %s/%s has multi-cluster spread scheduling; reschedule triggering skipped",
			u.GetKind(), u.GetNamespace(), u.GetName())
		return true
	}
	return false
}

// hasCondition reports whether u's status.conditions contains an entry with the given type and status.
// If reason is non-empty, the condition's reason must also match.
func hasCondition(u *unstructured.Unstructured, condType, status, reason string) bool {
	conditions, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, cond := range conditions {
		condMap, ok := cond.(map[string]interface{})
		if !ok {
			continue
		}
		if condMap["type"] != condType || condMap["status"] != status {
			continue
		}
		if reason != "" && condMap["reason"] != reason {
			continue
		}
		return true
	}
	return false
}

func inferenceServiceRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("%s %s/%s being checked for group reschedule trigger", u.GetKind(), u.GetNamespace(), u.GetName())
	if isMultiClusterSpreadObject(u) {
		return false, ""
	}
	if hasCondition(u, "Ready", string(v1.ConditionFalse), "") {
		return true, fmt.Sprintf("%s %s/%s is not ready", u.GetKind(), u.GetNamespace(), u.GetName())
	}
	return false, ""
}

func jobsetRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("%s %s/%s being checked for group reschedule trigger", u.GetKind(), u.GetNamespace(), u.GetName())
	if isMultiClusterSpreadObject(u) {
		return false, ""
	}
	terminalState, _, _ := unstructured.NestedString(u.Object, "status", "terminalState")
	if len(terminalState) == 0 {
		replicatedJobsStatus, _, _ := unstructured.NestedSlice(u.Object, "status", "replicatedJobsStatus")
		for _, repJobStatus := range replicatedJobsStatus {
			jobStatMap, ok := repJobStatus.(map[string]interface{})
			if !ok {
				continue
			}
			ready, readyFound, _ := unstructured.NestedInt64(jobStatMap, "ready")
			active, activeFound, _ := unstructured.NestedInt64(jobStatMap, "active")
			if readyFound && activeFound && ready < active { // active includes pending
				return true, fmt.Sprintf("%s %s/%s does not have all active replicas ready",
					u.GetKind(), u.GetNamespace(), u.GetName())
			}
		}
	}
	return false, ""
}

func lwsRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("%s %s/%s being checked for group reschedule trigger", u.GetKind(), u.GetNamespace(), u.GetName())
	if isMultiClusterSpreadObject(u) {
		return false, ""
	}
	readyReplicas, _, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas")
	desiredReplicas, _, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
	if readyReplicas < desiredReplicas {
		return true, fmt.Sprintf("%s %s/%s does not have desired replicas available",
			u.GetKind(), u.GetNamespace(), u.GetName())
	}
	return false, ""
}

func dgdRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("%s %s/%s being checked for group reschedule trigger", u.GetKind(), u.GetNamespace(), u.GetName())
	if isMultiClusterSpreadObject(u) {
		return false, ""
	}
	if hasCondition(u, "Ready", string(v1.ConditionFalse), "some_resources_are_not_ready") {
		return true, fmt.Sprintf("%s %s/%s has some_resources_are_not_ready",
			u.GetKind(), u.GetNamespace(), u.GetName())
	}
	return false, ""
}

func pyTorchJobRescheduleTrigger(u *unstructured.Unstructured) (bool, string) {
	klog.V(2).Infof("%s %s/%s being checked for group reschedule trigger", u.GetKind(), u.GetNamespace(), u.GetName())
	if isMultiClusterSpreadObject(u) {
		return false, ""
	}
	completionTime, _, _ := unstructured.NestedString(u.Object, "status", "completionTime")
	if len(completionTime) == 0 {
		// Note: running status can be set, even w/pods pending; return true to proceed to pod-level check
		return true, fmt.Sprintf("%s %s/%s is not completed", u.GetKind(), u.GetNamespace(), u.GetName())
	}
	return false, ""
}

func newGroupForPolicy(policy *policyv1alpha1.SchedulePolicy, ind string) *policyv1alpha1.ScheduleGroup {
	policyRef := policyv1alpha1.NamespacedName{
		Name: policy.GetName(),
	}
	group := &policyv1alpha1.ScheduleGroup{
		LastStatusUpdate: metav1.Now(),
		Scheduled:        false,
		Policy:           policyRef,
	}
	group.SetName(policy.GetName() + "-" + ind)
	group.SetLabels(map[string]string{
		SchedulePolicyLabelKey: policy.GetName(),
	})
	return group
}

func findScheduleGroupOwningAnObject(groupList []policyv1alpha1.ScheduleGroup, obj policyv1alpha1.ObjectRef) *policyv1alpha1.ScheduleGroup {
	for _, group := range groupList {
		if GroupHasObjectRefAlready(&group, obj) {
			return &group
		}
	}
	return nil
}

func findScheduleGroupMatchingObjectGroupLabelValue(groupList []policyv1alpha1.ScheduleGroup, u *unstructured.Unstructured, groupingKey string) (group *policyv1alpha1.ScheduleGroup) {
	groupValue := u.GetLabels()[groupingKey]
	for _, g := range groupList {
		if g.GetLabels()[groupingKey] == groupValue {
			klog.V(3).Infof("%s/%s matches schedule group %s", u.GetNamespace(), u.GetName(), g.GetName())
			group = g.DeepCopy()
			break
		}
	}
	return group
}

func selectGroupsForPolicy(ctx context.Context, c client.Client, policy *policyv1alpha1.SchedulePolicy) ([]policyv1alpha1.ScheduleGroup, error) {
	groupSelector := labels.NewSelector()
	r, err := labels.NewRequirement(SchedulePolicyLabelKey, selection.Equals, []string{policy.GetName()})
	if err != nil {
		return nil, err
	}
	groupSelector = groupSelector.Add(*r)
	groupList := &policyv1alpha1.ScheduleGroupList{}
	err = c.List(ctx, groupList, &client.ListOptions{
		LabelSelector: groupSelector,
	})
	if err != nil {
		return nil, err
	}
	return groupList.Items, nil
}

func deleteObjectRef(
	ctx context.Context, c client.Client, policy *policyv1alpha1.SchedulePolicy, unstr *unstructured.Unstructured,
) error {
	gvk := unstr.GetObjectKind().GroupVersionKind()
	oRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   gvk.Group,
			Version: gvk.Version,
			Kind:    gvk.Kind,
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: unstr.GetNamespace(),
			Name:      unstr.GetName(),
		},
	}
	// Re-check that the policy still exists before cleaning up its groups
	// (on NotFound this fails and the caller logs the error) and fetch a
	// fresh copy for the group lookup below. The Get must not write into the
	// caller's object: callers pass pointers into the shared SchedulePolicy
	// informer cache (see Scheduler.listSchedulePolicies), and client.Get
	// unmarshals into its destination, which would corrupt the cache for
	// every other reader.
	freshPolicy := &policyv1alpha1.SchedulePolicy{}
	err := c.Get(ctx, types.NamespacedName{Namespace: policy.GetNamespace(), Name: policy.GetName()}, freshPolicy)
	if err != nil {
		return err
	}
	// find schedule group
	groupList, err := selectGroupsForPolicy(ctx, c, freshPolicy)
	if err != nil {
		klog.Errorf("cannot list schedule groups: %s", err)
		return err
	}

	var matchedGroup policyv1alpha1.ScheduleGroup
	for _, group := range groupList {
		if GroupHasObjectRefAlready(&group, oRef) {
			matchedGroup = group
			break
		}
	}
	if matchedGroup.GetName() == "" {
		klog.V(3).Infof(
			"matching schedule group for policy %s and object %s not found",
			policy.GetName(), unstr.GetName(),
		)
		return nil
	}

	var newObjRefs []policyv1alpha1.ObjectRef

	for _, objRef := range matchedGroup.ObjectRefs {
		if !ObjRefsEqualExcludeVersion(objRef, oRef) {
			newObjRefs = append(newObjRefs, objRef)
		} else {
			klog.V(4).Infof("deleted oRef %v", oRef)
			matchedGroup.LastStatusUpdate = metav1.NewTime(time.Now())
		}
	}
	matchedGroup.ObjectRefs = newObjRefs

	if len(newObjRefs) == 0 {
		klog.V(4).Infof("group %s object list is now empty", matchedGroup.GetName())
	}

	return c.Update(ctx, &matchedGroup)
}

type GroupNotFoundErr error

func IsGroupNotFoundErr(err error) bool {
	notFoundErr := GroupNotFoundErr(nil)
	return errors.As(err, &notFoundErr)
}

func NotFoundOrAlreadyExists(err error) bool {
	return apierrors.IsNotFound(err) || apierrors.IsAlreadyExists(err)
}

func getClusterIndex(
	preferredCluster string, list []clusterv1alpha1.Cluster,
) int {
	clusterIndex := -1
	for i, cluster := range list {
		if cluster.GetName() == preferredCluster {
			clusterIndex = i
			break
		}
	}
	return clusterIndex
}

// Return cluster list sorted by name, except that the preferredCluster (if any) is first in the list
func sortClusterListWithPreferredClusterFirst(
	preferredCluster string, list []clusterv1alpha1.Cluster,
) []clusterv1alpha1.Cluster {
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].GetName() < list[j].GetName()
	})
	if preferredCluster == EmptyClusterName {
		return list
	}
	preferredClusterIndex := getClusterIndex(preferredCluster, list)
	if preferredClusterIndex < 0 {
		return list
	}

	sortedList := make([]clusterv1alpha1.Cluster, len(list))
	sortedList[0] = list[preferredClusterIndex]
	sortedIndex := 1
	for _, cluster := range list {
		if cluster.GetName() == preferredCluster {
			continue
		}
		sortedList[sortedIndex] = cluster
		sortedIndex++
	}
	return sortedList
}

func getClustersSorted(
	policy *policyv1alpha1.SchedulePolicy,
	clusters *clusterv1alpha1.ClusterList,
	currentClusterName, placeFailResched string,
) ([]clusterv1alpha1.Cluster, bool) {
	var clustersSorted []clusterv1alpha1.Cluster
	currentClusterPlaceFail := len(currentClusterName) > 0 && len(placeFailResched) > 0
	failedPlacementSort := false

	if !policyv1alpha1.IsEmptyLabelSelector(policy.Spec.OrderedClusterSelector) {

		// handling fill-and-spill policies
		klog.V(4).Infof("Fill and spill policy, %s, hence potential target cluster order captures priority, "+
			"so will not be sorted", policy.GetName())
		clustersSorted = clusters.Items

	} else {

		// handling non fill-and-spill policies i.e. policies with and without ClusterSelector
		klog.V(4).Infof("Not a Fill and spill policy, %s, so potential target clusters sorted alphabetically by name, "+
			"with current target cluster (%s) placed first unless placeFailResched (%s) set, to avoid migration (if possible)",
			policy.GetName(), currentClusterName, placeFailResched)
		firstClusterName := currentClusterName
		if currentClusterPlaceFail {
			firstClusterName = ""
		}
		clustersSorted = sortClusterListWithPreferredClusterFirst(firstClusterName, clusters.Items)

		// When there are multiple potential target clusters for a workload during a reschedule,
		// we prioritize its current target cluster (unless placeFailResched set) so that the cost of
		// migration can be avoided (cost in terms of possible minor disruption of the service for the workload)
	}

	// Revise clustersSorted order if current placement is failing; move current cluster to end of sorted list by rotating right.
	if currentClusterPlaceFail && len(clustersSorted) > 1 && slices.Contains(clusters.ClusterNames(), currentClusterName) {
		failedPlacementSort = true
		currClusterIndex := getClusterIndex(currentClusterName, clustersSorted)
		rotateDistance := len(clustersSorted) - 1 - currClusterIndex
		if rotateDistance > 0 {
			tempClustersSorted := make([]clusterv1alpha1.Cluster, len(clustersSorted))
			copy(tempClustersSorted[:rotateDistance], clustersSorted[len(clustersSorted)-rotateDistance:])
			copy(tempClustersSorted[rotateDistance:], clustersSorted[:len(clustersSorted)-rotateDistance])
			copy(clustersSorted, tempClustersSorted)
		}
	}

	return clustersSorted, failedPlacementSort
}

func getSingleClusterCandidates(
	clustersSorted []clusterv1alpha1.Cluster,
	currentCluster *clusterv1alpha1.Cluster,
	stayOnCurrentCluster, failedPlacementSort bool,
) []clusterv1alpha1.Cluster {
	singleClusterCandidates := clustersSorted
	if stayOnCurrentCluster {
		klog.V(3).Infof(
			"avoid-capacity-relocate set: restrict check single cluster fit candidates to current cluster %s",
			currentCluster.GetName())
		singleClusterCandidates = []clusterv1alpha1.Cluster{*currentCluster}
	} else if failedPlacementSort {
		klog.V(3).Infof(
			"failedPlacementSort: restrict check single cluster fit candidates to list through 1st autoscaled cluster")
		firstAutoscaledIndex := -1
		for ind, cluster := range singleClusterCandidates {
			if IsClusterAutoscaledAndAccessible(cluster) {
				firstAutoscaledIndex = ind
				break
			}
		}
		if firstAutoscaledIndex >= 0 {
			singleClusterCandidates = singleClusterCandidates[:firstAutoscaledIndex+1]
		}
	}
	return singleClusterCandidates
}
