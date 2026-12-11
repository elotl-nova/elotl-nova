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
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
)

type ScheduleReconciler struct {
	Context context.Context

	// Client to Nova Control Plane API server
	client.Client

	// DynamicClient re-fetches full objects from the API server for schedule manifests,
	// since the informer cache holds slim projected copies.
	DynamicClient dynamic.Interface

	// EventRecorder records scheduling decisions
	// Events get deleted periodically, default interval for deletion is 5 mins
	// (and can be configured via the API server)
	// TODO #novav1 - Scheduling decisions must be persisted in etcd
	// and is done by moving this to Schedule.Status field on Schedule CR
	EventRecorder events.EventRecorder

	// ClusterCreationEnabled indicates that JIT feature is turned on
	ClusterCreationEnabled bool

	// MaxCreatedClusters, used by the JIT feature
	// is the maximum number of clusters that can be created
	// by Nova's JIT feature. This max limit does not include clusters
	// that were manually connected to Nova by a user
	MaxCreatedClusters int32

	ClusterLister clusterlisterv1alpha1.ClusterLister
}

// ScheduleGroupRetry defines durations for retry during conflicts
// These numerical values were chosen by experiments.
// Note: This is a stop-gap mechanism (anti-pattern) in v0 that we should update
// TODO #novav1 Instead of retries, events must be requeued with an error
// Nova v1 follows the requeue approach
var ScheduleGroupRetry = wait.Backoff{
	Steps:    12,                    // number of iterations for retrying
	Duration: 15 * time.Millisecond, // duration after which retry is invoked
	Factor:   1.0,                   // factor by which duration is multiplied in each iteration
	Jitter:   0.1,                   // jitter introduced into the sleep duration in each iteration
}

func matchGVK(
	m *policyv1alpha1.GroupVersionKind,
	gvk *schema.GroupVersionKind,
) bool {
	var ok = true
	if m.Group != "" {
		var group = gvk.Group
		// empty group => core
		if group == "" {
			group = "core"
		}
		ok = group == m.Group
	}

	if m.Version != "" {
		ok = ok && gvk.Version == m.Version
	}

	if m.Kind != "" {
		ok = ok && gvk.Kind == m.Kind
	}
	return ok
}

func GetPolicy(
	u *unstructured.Unstructured,
	policies []*policyv1alpha1.SchedulePolicy,
) *policyv1alpha1.SchedulePolicy {
	var (
		namespace        = u.GetNamespace()
		labelsSet        = labels.Set(u.GetLabels())
		gvk              = u.GroupVersionKind()
		objectIdentifier = fmt.Sprintf("%s %s/%s", gvk, namespace, u.GetName())
	)
	klog.V(4).Infof(
		"%d schedule policies considered for %s",
		len(policies),
		objectIdentifier,
	)

	// sort policies by name.
	// Note: When multiple schedule policies match an object, the policy that will be used
	// will be the first one in lexicographic ordering.
	sort.SliceStable(
		policies,
		func(x, y int) bool {
			return policies[x].GetName() < policies[y].GetName()
		},
	)
	for _, policy := range policies {
		// ResourceSelector is being used instead of Namespace or Label Selector for
		// policy matching here because the callers of this function already
		// filter on namespace. Check this caller: schedulePolicyMatchesNamespace
		// (called by listSchedulePolicies)
		var rs = policy.Spec.ResourceSelectors
		match, err := matchWithLabelSelectors(&labelsSet, rs.LabelSelectors)
		if err != nil {
			klog.Errorf(
				"error matching schedule policy %s with %s: %s",
				policy.GetName(), objectIdentifier, err,
			)
			continue
		}
		if match {
			if len(rs.Kinds) > 0 {
				for _, kind := range rs.Kinds {
					if matchGVK(&kind, &gvk) {
						return policy
					}
				}
			} else {
				return policy
			}
		}
	}
	return nil
}

// FindTargetCluster determines the target cluster for a given k8s object
// Target cluster determination uses annotation-based scheduling
// if the k8s object has the predefined elotl-nova annotation
// Otherwise, we find matching Schedule policies and use the policy
// to determine a target cluster
// If no target cluster can be determined for a k8s object, it returns
// an empty string
func (s *ScheduleReconciler) FindTargetCluster(
	u *unstructured.Unstructured,
	policies []*policyv1alpha1.SchedulePolicy,
	skipGroupPolicyUpdate bool,
) (string, *policyv1alpha1.SchedulePolicy) {

	klog.V(4).Infof("Determining Target Cluster for object: %s", u.GetName())
	namespace := u.GetNamespace()
	objectIdentifier := fmt.Sprintf("%s %s/%s", u.GroupVersionKind(), namespace, u.GetName())

	// Check if annotation-based scheduling applies
	if cluster, found := u.GetAnnotations()[ClusterAnnotationKey]; found {
		klog.V(4).Infof(
			"%s has annotation %s. target cluster is %s",
			objectIdentifier, ClusterAnnotationKey, cluster)
		return cluster, nil
	}

	klog.V(4).Infof("%d schedule policies listed", len(policies))
	policy := GetPolicy(u, policies)
	if policy != nil {
		forceGroupBy := policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey}
		if (policy.Spec.GroupBy != nil) && (*policy.Spec.GroupBy == forceGroupBy) {
			if _, found := u.GetLabels()[ForceGroupByKey]; !found {
				klog.V(4).Infof("adding ForceGroupByKey to object %s", objectIdentifier)
				var err error
				u, err = s.addForceGroupByLabel(s.Context, u)
				if err != nil {
					klog.Errorf("failed adding ForceGroupByKey to object %s, err: %s",
						objectIdentifier, err)
				}
			}
		}
		targetCluster := s.findTargetClusterFromMatchedPolicy(u, policy, skipGroupPolicyUpdate)
		return targetCluster, policy
	}

	klog.V(4).Infof("no schedule policy matches %s", objectIdentifier)
	return EmptyClusterName, nil
}

// addForceGroupByLabel ensures the workload carries the ForceGroupByKey label,
// which gives each managed workload its own schedule group. It persists the
// label when missing and returns a DeepCopy of u carrying the label, so the
// caller's grouping step can use it.
//
// It always works on a DeepCopy (input may alias the projected informer cache),
// so the shared cache object is never mutated. The label is written with a minimal
// merge patch whose "from" base is a copy of the same (possibly cache-stripped)
// object, so the diff is provably just the label and spec, status, and other
// labels are left untouched.
func (s *ScheduleReconciler) addForceGroupByLabel(
	ctx context.Context, u *unstructured.Unstructured,
) (*unstructured.Unstructured, error) {
	u = u.DeepCopy()
	uniqueGroupByVal := fmt.Sprintf("%s-%s-%s",
		u.GetKind(), u.GetNamespace(), u.GetName())
	addLabel(u, ForceGroupByKey, uniqueGroupByVal)

	fullObj := newEmptyUnstructured(u.GroupVersionKind())
	nsName := types.NamespacedName{
		Namespace: u.GetNamespace(),
		Name:      u.GetName(),
	}
	if err := s.Get(ctx, nsName, fullObj); err != nil {
		return u, err
	}
	obj := fullObj.DeepCopy()
	addLabel(obj, ForceGroupByKey, uniqueGroupByVal)
	return u, s.Patch(ctx, obj, client.MergeFrom(fullObj))
}

// findTargetClusterFromMatchedPolicy determines the target cluster on which the given
// k8s object should be placed.  For group policy scheduling,
//
//	Calls getTargetClusterIfNoGroupUpdateIsNeeded():
//	------> checks for JIT enablement and calls listPossibleClusters, returns first cluster in list
//	------> checks for target cluster label in object's labels
//
// (Pawel) Because for the workloads which are part of the group, we assign target cluster based on the
// sum of the resource requests for the entire group (I believe it happens in schedule group controller
//
//	Calls createOrUpdateScheduleGroup()
//	--> checks for JIT enablement and calls listPossibleClusters
//	------> if obj belongs to existing ScheduleGroup; then place in the same target cluster
//	------> if obj does not belong to existing ScheduleGroup; then place in first cluster of list
func (s *ScheduleReconciler) findTargetClusterFromMatchedPolicy(
	u *unstructured.Unstructured,
	policy *policyv1alpha1.SchedulePolicy,
	skipGroupPolicyUpdate bool,
) string {
	objectIdentifier := fmt.Sprintf("%s %s/%s", u.GroupVersionKind(), u.GetNamespace(), u.GetName())
	if policy.GroupingEnabled() {
		// Handles a) Group of k8s resources to be scheduled
		//         b) clusterSelector may/may not be specified in policy, and
		// Note: capacity *IS* considered here during placement
		//
		// skipGroupPolicyUpdate is set to true when called from the Scheduler's OnUpdate and
		// OnDelete top-level methods
		// (Paweł): This flag is used when we only need to "check" in which cluster the workload runs.
		if skipGroupPolicyUpdate {
			return s.getTargetClusterIfNoGroupUpdateIsNeeded(u, policy)
		}

		var foundCluster string

		err := retry.OnError(retry.DefaultBackoff, IsGroupNotFoundErr, func() error {
			// this is to handle race condition when the policy's first ScheduleGroup is not yet created
			// by SchedulePolicy controller.  ScheduleGroup is created in the s.getOrCreateScheduleGroup()
			// function. In v0 schedule group controller watches for existing schedule groups
			// and as far as I remember we wanted to create ScheduleGroup only if
			// there is at least one workload that will be part of this group,
			// that's why the group is created here.
			c, err := s.createOrUpdateScheduleGroup(*policy, u)
			if err == nil {
				foundCluster = c
			}
			return err
		})
		if err != nil {
			klog.Errorf("cannot get schedule group even after retries %v", err)
		}
		return foundCluster
	}
	klog.Errorf("Deprecated path: %s has policy %s that is a non-group policy", objectIdentifier, policy.GetName())
	return EmptyClusterName
}

// getTargetClusterIfNoGroupUpdateIsNeeded
//  1. If no clusters match the cluster selector, then an empty cluster name is returned
//  2. Returns the targetCluster from the object's target cluster label if it exists
//  3. ListsPossibleClusters() which parses clusterSelector of a given policy and chooses the first one
func (s *ScheduleReconciler) getTargetClusterIfNoGroupUpdateIsNeeded(
	u *unstructured.Unstructured, policy *policyv1alpha1.SchedulePolicy,
) string {

	canCreateCluster := s.ClusterCreationEnabled && GetNumCreatedClusters(s.ClusterLister) < s.MaxCreatedClusters
	clusters, err := listPossibleClusters(s.Context, s.Client, policy, canCreateCluster, s.ClusterLister)
	if err != nil {
		klog.Errorf("cannot list clusters: %s", err)
		return EmptyClusterName
	}

	if len(clusters) == 0 {
		return EmptyClusterName
	}
	targetCluster, found := getTargetClusterLabel(u)
	if found {
		return targetCluster
	}

	// From list of possible clusters, choose the first one
	targetCluster = clusters[0].GetName()

	klog.V(4).Infof("update of schedulepolicy %s skipped", policy.GetName())
	return targetCluster

}

func getGroupTargetClusterName(
	u *unstructured.Unstructured,
	uRef policyv1alpha1.ObjectRef,
	group *policyv1alpha1.ScheduleGroup,
	clusters []*v1alpha1.Cluster,
) *string {
	targetCluster, found := group.GetLabels()[TargetClusterLabelKey]
	if found {
		if targetCluster == SpreadOntoMultiple {
			if _, foundSpreadAnnotation := getSpreadAcrossAnnotation(u); !foundSpreadAnnotation {
				klog.V(3).Infof("%v in SpreadOntoMultiple group %s w/o spreadAnnotation update",
					uRef, group.GetName())
				return nil
			}
		}
	} else {
		if len(clusters) == 1 {
			targetCluster = clusters[0].GetName()
		} else {
			klog.V(3).Infof("%v in existing unsched group %s w/multiple candidate clusters",
				uRef, group.GetName())
			targetCluster = EmptyClusterName
		}
	}
	return &targetCluster
}

// createOrUpdateScheduleGroup
func (s *ScheduleReconciler) createOrUpdateScheduleGroup(
	policy policyv1alpha1.SchedulePolicy,
	u *unstructured.Unstructured,
) (string, error) {
	// This function returns an error only if schedule group was not found.
	// This is the only valid reason to retry.
	gvk := u.GetObjectKind().GroupVersionKind()
	canCreateCluster := s.ClusterCreationEnabled && GetNumCreatedClusters(s.ClusterLister) < s.MaxCreatedClusters
	clusters, err := listPossibleClusters(s.Context, s.Client, &policy, canCreateCluster, s.ClusterLister)
	if err != nil {
		klog.Errorf("cannot list clusters: %s", err)
		return EmptyClusterName, nil
	}

	// There are three cases here:
	// 1. Object is already assigned to schedule group. In this case, we need to trigger rescheduling of this group,
	// unless there is no more scheduling work to do for the object wrt the group.
	// 2. Object is not assigned to any group. In this case, we will list all schedule group for this policy, and see
	// if there is existing schedule group which has the value of grouping label
	// (defined in schedulepolicy.spec.groupBy.LabelKey)
	// as the object. If there is such group, we will add object to this group.
	// 3. If there is no group which group.Labels[groupingLabelKey] == object.Labels[groupingLabelKey], then we are going
	// to create a new ScheduleGroup and assign object to it.

	groupList, err := selectGroupsForPolicy(s.Context, s.Client, &policy)
	if err != nil {
		klog.Errorf("cannot list schedule groups: %s", err)
		return EmptyClusterName, nil
	}

	uRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   gvk.Group,
			Version: gvk.Version,
			Kind:    gvk.Kind,
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: u.GetNamespace(),
			Name:      u.GetName(),
		},
	}

	group := findScheduleGroupOwningAnObject(groupList, uRef)
	if group != nil {
		klog.V(3).Infof("%v already in group %s .status.ObjectRefs", uRef, group.GetName())
		targetClusterNamePtr := getGroupTargetClusterName(u, uRef, group, clusters)
		if targetClusterNamePtr != nil {
			return *targetClusterNamePtr, nil
		}
		klog.V(3).Infof("triggering resched of group %s since %v not yet scheduled", group.GetName(), uRef)
	}

	// Get grouping label key
	groupingKey := policy.GetGroupByLabelKey()
	groupValue := u.GetLabels()[groupingKey]
	if groupValue == "" {
		klog.Errorf(
			"schedule policy %s groups objects based on %s value. "+
				"Object %s/%s does not have %s label, please add it",
			policy.GetName(), groupingKey, u.GetNamespace(), u.GetName(), groupingKey,
		)
		return EmptyClusterName, GroupNotFoundErr(fmt.Errorf("no schedule group found for %s", uRef.NamespacedName))
	}
	var groupCreated bool
	if group == nil {
		group = findScheduleGroupMatchingObjectGroupLabelValue(groupList, u, groupingKey)
		if group == nil {
			// let's check again and
			// if it does not exist, we should create a new one
			if err := retry.OnError(ScheduleGroupRetry, NotFoundOrAlreadyExists, func() error {
				gotGroup, created, getErr := s.getOrCreateScheduleGroup(&policy, groupingKey, groupValue, uRef)
				if getErr == nil {
					group = gotGroup
					groupCreated = created
				}
				return getErr
			}); err != nil {
				klog.Errorf("cannot get a schedulegroup: %s", err)
				// this should never happen, because `getOrCreateScheduleGroup` creates a new ScheduleGroup if there is no
				// matching one.
				return EmptyClusterName, GroupNotFoundErr(fmt.Errorf("no schedule group found for %s", uRef.NamespacedName))
			}
		}
	}

	klog.V(3).Infof("found schedule group %s adding %s to .ObjectRefs", group.GetName(), uRef.NamespacedName)
	if err := retry.RetryOnConflict(ScheduleGroupRetry, func() error {
		return s.addObjectRefToScheduleGroup(group, uRef)
	}); err != nil {
		klog.Errorf("failed to add %s to schedule group %s: %s", uRef.NamespacedName, group.GetName(), err)
	}
	s.emitGroupAssignmentEvent(u, group, groupCreated, groupingKey, groupValue)
	return EmptyClusterName, nil
}

func (s *ScheduleReconciler) emitGroupAssignmentEvent(
	u *unstructured.Unstructured,
	group *policyv1alpha1.ScheduleGroup,
	groupCreated bool,
	groupKey,
	groupValue string,
) {
	if group == nil {
		return
	}
	if groupCreated {
		msg := fmt.Sprintf("added to newly created ScheduleGroup %s "+
			"containing objects with groupBy.labelKey %s=%s",
			group.GetName(), groupKey, groupValue)
		s.EventRecorder.Eventf(
			u,
			nil,
			corev1.EventTypeNormal,
			EventReasonAddedToGroup,
			"schedule",
			msg,
		)
	} else {
		msg := fmt.Sprintf("added to ScheduleGroup %s "+
			"which contains objects with groupBy.labelKey %s=%s", group.GetName(), groupKey, groupValue)
		s.EventRecorder.Eventf(
			u,
			nil,
			corev1.EventTypeNormal,
			EventReasonAddedToGroup,
			"schedule",
			msg,
		)
	}
}

func (s *ScheduleReconciler) getOrCreateScheduleGroup(
	policy *policyv1alpha1.SchedulePolicy,
	groupingKey, groupValue string,
	uRef policyv1alpha1.ObjectRef,
) (*policyv1alpha1.ScheduleGroup, bool, error) {
	groupSuffix := kubernetes.ComputeShortHashFromString(groupValue)
	newGroup := newGroupForPolicy(policy, groupSuffix)
	existingScheduleGroup := &policyv1alpha1.ScheduleGroup{}
	created := false
	err := s.Get(s.Context, types.NamespacedName{Name: newGroup.GetName()}, existingScheduleGroup)
	if apierrors.IsNotFound(err) {
		// create a new group
		newLabels := newGroup.GetLabels()
		newLabels[groupingKey] = groupValue
		newGroup.SetLabels(newLabels)
		newGroup.Scheduled = false
		newGroup.ObjectRefs = append(newGroup.ObjectRefs, uRef)
		newGroup.LastStatusUpdate = metav1.Now()
		if err := s.Create(s.Context, newGroup); err != nil {
			return nil, created, err
		}
		created = true
		klog.V(3).Infof("created new schedule group %s", newGroup.GetName())
		return newGroup, created, nil
	}
	if err != nil {
		return nil, created, err
	}
	klog.V(3).Infof("found schedule group %s", existingScheduleGroup.GetName())
	return existingScheduleGroup, created, nil
}

func (s *ScheduleReconciler) addObjectRefToScheduleGroup(
	group *policyv1alpha1.ScheduleGroup,
	ref policyv1alpha1.ObjectRef,
) error {
	groupFresh := &policyv1alpha1.ScheduleGroup{}
	err := s.Get(s.Context, types.NamespacedName{Name: group.GetName()}, groupFresh)
	if err != nil {
		klog.Warningf("cannot get schedule group %s: %s", group.GetName(), err)
		return nil
	}
	// If the group was previously empty but retains a stale TargetClusterLabelKey from
	// a prior placement, clear it so the new objects get a fresh placement decision
	// rather than being biased toward the stale cluster assignment.
	if len(groupFresh.ObjectRefs) == 0 {
		groupLabels := groupFresh.GetLabels()
		if _, hasStaleTarget := groupLabels[TargetClusterLabelKey]; hasStaleTarget {
			klog.V(4).Infof("group %s was empty with stale TargetClusterLabelKey; clearing for fresh placement",
				groupFresh.GetName())
			delete(groupLabels, TargetClusterLabelKey)
			delete(groupLabels, GroupUpdateRescheduleKey)
			delete(groupLabels, PlacementFailRescheduleKey)
			groupFresh.SetLabels(groupLabels)
		}
	}
	if !GroupHasObjectRefAlready(groupFresh, ref) {
		groupFresh.ObjectRefs = append(groupFresh.ObjectRefs, ref)
	}
	SetScheduleGroupFieldsForReschedule(groupFresh, GroupUpdateRescheduleKey)
	if err := s.Update(s.Context, groupFresh); err != nil {
		return err
	}
	klog.V(2).Infof("added %s/%s to the schedule group %s", ref.Namespace, ref.Name, groupFresh.GetName())
	return nil
}

// Reconcile creates/updates/deletes the Schedule ConfigMap for a K8s obj.
func (s *ScheduleReconciler) ReconcileSchedule(
	ctx context.Context,
	unstr *unstructured.Unstructured,
	isDelete bool,
	targetCluster string,
	policy *policyv1alpha1.SchedulePolicy,
	mutators ...func(*unstructured.Unstructured),
) error {
	if targetCluster == EmptyClusterName {
		klog.V(3).Infof("no target cluster assigned yet for (%s): %s/%s", unstr.GetKind(), unstr.GetNamespace(), unstr.GetName())
		return nil
	}
	if err := applyClusterNamespace(ctx, s.Client, targetCluster); err != nil {
		klog.Errorf("Failed to apply namespace for cluster (%s): %v", targetCluster, err)
		return err
	}

	if err := s.applySchedule(ctx, targetCluster, unstr, policy, isDelete, mutators...); err != nil {
		klog.Errorf("Failed to apply schedule: %v", err)
		return err
	}

	return nil
}

// OriginalClusterNameAnnotation is the key for an annotation that stores the workload cluster's name
// (matching Cluster.metadata.name) and is added to the namespace where schedule ConfigMaps
// for each workload cluster is created.
//
// The clusterNamespace for a workload cluster in the Nova hosting cluster
// is named using elotl-<hash-of-clustername>. Since the name uses a hash, it cannot be
// mapped back to the workload cluster by a Nova user.
// So this key is used in an annotation that is added to the cluster namespace for Nova
// users to map it to its corresponding workload cluster
const OriginalClusterNameAnnotation = "nova.elotl.co/cluster.original-name"

// applyClusterNamespace makes sure the namespace exists for the workload cluster
// in the Nova control plane. If it doesn't already exists, it creates it.
func applyClusterNamespace(ctx context.Context, c client.Client, clusterName string) error {
	namespace := clusterNamespace(clusterName)
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		if apierrors.IsConflict(err) {
			// retry if it's a conflict
			return true
		}
		if apierrors.IsAlreadyExists(err) {
			// don't retry if already exists
			return false
		}
		return err != nil // retry if error is not nil
	}, func() error {
		clusterNamespaceObj := &corev1.Namespace{}

		err := c.Get(ctx, types.NamespacedName{Name: namespace}, clusterNamespaceObj)
		if err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			// create only when not exist
			clusterNamespaceObj := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: namespace,
					Annotations: map[string]string{
						OriginalClusterNameAnnotation: clusterName,
					},
				},
			}
			klog.V(2).Infof("creating namespace %s for cluster %s", namespace, clusterName)
			return c.Create(ctx, clusterNamespaceObj)
		}
		return nil
	})
}

func deleteSchedule(
	ctx context.Context,
	cpClient client.Client,
	targetCluster string,
	kind, namespace, name string,
) error {
	scheduleName := types.NamespacedName{
		Namespace: clusterNamespace(targetCluster),
		Name:      scheduleName(kind, namespace, name),
	}
	schedule := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "ConfigMap",
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: scheduleName.Namespace,
			Name:      scheduleName.Name,
		},
	}
	if err := cpClient.Get(ctx, scheduleName, schedule); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		klog.V(2).Infof("schedule for (%s): %s/%s from the cluster %s (schedule name: %s) already deleted",
			kind, namespace, name, targetCluster, scheduleName)
		return nil
	}
	klog.V(2).Infof("deleting schedule for (%s): %s/%s from the cluster %s (schedule name: %s)",
		kind, namespace, name, targetCluster, scheduleName)
	return cpClient.Delete(ctx, schedule)
}

// applySchedule creates/updates/deletes the schedule object
func (s *ScheduleReconciler) applySchedule(
	ctx context.Context,
	targetCluster string,
	unstr *unstructured.Unstructured,
	policy *policyv1alpha1.SchedulePolicy,
	isDelete bool,
	mutators ...func(*unstructured.Unstructured),
) error {
	scheduleName := types.NamespacedName{
		Namespace: clusterNamespace(targetCluster),
		Name:      scheduleName(unstr.GetKind(), unstr.GetNamespace(), unstr.GetName()),
	}

	schedule := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "ConfigMap",
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: scheduleName.Namespace,
			Name:      scheduleName.Name,
		},
	}

	if err := s.Get(ctx, scheduleName, schedule); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		if isDelete {
			klog.V(2).Infof("schedule for (%s): %s/%s from the cluster %s (schedule name: %s) already deleted",
				unstr.GetKind(), unstr.GetNamespace(), unstr.GetName(), targetCluster, scheduleName)
			return nil
		}
		// create schedule object
		klog.V(2).Infof("creating schedule for (%s): %s/%s in the cluster %s (schedule name: %s)",
			unstr.GetKind(), unstr.GetNamespace(), unstr.GetName(), targetCluster, scheduleName)
		if err := s.Create(ctx, schedule); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return err
			}
		}
	}

	if isDelete {
		if policy != nil && policy.GroupingEnabled() {
			klog.V(2).Infof("clean schedulegroup; group enabled for (%s): %s/%s from the cluster %s (schedule name: %s)",
				unstr.GetKind(), unstr.GetNamespace(), unstr.GetName(), targetCluster, scheduleName)
			if err := retry.RetryOnConflict(ScheduleGroupRetry, func() error {
				return deleteObjectRef(s.Context, s.Client, policy, unstr)
			}); err != nil {
				klog.V(2).Infof("cannot delete objRef %s from schedulepolicy %s: %s", unstr.GetName(), policy.GetName(), err)
			}
		}
		klog.V(2).Infof("deleting schedule for (%s): %s/%s from the cluster %s (schedule name: %s)",
			unstr.GetKind(), unstr.GetNamespace(), unstr.GetName(), targetCluster, scheduleName)
		return s.Delete(ctx, schedule)
	}

	// (Paweł): This is a conflict resolution for Cluster CR.
	// Cluster CRs are getting updates from Nova agent - so we may hit a case when the update in other controller happened
	// between client.Get(ctx, cluster) and client.Update(ctx, cluster) in the WakeStandbyClusterIfActiveUsageWorkload method.
	// In this case API Server will reject the update saying that you need to apply it on top of the latest resource version.
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return WakeStandbyClusterIfActiveUsageWorkload(s.Context, s.Client, targetCluster, unstr.GetKind(), unstr.GetNamespace())
	}); err != nil {
		return fmt.Errorf("wake standby cluster if active usage workload failed with: %v", err)
	}

	return s.upsertSchedule(ctx, targetCluster, unstr, policy, schedule, mutators...)
}

// upsertSchedule writes or updates the schedule ConfigMap for a workload.
func (s *ScheduleReconciler) upsertSchedule(
	ctx context.Context,
	targetCluster string,
	unstr *unstructured.Unstructured,
	policy *policyv1alpha1.SchedulePolicy,
	schedule *corev1.ConfigMap,
	mutators ...func(*unstructured.Unstructured),
) error {
	matchingPolicyName, matchingPolicyID := "", ""
	if policy != nil {
		matchingPolicyName = policy.GetName()
		matchingPolicyID = string(policy.GetUID())
	}

	if len(mutators) == 0 && schedule.Data != nil &&
		schedule.Data["resource-version"] == unstr.GetResourceVersion() &&
		schedule.Data["matching-policy-name"] == matchingPolicyName &&
		schedule.Data["matching-policy-id"] == matchingPolicyID {
		klog.V(2).Infof("Skip object: object (%v, %s/%s): resourceVersion unchanged",
			unstr.GetObjectKind().GroupVersionKind(), unstr.GetNamespace(), unstr.GetName())
		return nil
	}

	fullUnstr, err := s.fetchFullObject(ctx, unstr)
	if err != nil {
		return fmt.Errorf("fetching full object for schedule: %w", err)
	}
	for _, mutate := range mutators {
		mutate(fullUnstr)
	}

	newSchedule, err := newScheduleForWorkload(targetCluster, fullUnstr, policy, schedule)
	if err != nil {
		return err
	}
	if schedule.Data != nil {
		if schedule.Data["manifest-hash"] == newSchedule.Data["manifest-hash"] {
			klog.V(2).Infof("Skip object: object (%v, %s/%s): hash remains the same",
				unstr.GetObjectKind().GroupVersionKind(), unstr.GetNamespace(), unstr.GetName())
			return nil
		}
		klog.V(2).Infof("Updating existing schedule for (%s): %s/%s to the cluster %s",
			unstr.GetKind(), unstr.GetNamespace(), unstr.GetName(), targetCluster)
	} else {
		klog.V(2).Infof("Inserting initial schedule for (%s): %s/%s to the cluster %s",
			unstr.GetKind(), unstr.GetNamespace(), unstr.GetName(), targetCluster)
	}

	controllerutil.AddFinalizer(newSchedule, ScheduleFinalizer)
	if err := s.Update(ctx, newSchedule); err != nil {
		return err
	}
	s.EventRecorder.Eventf(
		unstr,
		nil,
		corev1.EventTypeNormal,
		EventReasonWorkloadScheduled,
		"schedule",
		"workload scheduled to %s cluster", targetCluster,
	)
	return nil
}

// fetchFullObject returns a full copy of the object for upsertSchedule to mutate.
// Projected workload kinds are re-fetched from the API server; all other kinds
// return a DeepCopy of the cached object.
func (s *ScheduleReconciler) fetchFullObject(ctx context.Context, cached *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	resource, projected := dynamicinformer.ProjectedKindResource(cached.GetKind())
	if !projected || s.DynamicClient == nil {
		// DeepCopy: the caller mutates the result; cached may be the live cache object.
		return cached.DeepCopy(), nil
	}
	gvr := schema.GroupVersionResource{
		Group:    cached.GroupVersionKind().Group,
		Version:  cached.GroupVersionKind().Version,
		Resource: resource,
	}
	full, err := s.DynamicClient.Resource(gvr).Namespace(cached.GetNamespace()).Get(ctx, cached.GetName(), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get %s %s/%s: %w", cached.GetKind(), cached.GetNamespace(), cached.GetName(), err)
	}
	return full, nil
}
