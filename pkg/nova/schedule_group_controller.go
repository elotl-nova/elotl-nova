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
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"

	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
)

const (
	GroupReconcilingTimeout = 10 * time.Second
	SchedulePolicyLabelKey  = "nova.elotl.co/matching-policy"
	SpreadOntoMultiple      = "spread-onto-multiple"
	SkipInaccessibleLogMsg  = "skipping inaccessible cluster %s: not ready or getting ready, not standby (exiting standby or being created)"
	EmptyClusterName        = ""
	EmptyOverrides          = ""

	// CapacityRetryInterval bounds how long a ScheduleGroup that cannot currently fit on any cluster waits for its next retry.
	// Note that placement retry is also triggered by cluster, group, or policy changes.
	CapacityRetryInterval = 2 * time.Minute

	// ClaimsFetchRetryInterval is how long a ScheduleGroup whose pods' DRA claims couldn't be fetched, for a
	// reason that may be transient, waits for its next placement attempt.
	ClaimsFetchRetryInterval = 15 * time.Second
)

type ScheduleGroupController struct {
	Context                    context.Context
	Client                     client.Client
	DynamicClient              dynamic.Interface
	ScheduleReconciler         *ScheduleReconciler
	EventRecorder              events.EventRecorder
	Metrics                    *SchedulerMetrics
	ClusterCreationEnabled     bool
	MaxCreatedClusters         int32
	MultiClusterCapacity       bool
	SkipCapacityRelocate       bool
	CheckSingleClusterCapacity bool
	ClusterLister              clusterlisterv1alpha1.ClusterLister
	// CapacityReservations holds capacity committed to recently placed groups; nil disables reservations.
	CapacityReservations *CapacityReservations
	// APIReader reads the API server directly, bypassing Client's cache; used for DRA claims (see
	// claimFetcher.populate). Client is used if nil.
	APIReader client.Reader
}

// newClaimFetcher returns a claimFetcher reading the API server directly (APIReader, if set).
func (c *ScheduleGroupController) newClaimFetcher() *claimFetcher {
	reader := c.APIReader
	if reader == nil {
		reader = c.Client
	}
	return newClaimFetcher(reader, c.Client.RESTMapper())
}

// populateClaims fetches podReqs' DRA claims (see claimFetcher.populate), with the claimFetcher ctx carries,
// if any, so that a reconcile reads each claim once.
func (c *ScheduleGroupController) populateClaims(ctx context.Context, podReqs []*PodRequest) error {
	f := claimFetcherFrom(ctx)
	if f == nil {
		f = c.newClaimFetcher()
	}
	return f.populate(ctx, podReqs)
}

type ScheduleReconcileErr struct {
	err error
}

func (se *ScheduleReconcileErr) Error() string {
	return fmt.Sprintf("schedule reconciling failed with: %s", se.err.Error())
}

// CannotFitError marks a placement failure as expected, transient fleet-capacity state (no
// target cluster currently has room, or no cluster currently matches the policy) rather than
// a reconciler error. Reconcile treats it separately so it doesn't get logged/counted like an
// unexpected error, and so its retry is driven by the CapacityRetryInterval instead of the
// default exponential-backoff error requeue.
type CannotFitError struct {
	err error
}

func (e *CannotFitError) Error() string {
	return e.err.Error()
}

func (e *CannotFitError) Unwrap() error {
	return e.err
}

// ReservationsPendingError marks a group update deferred because whether its new members fit on the group's
// current cluster depends on whether the cluster's reported availability already counts the group's existing
// members, which are still reserved.  Rather than risk over-committing the cluster, or moving the whole group
// off a cluster that may have room, the update is retried once the group's reservations expire.
type ReservationsPendingError struct {
	cluster    string
	retryAfter time.Duration
}

func (e *ReservationsPendingError) Error() string {
	return fmt.Sprintf("capacity for group update on cluster %s depends on unexpired reservations of the group",
		e.cluster)
}

func (c *ScheduleGroupController) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	klog.V(2).Infof("Reconciling group %s", req.NamespacedName)
	group := &policyv1alpha1.ScheduleGroup{}
	err := c.Client.Get(c.Context, req.NamespacedName, group)
	if err != nil {
		if apierrors.IsNotFound(err) {
			c.CapacityReservations.Release(req.String())
			return reconcile.Result{}, nil
		}
		klog.Errorf("cannot get schedule group: %s", err)
		return reconcile.Result{}, err
	}
	// get schedule policy
	policy := &policyv1alpha1.SchedulePolicy{}
	err = c.Client.Get(c.Context, types.NamespacedName{
		Namespace: group.Policy.Namespace,
		Name:      group.Policy.Name,
	}, policy)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		klog.Errorf("cannot get schedule policy: %s", err)
		return reconcile.Result{}, err
	}

	if since := time.Since(group.LastStatusUpdate.Time); since < GroupReconcilingTimeout {
		// let's requeue to the time when this threshold will be exceeded
		klog.V(2).Infof("last update to %s schedule group was %s ago", group.GetName(), since.String())
		requeueAfter := GroupReconcilingTimeout - since
		return reconcile.Result{RequeueAfter: requeueAfter}, nil
	}
	if len(group.ObjectRefs) == 0 {
		return reconcile.Result{}, nil
	}
	var scheduleErr error

	if !group.Scheduled {
		canCreateCluster := c.ClusterCreationEnabled && GetNumCreatedClusters(c.ClusterLister) < c.MaxCreatedClusters
		clustersBeforeConvert, err := listPossibleClusters(c.Context, c.Client, policy, canCreateCluster, c.ClusterLister)
		if err != nil {
			return reconcile.Result{}, err
		}

		clusters := ConvertClusterSliceToPointerList(clustersBeforeConvert)

		// Claims are fetched by several placement steps; sharing one fetcher, each is read once.
		scheduleErr = c.scheduleGroupUsingPolicy(withClaimFetcher(ctx, c.newClaimFetcher()), group, policy, clusters)
	}

	var pendingErr *ReservationsPendingError
	if errors.As(scheduleErr, &pendingErr) {
		klog.V(2).Infof("group %s update deferred, will retry in %s: %s",
			group.GetName(), pendingErr.retryAfter, scheduleErr)
		return reconcile.Result{RequeueAfter: pendingErr.retryAfter}, nil
	}
	// Likely a passing API error rather than a scheduling failure, so not reported as one. Still logged as a
	// warning, rate-limited, so placement deferred again and again is visible.
	var claimsErr *ClaimsFetchError
	if errors.As(scheduleErr, &claimsErr) {
		warnDRARateLimited("claims-fetch/"+req.String(), "group %s placement deferred, will retry in %s: %s",
			group.GetName(), ClaimsFetchRetryInterval, scheduleErr)
		return reconcile.Result{RequeueAfter: ClaimsFetchRetryInterval}, nil
	}
	c.warnOnErr(group, scheduleErr)
	var cannotFitErr *CannotFitError
	if errors.As(scheduleErr, &cannotFitErr) {
		klog.V(2).Infof("group %s does not currently fit on any cluster, will retry in %s: %s",
			group.GetName(), CapacityRetryInterval, scheduleErr)
		return reconcile.Result{RequeueAfter: CapacityRetryInterval}, nil
	}
	var schedReconcileErr *ScheduleReconcileErr
	if errors.As(scheduleErr, &schedReconcileErr) {
		klog.V(2).Infof("group %s schedule reconciling failed: will retry in %s: %s",
			group.GetName(), GroupReconcilingTimeout, scheduleErr)
		return reconcile.Result{RequeueAfter: GroupReconcilingTimeout}, nil
	}

	return reconcile.Result{}, scheduleErr
}

func (c *ScheduleGroupController) scheduleGroupUsingPolicy(
	ctx context.Context,
	group *policyv1alpha1.ScheduleGroup,
	policy *policyv1alpha1.SchedulePolicy,
	clusters *v1alpha1.ClusterList,
) (scheduleErr error) {
	if scheduleErr = c.ensureSpreadKeepsGangsWhole(group, policy); scheduleErr != nil {
		c.Metrics.GroupSpread.With(map[string]string{MetricLabelResult: MetricResultErr}).Add(1)
		return scheduleErr
	}
	clusters, scheduleErr = c.clustersAbleToRunGroup(group, clusters)
	if scheduleErr != nil {
		return scheduleErr
	}
	switch {
	case len(clusters.Items) == 0:
		noMatchErr := fmt.Errorf("no cluster matched for schedule group %s", group.GetName())
		klog.Warning(noMatchErr)
		scheduleErr = &CannotFitError{err: noMatchErr}
	case policy.Spec.SpreadConstraints != nil:
		klog.V(2).Infof("group %s will be spread onto %d clusters: %s", group.GetName(), len(clusters.Items), clusters.ClusterNames())
		scheduleErr = c.spreadGroupOntoClusters(group, policy, clusters)
	case len(clusters.Items) == 1 && !c.CheckSingleClusterCapacity:
		targetCluster := clusters.Items[0].GetName()
		klog.V(2).Infof("group %s matches single cluster w/checking its capacity not enabled: %s",
			group.GetName(), targetCluster)
		scheduleErr = c.scheduleGroupToTheCluster(ctx, policy, group, targetCluster)
	default:
		klog.V(2).Infof("group %s matches multiple clusters or a single cluster w/checking its capacity enabled: %s",
			group.GetName(), clusters.ClusterNames())
		scheduleErr = c.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusters)
	}
	return scheduleErr
}

// clustersAbleToRunGroup returns clusters, without those that do not support workload-aware scheduling if the group
// needs it. Placing such a group on one of them would fail, or would silently lose its all-or-nothing scheduling.
// It returns a CannotFitError if that leaves no cluster, so placement is retried once a cluster gains support.
func (c *ScheduleGroupController) clustersAbleToRunGroup(
	group *policyv1alpha1.ScheduleGroup, clusters *v1alpha1.ClusterList,
) (*v1alpha1.ClusterList, error) {
	if len(clusters.Items) == 0 || !c.groupNeedsWorkloadAwareScheduling(group) {
		return clusters, nil
	}
	supporting := make([]v1alpha1.Cluster, 0, len(clusters.Items))
	excluded := make([]string, 0)
	for i := range clusters.Items {
		if clusters.Items[i].Status.WorkloadAwareSchedulingSupported {
			supporting = append(supporting, clusters.Items[i])
		} else {
			excluded = append(excluded, clusters.Items[i].GetName())
		}
	}
	if len(excluded) > 0 {
		klog.V(2).Infof("group %s needs workload-aware scheduling, which these clusters do not support: %v",
			group.GetName(), excluded)
	}
	if len(supporting) == 0 {
		return nil, &CannotFitError{err: fmt.Errorf(
			"schedule group %s needs workload-aware scheduling, which none of its clusters support: %v",
			group.GetName(), excluded)}
	}
	filtered := clusters.DeepCopy()
	filtered.Items = supporting
	return filtered, nil
}

// ensureSpreadKeepsGangsWhole returns an error if policy would divide a gang in group between clusters. Each cluster
// would get part of the gang's pods and an unchanged minCount, so none of them could ever schedule its part.
func (c *ScheduleGroupController) ensureSpreadKeepsGangsWhole(
	group *policyv1alpha1.ScheduleGroup, policy *policyv1alpha1.SchedulePolicy,
) error {
	if !policy.SpreadEnabled() || policy.SpreadModeDuplicate() || !c.groupNeedsWorkloadAwareScheduling(group) {
		return nil
	}
	return fmt.Errorf("schedule group %s needs workload-aware scheduling, so it cannot be placed by policy %s: "+
		"spreadMode Divide would split its gang across clusters; use spreadMode Duplicate for a complete copy on each cluster",
		group.GetName(), policy.GetName())
}

func (c *ScheduleGroupController) groupNeedsWorkloadAwareScheduling(group *policyv1alpha1.ScheduleGroup) bool {
	for _, objRef := range group.ObjectRefs {
		obj, _, err := c.getObjFromObjRef(objRef)
		if err != nil {
			klog.V(4).Infof("cannot get (%s) of group %s: %s", objRef.NamespacedName, group.GetName(), err)
			continue
		}
		if objectNeedsWorkloadAwareScheduling(obj) {
			return true
		}
	}
	return false
}

func (c *ScheduleGroupController) warnOnErr(group *policyv1alpha1.ScheduleGroup, scheduleErr error) {
	if scheduleErr != nil {
		c.EventRecorder.Eventf(
			group,
			nil,
			corev1.EventTypeWarning,
			EventReasonSchedulingFailed,
			"schedule",
			scheduleErr.Error(),
		)
		c.Metrics.GroupScheduled.With(map[string]string{MetricLabelResult: MetricResultErr}).Add(1)
	}
}

func ensureCanSpreadToAllClusters(spreadConstraints *policyv1alpha1.SpreadConstraints, clusters []v1alpha1.Cluster, groupName string) error {
	missingTopologyValues := []string{}
	for _, split := range spreadConstraints.PercentageSplit {
		exists := false
		for _, cluster := range clusters {
			if cluster.GetLabels()[spreadConstraints.TopologyKey] == split.TopologyValue {
				exists = true
				break
			}
		}
		if !exists {
			missingTopologyValues = append(missingTopologyValues, split.TopologyValue)
		}
	}
	if len(missingTopologyValues) > 0 {
		errs := make([]error, 0, len(missingTopologyValues))
		for _, missingVal := range missingTopologyValues {
			klog.Warningf("there are no ready clusters with %s=%s label. schedule group %s cannot be spread", spreadConstraints.TopologyKey, missingVal, groupName)
			errs = append(errs, fmt.Errorf("there are no ready clusters with %s=%s label. schedule group %s cannot be spread", spreadConstraints.TopologyKey, missingVal, groupName))
		}
		return errors.Join(errs...)
	}
	return nil
}

func (c *ScheduleGroupController) scheduleGroupToTheCluster(
	ctx context.Context, policy *policyv1alpha1.SchedulePolicy, group *policyv1alpha1.ScheduleGroup, clusterName string,
) error {
	_, _, objsToSchedule, _ := c.getObjectsToSchedule(ctx, group, EmptyClusterName, false, false) // errors only with pods

	clusterSelector, err := policy.GetClusterSelector()
	if err != nil {
		return err
	}
	schedulingDecisionLog := fmt.Sprintf("Single cluster: %s selected by policy %s selector: %s\n", clusterName, policy.GetName(), clusterSelector.String())
	childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)

	return c.mapScheduleGroupToClusterAndReserve(childCtx, policy, group, objsToSchedule, clusterName, nil)
}

func (c *ScheduleGroupController) spreadGroupOntoClusters(group *policyv1alpha1.ScheduleGroup, policy *policyv1alpha1.SchedulePolicy, clusters *v1alpha1.ClusterList) error {
	// Instead of calling reconcile here directly, let's reuse annotation-based spread implementation.
	// annotation-based implementation is triggered only if
	// nova.SpreadAcrossAnnotation is set to the list of comma-delimited clusters.
	// So, let's just annotate each object with that list.
	err := ensureCanSpreadToAllClusters(policy.Spec.SpreadConstraints, clusters.Items, group.GetName())
	if err != nil {
		c.Metrics.GroupSpread.With(map[string]string{MetricLabelResult: MetricResultErr}).Add(1)
		return fmt.Errorf("can not spread: (%s)", err)
	}

	targetClusters, overrideAnnotation := spreadConstraintsToAnnotation(clusters, policy.Spec.SpreadConstraints)

	for i := len(group.ObjectRefs) - 1; i >= 0; i-- {
		objRef := group.ObjectRefs[i]

		obj, _, err := c.getObjFromObjRef(objRef)
		if err != nil {
			c.Metrics.GroupSpread.With(map[string]string{MetricLabelResult: MetricResultErr}).Add(1)
			klog.Warningf("cannot get (%s): %s removing", objRef.NamespacedName, err)
			group.ObjectRefs = append(group.ObjectRefs[:i], group.ObjectRefs[i+1:]...)
			continue
		}
		c.updateObjectWithSpreadClustersAnnotation(targetClusters, obj, overrideAnnotation, false)
	}
	if err := c.markScheduleGroupAsScheduled(group, removePerClusterValuesFromAnnotation(targetClusters)); err != nil {
		klog.Errorf("marking group %s as scheduled failed with %s", group.GetName(), err)
		c.Metrics.GroupSpread.With(map[string]string{MetricLabelResult: MetricResultErr}).Add(1)
		return err
	}
	c.Metrics.GroupSpread.With(map[string]string{MetricLabelResult: MetricResultOk}).Add(1)
	return nil
}

type SchedulingLogCtxKey string

// this handles cleaning objects from the (old) workload cluster, in case when new target cluster is different than the old one.
// It returns the number of objects in objsToSchedule, from the start, that were mapped to targetCluster, which is
// less than len(objsToSchedule) only if mapping failed partway.
func (c *ScheduleGroupController) mapScheduleGroupToCluster(
	ctx context.Context,
	policy *policyv1alpha1.SchedulePolicy,
	group *policyv1alpha1.ScheduleGroup,
	objsToSchedule []*unstructured.Unstructured,
	targetCluster string,
) (int, error) {
	klog.V(2).Infof("schedule group %s will be scheduled on %s cluster", group.GetName(), targetCluster)
	scheduled := 0
	for _, o := range objsToSchedule {
		oldCluster := o.GetLabels()[TargetClusterLabelKey]
		if oldCluster != EmptyClusterName && targetCluster != oldCluster {
			// This check is for cases when objects were scheduled to cluster A,
			// but new object matching policy was added
			// and now they fit in cluster B. In this case,
			// we need to delete objects from cluster A and move them to cluster B.
			// Note: passing policy to Reconcile/delete removes object from schedulegroup;
			// this code bypasses that since object stays in group but changes cluster.
			err := c.ScheduleReconciler.ReconcileSchedule(ctx, o, true, oldCluster, nil)
			if err != nil {
				return scheduled, &ScheduleReconcileErr{err: err}
			}
		}
		if err := c.ScheduleReconciler.ReconcileSchedule(ctx, o, false, targetCluster, policy); err != nil {
			return scheduled, &ScheduleReconcileErr{err: err}
		}
		scheduled++
		c.updateObjectWithClusterLabel(targetCluster, o)
	}
	if scheduled != len(group.ObjectRefs) {
		klog.V(2).Infof("scheduled all %d requested group objects, but group contains %d objectRefs",
			scheduled, len(group.ObjectRefs))
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return c.markScheduleGroupAsScheduled(group, targetCluster)
	}); err != nil {
		return scheduled, err
	}
	decisionLog := ctx.Value(SchedulingLogCtxKey(group.GetName())).(string)
	c.EventRecorder.Eventf(
		group,
		nil,
		corev1.EventTypeNormal,
		EventReasonGroupSyncedToCluster,
		"schedule",
		decisionLog,
	)
	c.Metrics.GroupScheduled.With(map[string]string{MetricLabelResult: MetricResultOk}).Add(1)
	klog.V(2).Infof("marked schedule group %s as scheduled", group.GetName())
	return scheduled, nil
}

// mapScheduleGroupToClusterAndReserve maps group to targetCluster and reserves the capacity the placement newly
// commits there.  Replicas the group already has on targetCluster (an in-place group update, or a spread group
// collapsing onto one of its clusters) are assumed counted in its reported availability, so only the replicas
// beyond them are reserved, object by object, in addition to the group's reservations there; its reservations on
// other clusters are dropped.  If the group had no replicas on targetCluster, its reservations are replaced by
// podReqs, the pod requests of all of objsToSchedule, which are computed here if nil.  If mapping fails partway, the
// members mapped before the failure are reserved and the group's other reservations are kept, since members not yet
// mapped remain where they were.
func (c *ScheduleGroupController) mapScheduleGroupToClusterAndReserve(
	ctx context.Context,
	policy *policyv1alpha1.SchedulePolicy,
	group *policyv1alpha1.ScheduleGroup,
	objsToSchedule []*unstructured.Unstructured,
	targetCluster string,
	podReqs []*PodRequest,
) error {
	if c.CapacityReservations == nil {
		_, err := c.mapScheduleGroupToCluster(ctx, policy, group, objsToSchedule, targetCluster)
		return err
	}
	// Determined before mapping, which labels the objects with targetCluster.
	prior := c.priorPlacement(ctx, group, objsToSchedule)
	onCluster := slices.ContainsFunc(prior, func(objPrior map[string]map[string]int32) bool {
		return len(objPrior[targetCluster]) > 0
	})
	mapped, err := c.mapScheduleGroupToCluster(ctx, policy, group, objsToSchedule, targetCluster)
	toReserve := podReqs
	if onCluster || toReserve == nil || mapped < len(objsToSchedule) {
		// Pod request names are not unique across objects (e.g. a RayCluster and a RayJob of the same name), so each
		// object's prior replicas are subtracted from its own pod requests only.
		toReserve = nil
		objsPodReqs, claimsErr := c.podReqsPerObject(ctx, objsToSchedule[:mapped], targetCluster)
		if claimsErr != nil {
			// The group is already mapped, so reserve what is known rather than nothing.
			klog.Warningf("reserving capacity on %s without some DRA claims: %s", targetCluster, claimsErr)
		}
		for i, objPodReqs := range objsPodReqs {
			toReserve = append(toReserve, podReqsBeyond(objPodReqs, prior[i][targetCluster])...)
		}
	}
	reservationKey := capacityReservationKey(group)
	if mapped < len(objsToSchedule) {
		c.CapacityReservations.Add(reservationKey, targetCluster, toReserve)
		return err
	}
	// Every member is on targetCluster now, even if marking the group scheduled failed.
	var keepClusters []string
	if onCluster {
		keepClusters = []string{targetCluster}
	}
	c.CapacityReservations.Replace(reservationKey, keepClusters,
		map[string][]*PodRequest{targetCluster: toReserve})
	return err
}

// priorPlacement returns, for each of objs, the replicas of each of its pod requests that group's current placement
// has on each cluster, keyed by cluster and then pod request name.  For a group spread across clusters, they are
// read from the objects' spread annotations; otherwise each object labeled for a cluster is wholly on that cluster.
func (c *ScheduleGroupController) priorPlacement(
	ctx context.Context, group *policyv1alpha1.ScheduleGroup, objs []*unstructured.Unstructured,
) []map[string]map[string]int32 {
	placements := make([]map[string]map[string]int32, len(objs))
	spread := group.GetLabels()[TargetClusterLabelKey] == SpreadOntoMultiple
	for i, obj := range objs {
		if spread {
			placements[i] = spreadPlacement(ctx, obj)
			continue
		}
		cluster := obj.GetLabels()[TargetClusterLabelKey]
		if !singleTargetSchedule(cluster) {
			continue
		}
		objPodReqs, _ := GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), cluster, false)
		placements[i] = map[string]map[string]int32{cluster: {}}
		for _, podReq := range objPodReqs {
			placements[i][cluster][podReq.Name] += podReq.Replicas
		}
	}
	return placements
}

// sumPlacements returns the replicas of placements, summed by cluster and pod request name.
func sumPlacements(placements []map[string]map[string]int32) map[string]map[string]int32 {
	sum := make(map[string]map[string]int32)
	for _, placement := range placements {
		for cluster, replicasByName := range placement {
			for podReqName, replicas := range replicasByName {
				if sum[cluster] == nil {
					sum[cluster] = make(map[string]int32)
				}
				sum[cluster][podReqName] += replicas
			}
		}
	}
	return sum
}

// extendedPlacement returns the replicas of each pod request of the members of a group being extended from
// currentCluster that the extension re-places although they are already on currentCluster, keyed by pod request
// name: those of the objects labeled for currentCluster, other than Ray objects, whose placed pods
// getObjectsToSchedule already separates from those it re-places.
func extendedPlacement(
	ctx context.Context, objs []*unstructured.Unstructured, currentCluster string,
) map[string]int32 {
	placed := make(map[string]int32)
	for _, obj := range objs {
		switch obj.GetKind() {
		case RayClusterKind, RayJobKind, RayServiceKind:
			continue
		}
		if obj.GetLabels()[TargetClusterLabelKey] != currentCluster {
			continue
		}
		objPodReqs, _ := GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), currentCluster, false)
		for _, podReq := range objPodReqs {
			placed[podReq.Name] += podReq.Replicas
		}
	}
	return placed
}

// spreadPlacement returns the replicas of each pod request of obj placed on each cluster by its capacity-based
// spread annotation, as written by mapScheduleGroupToClusters, keyed by cluster and then pod request name.  It
// returns nil if obj has no such annotation.
func spreadPlacement(ctx context.Context, obj *unstructured.Unstructured) map[string]map[string]int32 {
	annotation, found := getSpreadAcrossAnnotation(obj)
	if !found || strings.Contains(annotation, "%") {
		return nil
	}
	mode, eachClusterHasAssignedValue, entries, _ := parseSpreadOntoAnnotation(annotation)
	if mode != policyv1alpha1.SpreadModeDivide || !eachClusterHasAssignedValue {
		return nil
	}
	placement := make(map[string]map[string]int32, len(entries))
	var soleName string
	for _, entry := range entries {
		cluster, value, _ := strings.Cut(entry, "=")
		count, podReqName, multiPodReq := strings.Cut(value, RayMultiClusterSpreadDelimiter)
		if !multiPodReq {
			// Single pod request objects' entries do not name it.
			if soleName == "" {
				objPodReqs, _ := GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), SpreadOntoMultiple, false)
				if len(objPodReqs) != 1 {
					return nil
				}
				soleName = objPodReqs[0].Name
			}
			podReqName = soleName
		} else {
			podReqName = upgradeLegacyComponentPodRequestName(obj.GetName(), podReqName)
		}
		replicas, err := strconv.ParseInt(count, 10, 32)
		if err != nil {
			klog.Warningf("ignoring spread annotation %s of %s: %v", annotation, obj.GetName(), err)
			return nil
		}
		if placement[cluster] == nil {
			placement[cluster] = make(map[string]int32)
		}
		placement[cluster][podReqName] += int32(replicas)
	}
	return placement
}

// podReqsBeyond returns copies of podReqs less the replicas in placed, by pod request name, omitting those left
// with none.
func podReqsBeyond(podReqs []*PodRequest, placed map[string]int32) []*PodRequest {
	if len(placed) == 0 {
		return podReqs
	}
	beyond := make([]*PodRequest, 0, len(podReqs))
	for _, podReq := range podReqs {
		if podReq == nil || podReq.Replicas <= placed[podReq.Name] {
			continue
		}
		remaining := *podReq
		remaining.Replicas -= placed[podReq.Name]
		beyond = append(beyond, &remaining)
	}
	return beyond
}

// stayingReplicas returns the replicas of each pod request in placed that were already placed on its cluster,
// per prior, keyed by pod request name.
func stayingReplicas(placed []*PodRequest, prior map[string]int32) map[string]int32 {
	staying := make(map[string]int32)
	for _, podReq := range placed {
		staying[podReq.Name] += podReq.Replicas
	}
	for name, replicas := range staying {
		staying[name] = min(replicas, prior[name])
	}
	return staying
}

// podReqsNotOnCluster returns the pod requests of the objects in objs not already labeled for clusterName.
// See podReqsOfObjects for the error.
func (c *ScheduleGroupController) podReqsNotOnCluster(
	ctx context.Context, objs []*unstructured.Unstructured, clusterName string,
) ([]*PodRequest, error) {
	var notOnCluster []*unstructured.Unstructured
	for _, obj := range objs {
		if obj.GetLabels()[TargetClusterLabelKey] != clusterName {
			notOnCluster = append(notOnCluster, obj)
		}
	}
	return c.podReqsOfObjects(ctx, notOnCluster, clusterName)
}

// podReqsOfObjects returns the pod requests of objs, were they placed on clusterName. See podReqsPerObject for
// the error.
func (c *ScheduleGroupController) podReqsOfObjects(
	ctx context.Context, objs []*unstructured.Unstructured, clusterName string,
) ([]*PodRequest, error) {
	objsPodReqs, err := c.podReqsPerObject(ctx, objs, clusterName)
	return slices.Concat(objsPodReqs...), err
}

// podReqsPerObject returns the pod requests of each of objs, were they placed on clusterName. Their DRA claims
// are fetched for all objects at once, so lookups they share (e.g. of ComputeDomains) are made once. If some
// can't be fetched (see claimFetcher.populate), it returns the error along with every pod request.
func (c *ScheduleGroupController) podReqsPerObject(
	ctx context.Context, objs []*unstructured.Unstructured, clusterName string,
) ([][]*PodRequest, error) {
	objsPodReqs := make([][]*PodRequest, len(objs))
	var allPodReqs []*PodRequest
	for i, obj := range objs {
		objsPodReqs[i], _ = GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), clusterName, false)
		allPodReqs = append(allPodReqs, objsPodReqs[i]...)
	}
	return objsPodReqs, c.populateClaims(ctx, allPodReqs)
}

// newMembersFit reports whether newMemberPods fit in cluster's available resources, less the capacity reserved
// on it by groups other than excludeGroup.
func (c *ScheduleGroupController) newMembersFit(
	cluster *v1alpha1.Cluster, newMemberPods []*PodRequest, excludeGroup string,
) bool {
	nodes := availableNodesLessReservations(cluster, c.CapacityReservations, excludeGroup)
	podsFit, _ := FitPodsOntoNodes(DeepCopyPodReqs(newMemberPods), nodes, false)
	return podsFit
}

func singleTargetSchedule(clusterName string) bool {
	return clusterName != EmptyClusterName && clusterName != SpreadOntoMultiple
}

// mapScheduleGroupToClusters spreads group across targetClusters.  It returns the number of objects in
// objsToSchedule, from the start, that were mapped, which is less than len(objsToSchedule) only if mapping failed
// partway.
// nolint:cyclop
func (c *ScheduleGroupController) mapScheduleGroupToClusters(
	ctx context.Context,
	group *policyv1alpha1.ScheduleGroup,
	objsToSchedule []*unstructured.Unstructured,
	clusterPlacedPodReqs map[string]map[string]*PodRequest,
	targetClusters []string,
) (int, error) {
	targetClustersStr := strings.Join(targetClusters, ",")
	currentClusterName := group.GetLabels()[TargetClusterLabelKey]
	klog.Infof("schedule group %s will be multi-cluster-capacity scheduled on clusters %s (current %s)",
		group.GetName(), targetClustersStr, currentClusterName)

	targetClustersDupAnnotation := targetClustersStr + "::Duplicate"
	scheduled := 0
	for _, obj := range objsToSchedule {
		oldCluster := obj.GetLabels()[TargetClusterLabelKey]
		oldClusterSingleTarget := singleTargetSchedule(oldCluster)
		if oldClusterSingleTarget && !slices.Contains(targetClusters, oldCluster) {
			// This check is for case when object was scheduled to cluster A, but new object matching policy was
			// added and we need to delete object from cluster A.  Note: passing policy to Reconcile/delete removes
			// object from schedulegroup; this code bypasses that since object stays in group but changes cluster.
			err := c.ScheduleReconciler.ReconcileSchedule(ctx, obj, true, oldCluster, nil)
			if err != nil {
				return scheduled, &ScheduleReconcileErr{err: err}
			}
		}

		objPodRequests, _ := GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), currentClusterName, false)
		if len(objPodRequests) == 0 {
			scheduled++
			c.updateObjectWithSpreadClustersAnnotation(targetClustersDupAnnotation, obj, EmptyOverrides, false)
			continue
		}
		multiPodReqObj := len(objPodRequests) > 1 // True for RayCluster, RayJob, RayService
		podReqTargetClusters := make([]string, 0, len(objPodRequests)*len(targetClusters))
		for _, objPodRequest := range objPodRequests {
			for _, targetCluster := range targetClusters {
				targetClusterPodReqs := clusterPlacedPodReqs[targetCluster]
				if targetClusterPodReq, ok := targetClusterPodReqs[objPodRequest.Name]; ok {
					targClusterPodMapping := fmt.Sprintf("%s=%d", targetCluster, targetClusterPodReq.Replicas)
					if multiPodReqObj {
						targClusterPodMapping += RayMultiClusterSpreadDelimiter + objPodRequest.Name
					}
					podReqTargetClusters = append(podReqTargetClusters, targClusterPodMapping)
				}
			}
			if len(podReqTargetClusters) == 0 {
				klog.Infof("did not find any target cluster for pod %s request", objPodRequest.Name)
				continue
			}
		}
		scheduled++
		podReqtargetClustersAnnotation := strings.Join(podReqTargetClusters, ",") + "::Divide"
		c.updateObjectWithSpreadClustersAnnotation(podReqtargetClustersAnnotation, obj, EmptyOverrides,
			multiPodReqObj && !oldClusterSingleTarget)
	}
	if scheduled != len(group.ObjectRefs) {
		klog.V(2).Infof("scheduled all %d requested group objects, but group contains %d objectRefs",
			scheduled, len(group.ObjectRefs))
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return c.markScheduleGroupAsScheduled(group, targetClustersStr)
	}); err != nil {
		return scheduled, err
	}
	decisionLog := ctx.Value(SchedulingLogCtxKey(group.GetName())).(string)
	c.EventRecorder.Eventf(
		group,
		nil,
		corev1.EventTypeNormal,
		EventReasonGroupSyncedToCluster,
		"schedule",
		decisionLog,
	)
	c.Metrics.GroupScheduled.With(map[string]string{MetricLabelResult: MetricResultOk}).Add(1)
	klog.V(2).Infof("marked schedule group %s as scheduled", group.GetName())
	return scheduled, nil
}

// mapScheduleGroupToClustersAndReserve spreads group across targetClusters and reserves newlyPlacedPodReqs, the
// pod requests the placement places on each cluster.  Replicas the group already has on a cluster (re-placing a
// spread group, or its existing members when extending it from its current cluster) are assumed counted in its
// reported availability, so only the replicas beyond them are reserved.  When extending the group, refitting, the
// replicas of its pod requests fit again, by name, is non-nil; they are added to the group's reservations on the
// clusters it is placed on.  Otherwise, they are added to its reservations on the clusters it already had replicas
// on.  Of the reservations kept, those for replicas the placement moves off their cluster are dropped, as are the
// group's other reservations.  If mapping fails partway, the pod requests of the
// objects mapped before the failure are added to the group's reservations, which are otherwise kept, since objects
// not yet mapped remain where they were.
func (c *ScheduleGroupController) mapScheduleGroupToClustersAndReserve(
	ctx context.Context,
	group *policyv1alpha1.ScheduleGroup,
	objsToSchedule []*unstructured.Unstructured,
	clusterPlacedPodReqs map[string]map[string]*PodRequest,
	targetClusters []string,
	newlyPlacedPodReqs map[string][]*PodRequest,
	refitting map[string]int32,
) error {
	if c.CapacityReservations == nil {
		_, err := c.mapScheduleGroupToClusters(ctx, group, objsToSchedule, clusterPlacedPodReqs, targetClusters)
		return err
	}
	// Determined before mapping, which labels the objects and updates their spread annotations.
	extending := refitting != nil
	currentClusterName := group.GetLabels()[TargetClusterLabelKey]
	var prior map[string]map[string]int32
	var keepClusters []string
	if extending {
		prior = map[string]map[string]int32{currentClusterName: extendedPlacement(ctx, objsToSchedule, currentClusterName)}
		keepClusters = targetClusters
	} else {
		prior = sumPlacements(c.priorPlacement(ctx, group, objsToSchedule))
	}
	mapped, err := c.mapScheduleGroupToClusters(ctx, group, objsToSchedule, clusterPlacedPodReqs, targetClusters)
	reservationKey := capacityReservationKey(group)
	toReserve := make(map[string][]*PodRequest, len(newlyPlacedPodReqs))
	for clusterName, podReqs := range newlyPlacedPodReqs {
		toReserve[clusterName] = podReqsBeyond(podReqs, prior[clusterName])
		if !extending && len(prior[clusterName]) > 0 {
			keepClusters = append(keepClusters, clusterName)
		}
	}
	if mapped == len(objsToSchedule) {
		// Every object is mapped now, even if marking the group scheduled failed.  Of the group's reservations on the
		// clusters it keeps them on, drop those for replicas re-placed that it moves off them.
		replacedOn := map[string]map[string]int32{currentClusterName: refitting}
		if !extending {
			replacedOn = prior
		}
		for _, clusterName := range keepClusters {
			if len(replacedOn[clusterName]) == 0 {
				continue
			}
			c.CapacityReservations.ReleaseMoved(reservationKey, clusterName, replacedOn[clusterName],
				stayingReplicas(newlyPlacedPodReqs[clusterName], prior[clusterName]))
		}
		c.CapacityReservations.Replace(reservationKey, keepClusters, toReserve)
		return err
	}
	// Mapping failed partway, so reserve only the pod requests of the objects mapped.  Names are determined from the
	// group's labels as mapScheduleGroupToClusters does, so they match those placed.  Pod request names are not
	// unique across objects (e.g. a RayCluster and a RayJob of the same name), and placed pod requests are keyed by
	// name alone, so those whose names are shared with an object not mapped are not reserved, rather than reserving
	// the latter's.
	mappedPodReqNames := make(map[string]bool)
	for _, obj := range objsToSchedule[:mapped] {
		objPodReqs, _ := GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), currentClusterName, false)
		for _, podReq := range objPodReqs {
			mappedPodReqNames[podReq.Name] = true
		}
	}
	for _, obj := range objsToSchedule[mapped:] {
		objPodReqs, _ := GetPodRequestsFromObject(ctx, obj, obj.GroupVersionKind(), currentClusterName, false)
		for _, podReq := range objPodReqs {
			delete(mappedPodReqNames, podReq.Name)
		}
	}
	for clusterName, podReqs := range toReserve {
		c.CapacityReservations.Add(reservationKey, clusterName, slices.DeleteFunc(slices.Clone(podReqs),
			func(podReq *PodRequest) bool { return !mappedPodReqNames[podReq.Name] }))
	}
	return err
}

func setupForSchedulingDecision(
	clustersSorted []v1alpha1.Cluster, policy *policyv1alpha1.SchedulePolicy, currentClusterName string,
) (schedulingDecisionLog string, currentCluster *v1alpha1.Cluster, err error) {
	clusterNamesStr := ""
	for ind, cluster := range clustersSorted {
		clusterName := cluster.GetName()
		clusterNamesStr += fmt.Sprintf("%s,", clusterName)
		if (clusterName == currentClusterName) && !IsClusterInaccessibleTarget(&cluster) {
			currentCluster = &clustersSorted[ind]
		}
	}
	clusterNamesStr = strings.TrimSuffix(clusterNamesStr, ",")

	clusterSelector, err := policy.GetClusterSelector()
	if err != nil {
		return schedulingDecisionLog, currentCluster, err
	}
	selector := clusterSelector.String()
	var clusterMatching string
	if len(clustersSorted) > 1 {
		clusterMatching = "Multiple clusters"
	} else {
		clusterMatching = "Single cluster"
	}

	if selector != "" {
		schedulingDecisionLog = fmt.Sprintf("%s matching policy %s selector %s: %s; ",
			clusterMatching, policy.GetName(), selector, clusterNamesStr)
	} else {
		schedulingDecisionLog = fmt.Sprintf("%s matching policy %s (empty cluster selector): %s; ",
			clusterMatching, policy.GetName(), clusterNamesStr)
	}
	return schedulingDecisionLog, currentCluster, nil
}

// nolint:cyclop
func (c *ScheduleGroupController) scheduleGroupToTheClusterWithAvailableResources(
	ctx context.Context,
	policy *policyv1alpha1.SchedulePolicy,
	group *policyv1alpha1.ScheduleGroup,
	clusters *v1alpha1.ClusterList,
) error {

	currentClusterName := group.GetLabels()[TargetClusterLabelKey]
	placeFailResched := group.GetLabels()[PlacementFailRescheduleKey]
	groupUpdateResched := group.GetLabels()[GroupUpdateRescheduleKey]
	klog.V(3).Infof(
		"Determining group available-capacity placement: policy=%s clusters=%s currentCluster=%s placeFailResched=%s groupUpdateResched=%s",
		policy.GetName(), clusters.ClusterNames(), currentClusterName, placeFailResched, groupUpdateResched)

	// If some pods' DRA claims can't be fetched for now (claimsErr), those pods don't fit anywhere, since their
	// claims are unresolved. The group update fallback to the group's current cluster is still made, as it
	// doesn't depend on fit, but not placement on an autoscaled or cloned cluster, which could move a running
	// group because of a passing API error. Otherwise, claimsErr is returned rather than a CannotFitError, so the
	// group is retried soon.
	var claimsErr *ClaimsFetchError
	podsToSchedule, _, objsToSchedule, err := c.getObjectsToSchedule(ctx, group, currentClusterName, true, false)
	if err != nil && !errors.As(err, &claimsErr) {
		return err
	}

	// Get sorted list of candidate clusters for placement
	clustersSorted, failedPlacementSort := getClustersSorted(policy, clusters, currentClusterName, placeFailResched)
	klog.V(4).Infof("Cluster list within which availability-based placement will be invoked: %v (for policy, %s)",
		clustersSorted, policy.GetName())

	schedulingDecisionLog, currentCluster, err := setupForSchedulingDecision(clustersSorted, policy, currentClusterName)
	if err != nil {
		return err
	}
	stayOnCurrentCluster := c.SkipCapacityRelocate && currentCluster != nil
	// When re-placing the group, its own reservations are excluded from available capacity, since its prior
	// placement is being replaced.  When extending the group on its current cluster, they may not be: its
	// existing members may have been placed after the agent's last report, and so be neither counted in
	// AvailableResources nor otherwise subtracted.  If the agent has already reported them, though, counting
	// the group's reservations counts those members twice.  Members whose pods are fit again when extending the
	// group across clusters are counted by that fit, so their reservations are not.
	reservationKey := capacityReservationKey(group)

	// Try placement on available resources on single cluster
	klog.V(3).Infof("will attempt group %s placement using current capacity from single cluster", group.GetName())
	singleClusterCandidates := getSingleClusterCandidates(clustersSorted, currentCluster, stayOnCurrentCluster, failedPlacementSort)
	for _, cluster := range singleClusterCandidates {
		if IsClusterInaccessibleTarget(&cluster) {
			klog.V(3).Infof(SkipInaccessibleLogMsg, cluster.GetName())
			continue
		}
		// Choose current cluster if placement is being run due to group update and not to current cluster placement failure,
		// but only if the current cluster still has enough resources for the newly added objects.
		// Only check NEW members' requirements, since existing members' consumption is either reported by
		// the agent or still held by the group's reservations.
		if (cluster.GetName() == currentClusterName) && (len(groupUpdateResched) > 0) && (len(placeFailResched) == 0) {
			newMemberPods, err := c.podReqsNotOnCluster(ctx, objsToSchedule, currentClusterName)
			if err != nil && !errors.As(err, &claimsErr) {
				return err
			}
			if c.newMembersFit(&cluster, newMemberPods, "") {
				targetCluster := cluster.GetName()
				schedulingDecisionLog += fmt.Sprintf("Picked cluster %s because it is the current cluster w/o any placement fail; ",
					targetCluster)
				childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
				return c.mapScheduleGroupToClusterAndReserve(childCtx, policy, group, objsToSchedule, targetCluster, podsToSchedule)
			}
			// The new members fit only if the agent has already reported the group's reserved members.  Moving
			// the whole group on that uncertainty could needlessly evict its running members, so wait for the
			// group's reservations to expire, by which time the agent's report counts them.
			if until := c.CapacityReservations.reservedUntil(reservationKey, currentClusterName); !until.IsZero() &&
				c.newMembersFit(&cluster, newMemberPods, reservationKey) {
				klog.V(2).Infof("group %s update fits on current cluster %s only if its reserved members are reported",
					group.GetName(), currentClusterName)
				return &ReservationsPendingError{
					cluster:    currentClusterName,
					retryAfter: c.CapacityReservations.timeUntil(until) + time.Second,
				}
			}
			schedulingDecisionLog += fmt.Sprintf("Cluster %s is current but does not have enough resources for updated group; ", cluster.GetName())
			continue
		}
		nodes := availableNodesLessReservations(&cluster, c.CapacityReservations, reservationKey)
		podsToScheduleCopy := DeepCopyPodReqs(podsToSchedule)
		klog.V(4).Infof("checking if pods fit on cluster %s (single cluster)", cluster.GetName())
		if podsFit, _ := FitPodsOntoNodes(podsToScheduleCopy, nodes, false); podsFit {
			targetCluster := cluster.GetName()
			schedulingDecisionLog += fmt.Sprintf("Picked cluster %s because it has enough resources; ", targetCluster)
			childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
			return c.mapScheduleGroupToClusterAndReserve(childCtx, policy, group, objsToSchedule, targetCluster, podsToSchedule)
		} else {
			schedulingDecisionLog += fmt.Sprintf("Cluster %s skipped, does not have enough resources; ", cluster.GetName())
		}
	}

	// Try placement on available resources across multiple clusters (if option enabled). This would split a gang
	// across clusters, so a gang is left to wait for a single cluster with room.
	if len(clustersSorted) > 1 && c.MultiClusterCapacity && !c.groupNeedsWorkloadAwareScheduling(group) {
		klog.V(3).Infof("will attempt group %s placement using current capacity from multiple clusters", group.GetName())
		podsToScheduleCopy := DeepCopyPodReqs(podsToSchedule)                                // tracks remaining podReqs after each fit check
		clusterPlacedPodReqs := make(map[string]map[string]*PodRequest, len(clustersSorted)) // records podReqs fit on each target cluster
		newlyPlacedPodReqs := make(map[string][]*PodRequest, len(clustersSorted))            // podReqs placed by this decision, to reserve

		extending := singleTargetSchedule(currentClusterName)
		var refitting map[string]int32 // non-nil only when extending
		if extending {
			klog.V(3).Infof("Will attempt to extend placement on current cluster %s", currentClusterName)
			var err error
			podsToScheduleCopy, clusterPlacedPodReqs, _, err = c.getObjectsToSchedule(ctx, group, currentClusterName, true, true)
			if err != nil && !errors.As(err, &claimsErr) {
				return err
			}
			// The group's reservations are counted, but for the pod requests fit again, which would count them twice.
			refitting = make(map[string]int32, len(podsToScheduleCopy))
			for _, podReq := range podsToScheduleCopy {
				refitting[podReq.Name] += podReq.Replicas
			}
		}
		for _, cluster := range clustersSorted {
			if IsClusterInaccessibleTarget(&cluster) {
				klog.V(3).Infof(SkipInaccessibleLogMsg, cluster.GetName())
				continue
			}
			reserved := c.CapacityReservations.reservedPodReqs(cluster.GetName(), reservationKey)
			if extending {
				reserved = c.CapacityReservations.reservedPodReqsRefitting(cluster.GetName(), reservationKey, refitting)
			}
			nodes := availableNodesLess(&cluster, reserved)
			klog.V(4).Infof("checking if pods fit on cluster %s (multi-cluster)", cluster.GetName())
			podsFit, placedPodReqs := FitPodsOntoNodes(podsToScheduleCopy, nodes, true)
			if len(placedPodReqs) > 0 {
				clusterPlacedPodReqs[cluster.GetName()] = placedPodReqs
				newlyPlacedPodReqs[cluster.GetName()] = slices.Collect(maps.Values(placedPodReqs))
			}
			if podsFit {
				klog.V(3).Infof("Found multi-cluster capacity placement for group %s", group.GetName())
				targetClusters := make([]string, 0, len(clusterPlacedPodReqs))
				for key := range clusterPlacedPodReqs {
					targetClusters = append(targetClusters, key)
				}
				schedulingDecisionLog += fmt.Sprintf("Picked clusters %s because they have enough resources; ",
					strings.Join(targetClusters, ","))
				childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
				return c.mapScheduleGroupToClustersAndReserve(childCtx, group, objsToSchedule,
					clusterPlacedPodReqs, targetClusters, newlyPlacedPodReqs, refitting)
			}
		}
		schedulingDecisionLog += "Multi-cluster capacity placement skipped, not enough resources; "
	}

	if !stayOnCurrentCluster && claimsErr == nil {
		// Try placement on single autoscaled cluster (if any)
		autoscaledClusters := CheckClustersForAutoscaled(clustersSorted)
		if len(autoscaledClusters) != 0 {
			clusterAutoscaled := autoscaledClusters[0]
			if len(autoscaledClusters) > 1 && len(currentClusterName) > 0 {
				// Round-robin retry of placement on autoscaled clusters
				for ind, autoscaledCluster := range autoscaledClusters {
					if currentClusterName == autoscaledCluster {
						if ind+1 < len(autoscaledClusters) {
							clusterAutoscaled = autoscaledClusters[ind+1]
						} else {
							clusterAutoscaled = autoscaledClusters[0]
						}
						break
					}
				}
			}
			klog.Infof("schedule group %s will be scheduled on autoscaled cluster %s", group.GetName(), clusterAutoscaled)
			schedulingDecisionLog += fmt.Sprintf("Picked cluster %s because it is autoscaled; ", clusterAutoscaled)
			childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
			return c.mapScheduleGroupToClusterAndReserve(childCtx, policy, group, objsToSchedule, clusterAutoscaled, podsToSchedule)
		}

		// Try placement on single cloned cluster (if option enabled)
		if c.ClusterCreationEnabled && GetNumCreatedClusters(c.ClusterLister) < c.MaxCreatedClusters {
			klog.Infof("will attempt to place schedule group %s on cloned cluster", group.GetName())
			childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
			err := c.tryCloneAndSchedule(childCtx, policy, group, clusters, podsToSchedule, objsToSchedule)
			if err == nil {
				return nil
			}
		}
	}

	// Fallback for group updates: if no cluster has enough resources, place on the current
	// cluster as best-effort rather than failing entirely. The group is already running there,
	// and some of the new members may fit now.
	if len(groupUpdateResched) > 0 && len(placeFailResched) == 0 && len(currentClusterName) > 0 {
		schedulingDecisionLog += fmt.Sprintf(
			"Falling back to current cluster %s for group update (no cluster has enough resources); ",
			currentClusterName)
		childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
		return c.mapScheduleGroupToClusterAndReserve(childCtx, policy, group, objsToSchedule, currentClusterName, podsToSchedule)
	}

	if claimsErr != nil {
		return claimsErr
	}
	cannotFitErr := fmt.Errorf("group policy %s does not fit in any cluster; schedulingDecisionLog: %s",
		policy.GetName(), schedulingDecisionLog)
	klog.Warning(cannotFitErr)
	return &CannotFitError{err: cannotFitErr}
}

// transientTaintKeyPrefixes and transientTaintKeys identify taints that Kubernetes components add to reflect a
// node's current condition or lifecycle (not-ready, unreachable, resource pressure, cordoned, uninitialized, or
// being removed by cluster-autoscaler) rather than its configuration.
var transientTaintKeyPrefixes = []string{"node.kubernetes.io/", "node.cloudprovider.kubernetes.io/"}

var transientTaintKeys = map[string]bool{"ToBeDeletedByClusterAutoscaler": true}

func isTransientTaint(taint *corev1.Taint) bool {
	if transientTaintKeys[taint.Key] {
		return true
	}
	for _, prefix := range transientTaintKeyPrefixes {
		if strings.HasPrefix(taint.Key, prefix) {
			return true
		}
	}
	return false
}

// cloneNodeTaints returns the source cluster's node taints that a clone's nodes would inherit, dropping
// transient condition and lifecycle taints. The input map is not modified.
func cloneNodeTaints(nodeTaints map[string][]corev1.Taint) map[string][]corev1.Taint {
	result := make(map[string][]corev1.Taint, len(nodeTaints))
	for name, taints := range nodeTaints {
		kept := make([]corev1.Taint, 0, len(taints))
		for i := range taints {
			if !isTransientTaint(&taints[i]) {
				kept = append(kept, taints[i])
			}
		}
		result[name] = kept
	}
	return result
}

func (c *ScheduleGroupController) tryCloneAndSchedule(
	ctx context.Context,
	policy *policyv1alpha1.SchedulePolicy,
	group *policyv1alpha1.ScheduleGroup,
	clusters *v1alpha1.ClusterList,
	podsToSchedule []*PodRequest,
	objsToSchedule []*unstructured.Unstructured,
) error {
	schedulingDecisionLog := ""
	if v := ctx.Value(SchedulingLogCtxKey(group.GetName())); v != nil {
		schedulingDecisionLog = v.(string)
	}
	schedulingDecisionLog += "Cluster creation enabled, attempting to clone one of the clusters; "
	for _, cluster := range clusters.Items {
		if IsClusterInaccessibleTarget(&cluster) {
			klog.V(3).Infof(SkipInaccessibleLogMsg, cluster.GetName())
			continue
		}
		// Clones inherit the source cluster's node labels and taints, so honor them when checking fit.
		// This is an approximation: Nova can't know which labels are node- or cluster-specific (e.g.
		// kubernetes.io/hostname), so a workload pinned to such a label may pass here but not fit the clone.
		// Taints reflecting the source nodes' current condition (not-ready, pressure, autoscaler scale-down)
		// won't be on the clone's fresh nodes, so they are dropped rather than counted against fit.
		// The available slices are cloned since fitting consumes from them, which must not change the cluster's
		// status (shared with the informer cache) or the capacity slices.
		nodes := Transform(cluster.Status.CapacityResources, cloneNodeTaints(cluster.Status.NodeTaints),
			cluster.Status.NodeLabels, cloneNodeSlicesSpecs(cluster.Status.CapacityResourceSlicesSpecs),
			cluster.Status.CapacityResourceSlicesSpecs)
		podsToScheduleCopy := DeepCopyPodReqs(podsToSchedule)
		klog.V(4).Infof("checking if pods fit on cluster %s (clone)", cluster.GetName())
		if podsFit, _ := FitPodsOntoNodes(podsToScheduleCopy, nodes, false); podsFit {
			targetCluster := GetCloneClusterName(cluster)
			if targetCluster == EmptyClusterName {
				continue
			}
			err := CloneCluster(ctx, c.Client, targetCluster, cluster)
			if err != nil {
				return err
			}
			schedulingDecisionLog += fmt.Sprintf("Created cluster %s clone: %s;", cluster.GetName(), targetCluster)
			childCtx := context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), schedulingDecisionLog)
			// The clone's reported availability is copied from its source, so reserve against it too.
			return c.mapScheduleGroupToClusterAndReserve(childCtx, policy, group, objsToSchedule, targetCluster, podsToSchedule)
		}
	}
	return nil
}

// Return the sorted objects to be scheduled in objsToSchedule and (optionally) the pods to be scheduled in podsToSchedule.
// If includePods=false, neither podsToSchedule nor clusterPlacedReqs is returned.
// If includePods=true & currentClusterName !empty, set available and desired Ray worker replicas to those in ray cluster status field.
// If includePods=true & returnPlacedReqs=true, return placed head and worker pods in clusterPlacedPodReqs and the rest in podRequests.
// If includePods=true, an error is returned, along with the other results, if pods' DRA claims couldn't be fetched
// (see claimFetcher.populate).
func (c *ScheduleGroupController) getObjectsToSchedule(
	ctx context.Context,
	group *policyv1alpha1.ScheduleGroup,
	currentClusterName string,
	includePods bool,
	returnPlacedReqs bool,
) (
	podsToSchedule []*PodRequest, clusterPlacedPodReqs map[string]map[string]*PodRequest,
	objsToSchedule []*unstructured.Unstructured, err error,
) {
	clusterPlacedPodReqs = make(map[string]map[string]*PodRequest, len(group.ObjectRefs))
	for i := len(group.ObjectRefs) - 1; i >= 0; i-- {
		objRef := group.ObjectRefs[i]

		obj, gvk, err := c.getObjFromObjRef(objRef)
		if err != nil {
			klog.Warningf("cannot get (%s): %s removing", objRef.NamespacedName, err)
			group.ObjectRefs = append(group.ObjectRefs[:i], group.ObjectRefs[i+1:]...)
			continue
		}
		if includePods {
			podRequests, clusterPlacedReqs := GetPodRequestsFromObject(ctx, obj, gvk, currentClusterName, returnPlacedReqs)
			if len(podRequests) > 0 {
				podsToSchedule = append(podsToSchedule, podRequests...)
			}
			if len(clusterPlacedReqs) > 0 {
				maps.Copy(clusterPlacedPodReqs, clusterPlacedReqs)
			}
		}
		objsToSchedule = append(objsToSchedule, obj)
	}
	if includePods {
		err = c.populateClaims(ctx, podsToSchedule)
	}
	return podsToSchedule, clusterPlacedPodReqs, sortObjectsToSchedule(objsToSchedule), err
}

func (c *ScheduleGroupController) getObjFromObjRef(objRef policyv1alpha1.ObjectRef) (*unstructured.Unstructured, schema.GroupVersionKind, error) {
	gvk := schema.GroupVersionKind{
		Kind:    objRef.Kind,
		Group:   objRef.Group,
		Version: objRef.Version,
	}
	obj := newEmptyUnstructured(gvk)
	err := c.Client.Get(c.Context, types.NamespacedName{
		Namespace: objRef.Namespace,
		Name:      objRef.Name,
	}, obj)
	if err != nil {
		return nil, gvk, err
	}
	return obj, gvk, nil
}

func (c *ScheduleGroupController) markScheduleGroupAsScheduled(group *policyv1alpha1.ScheduleGroup, clusterName string) error {
	freshGroup := &policyv1alpha1.ScheduleGroup{}
	if err := c.Client.Get(
		c.Context, types.NamespacedName{Namespace: group.GetNamespace(), Name: group.GetName()},
		freshGroup); err != nil {
		return err
	}
	freshGroup.Scheduled = true
	freshGroup.LastStatusUpdate = metav1.NewTime(time.Now())
	groupLabels := freshGroup.GetLabels()
	if groupLabels == nil {
		groupLabels = make(map[string]string, 1)
	} else {
		klog.V(3).Infof("Remove any reschedule keys from schedule group %s/%s labels", group.GetNamespace(), group.GetName())
		delete(groupLabels, PlacementFailRescheduleKey)
		delete(groupLabels, GroupUpdateRescheduleKey)
	}
	if strings.Contains(clusterName, ",") {
		clusterName = SpreadOntoMultiple
	}
	groupLabels[TargetClusterLabelKey] = clusterName
	freshGroup.SetLabels(groupLabels)
	return c.Client.Update(c.Context, freshGroup)
}

func (c *ScheduleGroupController) updateObjectWithClusterLabel(clusterName string, obj *unstructured.Unstructured) {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		err := c.Client.Get(c.Context, types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()}, obj)
		if err != nil {
			return err
		}
		labeled := addTargetClusterLabelToObject(clusterName, obj)
		return c.Client.Update(c.Context, labeled)
	})

	if err != nil {
		klog.Errorf("failed to update object %s with target cluster info: %v", obj.GetName(), err)
	}
}

func (c *ScheduleGroupController) updateObjectWithSpreadClustersAnnotation(
	clusters string, obj *unstructured.Unstructured, overrides string, addAnnotationToPodSpecs bool,
) {
	if clusters == "" {
		klog.V(4).Infof(
			"empty clusters, so setting annotation %s skipped for %s/%s",
			SpreadAcrossAnnotation, obj.GetNamespace(), obj.GetName(),
		)
	}

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		err := c.Client.Get(c.Context, types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()}, obj)
		if err != nil {
			return err
		}
		annotations := maps.Clone(obj.GetAnnotations())
		if annotations == nil {
			annotations = make(map[string]string, 2)
		}
		if annotations[SpreadAcrossAnnotation] == clusters && annotations[SpreadPerClusterOverrides] == overrides {
			return nil
		}

		klog.V(4).Infof(
			"setting %s:%s annotation to %s/%s",
			SpreadAcrossAnnotation, clusters, obj.GetNamespace(), obj.GetName(),
		)
		annotations[SpreadAcrossAnnotation] = clusters
		if overrides != EmptyOverrides {
			annotations[SpreadPerClusterOverrides] = overrides
		}

		// Shallow-clone just the top-level map and the metadata map
		clonedObj := maps.Clone(obj.Object)
		if meta, ok := clonedObj["metadata"].(map[string]interface{}); ok {
			clonedObj["metadata"] = maps.Clone(meta)
		}
		updated := &unstructured.Unstructured{Object: clonedObj}
		updated.SetAnnotations(annotations)
		if addAnnotationToPodSpecs {
			updated = AddAnnotationToPodSpecs(updated, updated.GroupVersionKind(), SpreadAcrossAnnotation, clusters)
		}
		return c.Client.Update(c.Context, updated)
	})

	if err != nil {
		klog.Errorf("failed to update object %s with target cluster info: %v", obj.GetName(), err)
	}
}

func (c *ScheduleGroupController) WithControllerManager(mgr controllerruntime.Manager) error {
	return controllerruntime.NewControllerManagedBy(mgr).
		For(&policyv1alpha1.ScheduleGroup{}).
		WithEventFilter(predicate.ResourceVersionChangedPredicate{}).
		WithEventFilter(isGroupPolicyPredicate()).
		Complete(c)
}

// listPossibleClusters returns a list of clusters as specified by the provided policy's
// clusterSelector, orderedClusterSelector
// If JIT feature is enables and 0 clusters are chosen the cluster selectors, then a new cluster
// creating is invoked here.
//
// The returned objects point into the shared informer cache: treat them as
// read-only and DeepCopy before any mutation, or the cache gets corrupted.
func listPossibleClusters(
	ctx context.Context,
	c client.Client,
	policy *policyv1alpha1.SchedulePolicy,
	canCreateCluster bool,
	clusterLister clusterlisterv1alpha1.ClusterLister,
) (clusters []*v1alpha1.Cluster, err error) {

	clusters, err = orderClustersByPriority(ctx, policy, clusterLister)
	if err != nil {
		klog.Errorf("error ordering clusters by priority, err: %s", err)
		return []*v1alpha1.Cluster{}, err
	}

	// If none of the clusters in the fleet match with the expected label and JIT cluster creation is enabled
	if len(clusters) == 0 && canCreateCluster {

		clusterSelector, err := policy.GetClusterSelector()
		if err != nil {
			return nil, err
		}
		targetCluster, found := clusterSelector.RequiresExactMatch("kubernetes.io/metadata.name")
		if found {
			klog.V(4).Infof("no clusters match target name selector %s; will clone to satisfy", targetCluster)
			cloneCandidates, err := clusterLister.List(labels.Everything()) // Assumes name match is only selector
			if err != nil {
				klog.V(4).Infof("error due to...%s", err)
				return []*v1alpha1.Cluster{}, err
			}
			for _, cachedCloneCand := range cloneCandidates {
				if IsClusterInaccessibleTarget(cachedCloneCand) {
					klog.V(3).Infof(SkipInaccessibleLogMsg, cachedCloneCand.GetName())
					continue
				}
				cloneCand := cachedCloneCand.DeepCopy()
				err := CloneCluster(ctx, c, targetCluster, *cloneCand)
				if err != nil {
					klog.V(3).Infof("skipping cluster %s: cloneCluster got error %v", cloneCand.GetName(), err)
					continue
				}

				clusterSelector, err := policy.GetClusterSelector()
				if err != nil {
					return nil, err
				}
				afterCloneClusters := &v1alpha1.ClusterList{}
				err = c.List(ctx, afterCloneClusters, &client.ListOptions{LabelSelector: clusterSelector}) // update clusters list
				if err != nil {
					return []*v1alpha1.Cluster{}, err
				}

				if len(afterCloneClusters.Items) > 0 {
					clusters = ConvertClusterListToPointerSlice(afterCloneClusters)
					break
				}
			}
		}
	}

	return clusters, nil

}

// orderClustersByPriority processes the given policy and returns a list of clusters
// ordered by priority if it has the orderedClusterSelector field. If it only has the
// clusterSelector field, it returns the list of all clusters matching the labels and
// expressions under clusterSelector
// if it has neither the clusterSelector or the orderedClusterSelector fields, then a list
// of all workload clusters are returned.
//
// The returned objects point into the shared informer cache: treat them as
// read-only and DeepCopy before any mutation, or the cache gets corrupted.
func orderClustersByPriority(ctx context.Context,
	policy *policyv1alpha1.SchedulePolicy,
	clusterLister clusterlisterv1alpha1.ClusterLister,
) (clusters []*v1alpha1.Cluster, err error) {

	var expOperatorSuitableForFillAndSpill bool
	clusters = []*v1alpha1.Cluster{}
	klog.V(6).Infof("In Schedule Policy: %s ; Length of MatchExpressions is %v", policy.GetName(),
		len(policy.Spec.ClusterSelector.MatchExpressions))

	var fillAndSpillExp metav1.LabelSelectorRequirement

	// handle OrderedClusterSelector if it exists in the SchedulePolicy
	if len(policy.Spec.OrderedClusterSelector.MatchExpressions) == 1 {

		// if MatchExpression exists, save clusters corresponding to each expression in the given order
		// for each expression for e.g. "{name In cloud-us-west-1 or datacenter-oregon-2}" find the list
		// of clusters append to a list of clusters
		fillAndSpillExp = policy.Spec.OrderedClusterSelector.MatchExpressions[0]
		klog.V(6).Infof("MatchExpression in orderedClusterSelector in policy[%s]: %s", policy.GetName(), fillAndSpillExp.String())

		// Only consider expressions using the Operator "In" since other operators are not applicable.
		// DoesNotExists or NotIn are exclude lists, so "ordering" by priority would not apply
		// List of possible operators: https://pkg.go.dev/k8s.io/apimachinery/pkg/apis/meta/v1#LabelSelectorOperator

		if fillAndSpillExp.Operator == metav1.LabelSelectorOpIn {
			klog.V(6).Infof("Operator is %s, so fill and spill is applicable", fillAndSpillExp.Operator)
			expOperatorSuitableForFillAndSpill = true
		} else {
			klog.Errorf("Operator is not IN for orderedClusterSelector, so fill and spill is not applicable")

			// Ideally we would not get here since policy validation will have rejected this policy
			return nil, fmt.Errorf("operator is not IN for orderedClusterSelector, so fill and spill is not applicable")
		}
	}

	if expOperatorSuitableForFillAndSpill {
		klog.V(5).Infof("Fill and spill processing for policy, %s", policy.GetName())
		key := fillAndSpillExp.Key

		// For each value in the MatchExpression, filter and find the list of clusters
		values := fillAndSpillExp.Values

		// For the matchExpression, loop through values to create ordered list of cluster
		// This is necessary otherwise, clusters will always be returned in alphabetical ordering
		for j, value := range values {

			klog.V(4).Infof("Fill and spill processing of policy [%s] - MatchExpression Value #[%d] in clusterSelector [Value]: %s", policy.GetName(), j, value)

			// Define a label selector using each MatchExpression
			labelSelector := metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{
						Key:      key,
						Operator: fillAndSpillExp.Operator,
						Values:   []string{value},
					},
				},
			}
			ls, err := metav1.LabelSelectorAsSelector(&labelSelector)
			if err != nil {
				klog.Errorf("error converting LabelSelector labels.Selector, err: %s", err)
				return []*v1alpha1.Cluster{}, err
			}
			klog.V(5).Infof("Label Selector of policy [%s] for Value #[%d]: [key:%s and value:%s] in MatchExpression with Operator In: %s",
				policy.GetName(), j, key, value, ls)

			clustersMatchingValue, err := clusterLister.List(ls)
			if err != nil {
				klog.Errorf("error getting list of clusters, err: %s", err)
				return []*v1alpha1.Cluster{}, err
			}

			clusterNames := ClusterNamesFromSlice(clustersMatchingValue)
			// append each value match to final cluster list
			klog.V(5).Infof("Cluster list of policy [%s] for Value #[%d]: [key:%s and value:%s] in MatchExpression with Operator In: %s",
				policy.GetName(), j, key, value, clusterNames)
			clusters = append(clusters, clustersMatchingValue...)
		}

		clusterNames := ClusterNamesFromSlice(clusters)
		klog.V(4).Infof("Fill and spill processing, Final list of clusters for policy [%s]: %s",
			policy.GetName(),
			clusterNames)

		return clusters, nil
	}

	// handle clusterSelector if it exists in the SchedulePolicy
	if len(policy.Spec.ClusterSelector.MatchExpressions) != 0 ||
		len(policy.Spec.ClusterSelector.MatchLabels) != 0 {

		klog.V(4).Infof("ClusterSelector exists in policy, %s"+
			"so using all Labels and Expressions in it", policy.GetName())

		clusterSelector, cerr := policy.GetClusterSelector()
		if cerr != nil {
			return []*v1alpha1.Cluster{}, cerr
		}

		clusters, err := clusterLister.List(clusterSelector)
		if err != nil {
			klog.Errorf("error listing clusters for policy: %s, err: %s", policy.GetName(), err)
			return []*v1alpha1.Cluster{}, err
		}

		clusterNames := ClusterNamesFromSlice(clusters)
		klog.V(4).Infof("Final list of clusters for policy [%s]: %s",
			policy.GetName(),
			clusterNames)
		return clusters, nil
	}

	// Handling the case when the SchedulePolicy has neither clusterSelector nor orderedClusterSelector
	// We return the list of all clusters connect to the Nova CP
	emptySelector := labels.NewSelector()
	allClusters, err := clusterLister.List(emptySelector)
	if err != nil {
		klog.Errorf("error listing all clusters for policy: %s, err: %s", policy.GetName(), err)
		return []*v1alpha1.Cluster{}, err
	}

	return allClusters, nil
}

func isGroupPolicyPredicate() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc: func(event event.CreateEvent) bool {
			return true
		},
		UpdateFunc: func(event event.UpdateEvent) bool {
			oldGroup := event.ObjectOld.(*policyv1alpha1.ScheduleGroup)
			newGroup := event.ObjectNew.(*policyv1alpha1.ScheduleGroup)

			if reSchedulingTriggered(oldGroup, newGroup) {
				klog.Infof("rescheduling in group policy %s triggered", newGroup.GetName())
				return true
			}

			if !objectRefsSliceEqual(oldGroup.ObjectRefs, newGroup.ObjectRefs) {
				klog.Infof("object refs updated in group policy %s", newGroup.GetName())
				return true
			}
			return false
		},
		DeleteFunc: func(event event.DeleteEvent) bool {
			// Reconcile releases a deleted group's capacity reservations.
			return true
		},
	}
}

func reSchedulingTriggered(old, new *policyv1alpha1.ScheduleGroup) bool {
	wasScheduledButNotAnymore := old.Scheduled && !new.Scheduled
	wasntScheduledAndItIsnt := (!new.Scheduled && !old.Scheduled) && new.LastStatusUpdate != old.LastStatusUpdate
	return wasScheduledButNotAnymore || wasntScheduledAndItIsnt
}

func GroupHasObjectRefAlready(group *policyv1alpha1.ScheduleGroup, objRef policyv1alpha1.ObjectRef) bool {
	for _, o := range group.ObjectRefs {
		if ObjRefsEqualExcludeVersion(o, objRef) {
			return true
		}
	}
	return false
}

func ObjRefsEqual(o1, o2 policyv1alpha1.ObjectRef) bool {
	return o1.Name == o2.Name &&
		o1.Namespace == o2.Namespace &&
		o1.Group == o2.Group &&
		o1.Kind == o2.Kind &&
		o1.Version == o2.Version
}

func objectRefsSliceEqual(a, b []policyv1alpha1.ObjectRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !ObjRefsEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func ObjRefsEqualExcludeVersion(o1, o2 policyv1alpha1.ObjectRef) bool {
	if o1.Name == o2.Name && o1.Namespace == o2.Namespace && o1.Group == o2.Group && o1.Kind == o2.Kind {
		return true
	}
	klog.V(4).Infof("o1.Name=%v,o2.Name=%v; o1.Namespace=%v,o2.Namespace=%v, o1.Group=%v,o2.Group=%v, o1.Kind=%v,o2.Kind=%v",
		o1.Name, o2.Name, o1.Namespace, o2.Namespace, o1.Group, o2.Group, o1.Kind, o2.Kind)
	return false
}

func ConvertClusterSliceToPointerList(clusterSlice []*v1alpha1.Cluster) *v1alpha1.ClusterList {
	clusterList := &v1alpha1.ClusterList{
		TypeMeta: metav1.TypeMeta{
			Kind:       "ClusterList",
			APIVersion: "cluster.elotl.co/v1alpha1",
		},
	}

	clusterList.Items = make([]v1alpha1.Cluster, len(clusterSlice))

	for i, cl := range clusterSlice {
		if cl != nil {
			clusterList.Items[i] = *cl.DeepCopy()
		}
	}

	return clusterList
}

func ConvertClusterListToPointerSlice(clusterList *v1alpha1.ClusterList) []*v1alpha1.Cluster {
	if clusterList == nil {
		return []*v1alpha1.Cluster{}
	}

	clusterSlice := make([]*v1alpha1.Cluster, len(clusterList.Items))

	for i := range clusterList.Items {
		clusterSlice[i] = clusterList.Items[i].DeepCopy()
	}

	return clusterSlice
}

func ClusterNamesFromSlice(clusters []*v1alpha1.Cluster) []string {
	clusterNames := make([]string, len(clusters))
	for i, cluster := range clusters {
		clusterNames[i] = cluster.Name
	}
	return clusterNames
}
