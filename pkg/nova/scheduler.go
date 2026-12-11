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
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	corev1 "k8s.io/api/core/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/events"

	v1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apiextensionsinformers "k8s.io/apiextensions-apiserver/pkg/client/informers/externalversions"
	"k8s.io/client-go/util/retry"

	"k8s.io/apimachinery/pkg/types"

	"k8s.io/client-go/discovery"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	"github.com/elotl-nova/elotl-nova/pkg/generated/informers/externalversions"
	policylisters "github.com/elotl-nova/elotl-nova/pkg/generated/listers/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
	"github.com/elotl-nova/elotl-nova/pkg/nova/scheduler"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// KubernetesReservedNSPrefix is the prefix of namespace which reserved by Kubernetes system, such as:
	// - kube-system
	// - kube-public
	// - kube-node-lease
	KubernetesReservedNSPrefix = "kube-"
	ClusterAnnotationKey       = "nova.elotl.co/cluster"
	SchedulerResyncTimeout     = 3 * time.Minute // Supports retry of failed placement
	OneCRDVersion              = 1
	AllCRDVersions             = 0
)

// parsedSelectorCache caches parsed label selectors to avoid repeated regex compilation.
// Grows to a few entries; no eviction needed.
var parsedSelectorCache sync.Map // map[string]labels.Selector

// parsedSelectorCacheKey produces a deterministic key from a LabelSelector.
// Allocation only occurs on cache misses.
func parsedSelectorCacheKey(ls *metav1.LabelSelector) string {
	// labels.FormatLabels sorts keys, giving a deterministic string for MatchLabels.
	// MatchExpressions is a slice so %v iteration order is already deterministic.
	return labels.FormatLabels(ls.MatchLabels) + ":" + fmt.Sprintf("%v", ls.MatchExpressions)
}

// cachedLabelSelectorAsSelector returns a cached parsed selector for the given
// LabelSelector, compiling it only on the first encounter.
func cachedLabelSelectorAsSelector(ls *metav1.LabelSelector) (labels.Selector, error) {
	key := parsedSelectorCacheKey(ls)
	if cached, ok := parsedSelectorCache.Load(key); ok {
		return cached.(labels.Selector), nil
	}
	s, err := metav1.LabelSelectorAsSelector(ls)
	if err != nil {
		return nil, err
	}
	actual, _ := parsedSelectorCache.LoadOrStore(key, s)
	return actual.(labels.Selector), nil
}

func matchWithLabelSelectors(
	labelsSet *labels.Set,
	selectors []metav1.LabelSelector,
) (bool, error) {
	for i := range selectors {
		s, err := cachedLabelSelectorAsSelector(&selectors[i])
		if err != nil {
			return false, fmt.Errorf(
				"unable to parse label selector %s: %s", selectors[i], err)
		} else if s.Matches(labelsSet) {
			return true, nil
		}
	}
	return false, nil
}

type Scheduler struct {
	client.Client // used to operate Cluster resources.
	DynamicClient dynamic.Interface
	// BE CAREFUL WITH DISCOVERY CLIENT CALLS
	// AS THEY MAY LEAD TO CLIENT SIDE THROTTLING.
	// e.g. DynamicClient.ServerPreferredResources()
	// tries to discover all kinds of k8s resources
	DiscoverClient     discovery.DiscoveryInterface
	ScheduleReconciler *ScheduleReconciler

	schedulePolicyLister  policylisters.SchedulePolicyLister
	NovaClient            elotlclientset.Interface
	policyInformerFactory externalversions.SharedInformerFactory

	informerFactory dynamicinformer.DynamicSharedInformerFactory
	// servedOptionalGVRs holds the OptionalWatchedGVRs the API server served when the scheduler started.
	servedOptionalGVRs []schema.GroupVersionResource
	// WorkloadAwareScheduling makes Start wait for the API server to serve the Workload-Aware Scheduling APIs
	// (OptionalWatchedGVRs), which it is configured to serve, rather than watch only those it serves at that moment.
	WorkloadAwareScheduling bool
	// ApiextensionsClient is used to create the typed CRD informer in Start.
	// It is nil in unit tests that don't exercise CRD watching.
	ApiextensionsClient apiextensionsclientset.Interface
	crdInformerFactory  apiextensionsinformers.SharedInformerFactory
	eventHandler        cache.ResourceEventHandler
	context             context.Context
	EventRecorder       events.EventRecorder

	ConfigManager *scheduler.SchedulerConfigManager

	NamespaceLister corelisters.NamespaceLister
}

func (s *Scheduler) reportPlaceObjectEvent(
	policy *policyv1alpha1.SchedulePolicy,
	unstr *unstructured.Unstructured,
	targetCluster string,
) {
	if policy != nil {
		if targetCluster == EmptyClusterName {
			s.EventRecorder.Eventf(
				unstr,
				nil,
				corev1.EventTypeNormal,
				EventReasonSchedulePolicyMatched,
				"schedule",
				"schedule policy %s will be used to determine target cluster for scheduling obj %s",
				policy.GetName(), unstr.GetName(),
			)
		} else {
			s.EventRecorder.Eventf(
				unstr,
				nil,
				corev1.EventTypeNormal,
				EventReasonSchedulePolicyMatched,
				"schedule",
				"schedule policy %s was used to determine target cluster %s for scheduling obj %s",
				policy.GetName(), targetCluster, unstr.GetName(),
			)
		}
	}
}

func (s *Scheduler) placeObject(obj interface{}, onUpdate bool) {
	if !shouldSkipSchedulingFromConfig(obj, s.ConfigManager) {
		runtimeObj := obj.(runtime.Object)
		unstr, _ := toUnstructured(runtimeObj)
		if unstr == nil {
			klog.Errorf("got nil object for placement")
			return
		}

		if spreadTargetClusters, ok := unstr.GetAnnotations()[SpreadAcrossAnnotation]; ok {
			klog.Infof("obj %s/%s has spread annotation %s, spreading onto clusters...", unstr.GetKind(), unstr.GetName(), spreadTargetClusters)
			s.spreadOntoClusters(unstr, spreadTargetClusters, false, nil)
			return
		}

		policies, err := s.listSchedulePolicies(unstr)
		if err != nil {
			klog.Errorf("failed to list schedule policies: %v", err)
			return
		}
		targetCluster, policy := s.ScheduleReconciler.FindTargetCluster(unstr, policies, false)
		if targetCluster == EmptyClusterName && policy == nil {
			klog.V(4).Infof("skipping obj, %s, for which target cluster couldn't be determined or doesn't"+
				" have a matching policy", unstr.GetName())
			return
		}
		if targetCluster == SpreadOntoMultiple {
			klog.V(4).Infof("skipping obj, %s, for which target cluster is spread-onto-multiple but object doesn't"+
				" yet have SpreadAcrossAnnotation", unstr.GetName())
			return
		}
		if onUpdate {
			klog.Infof("obj %s %s/%s has no target cluster assigned, retrying placement on update path",
				unstr.GetKind(), unstr.GetNamespace(), unstr.GetName())
		}
		if targetCluster != EmptyClusterName {

			klog.Infof("Determined target cluster: %s for obj, %s.", targetCluster, unstr.GetName())
			err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				u := newEmptyUnstructured(unstr.GroupVersionKind())
				err := s.Get(s.context, types.NamespacedName{Namespace: unstr.GetNamespace(), Name: unstr.GetName()}, u)
				if err != nil {
					return err
				}
				u = addTargetClusterLabelToObject(targetCluster, u)
				return s.Update(s.context, u)
			})
			if err != nil {
				klog.Errorf("failed to update object with target cluster label, err: %v", err)
			} else {
				klog.Infof("Target cluster: %s label updated for obj, %s", targetCluster, unstr.GetName())
			}
		}
		s.reportPlaceObjectEvent(policy, unstr, targetCluster)
		if err := s.ScheduleReconciler.ReconcileSchedule(s.context, unstr, false, targetCluster, policy); err != nil {
			klog.Errorf("failed to create/update/delete Schedule ConfigMap for obj, %s, err: %v", unstr.GetName(), err)
		}
	}
}

func (s *Scheduler) OnAdd(obj interface{}) {
	s.placeObject(obj, false)
}

func (s *Scheduler) getObjectUnstructured(obj interface{}) *unstructured.Unstructured {
	runtimeObject, ok := obj.(runtime.Object)
	if !ok {
		return nil
	}
	u, err := toUnstructured(runtimeObject)
	if err != nil {
		return nil
	}
	return u
}

// getObjectTargetCluster returns an empty string if there’s no target cluster annotation
func (s *Scheduler) getObjectTargetCluster(u *unstructured.Unstructured) string {
	if u == nil {
		return EmptyClusterName
	}
	policies, err := s.listSchedulePolicies(u)
	if err != nil {
		klog.Errorf("failed to list schedule policies: %v", err)
	}
	// If the key isn't present this will return an empty string
	cluster, _ := s.ScheduleReconciler.FindTargetCluster(u, policies, true)
	return cluster
}

func (s *Scheduler) OnUpdate(oldObj, newObj interface{}) {
	// TODO: retry on retryable errors

	oldUnstr := s.getObjectUnstructured(oldObj)
	newUnstr := s.getObjectUnstructured(newObj)
	updatedByScheduler, needsSettingByScheduler := wasTargetClusterLabelUpdatedByScheduler(oldUnstr, newUnstr)
	if updatedByScheduler {
		return
	}
	// Object has not yet been placed by scheduler; retry placement on any update, including periodic resync,
	// in case cluster conditions have changed to allow placement.
	if needsSettingByScheduler {
		s.placeObject(newObj, true)
		return
	}

	oldClusterName := s.getObjectTargetCluster(oldUnstr)
	newClusterName := s.getObjectTargetCluster(newUnstr)

	_, hasSpreadAnnotation := newUnstr.GetAnnotations()[SpreadAcrossAnnotation]

	if oldClusterName != EmptyClusterName &&
		newClusterName != EmptyClusterName &&
		oldClusterName != newClusterName && !hasSpreadAnnotation {
		// If the target cluster has changed delete the object from the old cluster
		// and add it to the new cluster.
		s.OnDelete(oldObj)
		s.OnAdd(newObj)
		return
	}

	if oldUnstr.GetGeneration() != newUnstr.GetGeneration() ||
		!maps.Equal(oldUnstr.GetLabels(), newUnstr.GetLabels()) ||
		!maps.Equal(oldUnstr.GetAnnotations(), newUnstr.GetAnnotations()) ||
		(oldUnstr.GetGeneration() == 0 && newUnstr.GetGeneration() == 0 && oldUnstr.GetResourceVersion() != newUnstr.GetResourceVersion() && oldUnstr.GetKind() != "Pod") {
		// if object spec, annotations or labels changed, reconcile what changed.
		// additionally for objects without .generation (no .spec and .status) like ConfigMap
		// check if resource version changed to detect change in Data field

		if hasSpreadAnnotation {
			s.handleSpreadDeletionIfNeeded(oldObj, newObj)
		}
		s.OnAdd(newObj)
	}
}

func (s *Scheduler) OnDelete(obj interface{}) {
	// TODO: retry on retryable errors, possibly need to add a queueing
	if !shouldSkipSchedulingFromConfig(obj, s.ConfigManager) {
		runtimeObj := obj.(runtime.Object)
		unstr, err := toUnstructured(runtimeObj)
		if err != nil {
			klog.Errorf("failed to decode object: %v", err)
			return
		}

		policies, err := s.listSchedulePolicies(unstr)
		if err != nil {
			klog.Errorf("failed to list schedule policies: %v", err)
			return
		}

		if spreadTargetClusters, ok := unstr.GetAnnotations()[SpreadAcrossAnnotation]; ok {
			// Get policy to allow deletion of object from schedule group associated w/policy.
			policy := GetPolicy(unstr, policies)
			s.spreadOntoClusters(unstr, spreadTargetClusters, true, policy)
			return
		}

		targetCluster, policy := s.ScheduleReconciler.FindTargetCluster(unstr, policies, true)

		if policy != nil && policy.GroupingEnabled() {
			// we need to remove objRefs to it from schedule policy
			if err := retry.RetryOnConflict(ScheduleGroupRetry, func() error {
				return deleteObjectRef(s.context, s.Client, policy, unstr)
			}); err != nil {
				klog.Infof("cannot delete objRef %s from schedulepolicy %s: %s", unstr.GetName(), policy.GetName(), err)
			}

			if targetCluster == EmptyClusterName && policy.MatchesAllClusters() {
				// this happens when the group policy does not have single cluster assignment,
				// but we need to know target cluster, to know where is the schedule we need to delete.
				// in this case, let's get target cluster from target cluster label on object.
				targetCluster, _ = getTargetClusterLabel(unstr)
			}
		}

		// if we couldn't find a matching schedule policy or target cluster, then try to get target cluster from object
		if targetCluster == EmptyClusterName && policy == nil {
			var found bool
			targetCluster, found = getTargetClusterLabel(unstr)

			// if we can find neither target cluster nor schedule policy, skip deleting this object
			if !found {
				return
			}
		}
		if err := s.ScheduleReconciler.ReconcileSchedule(s.context, unstr, true, targetCluster, policy); err != nil {
			klog.Errorf("failed to handle event: %v", err)
		}
	}
}

// Start implements Controller Manager's Runnable interface, so that scheduler can be managed by controller manager
func (s *Scheduler) Start(ctx context.Context) error {
	klog.Infof("Starting scheduler")

	s.eventHandler = cache.ResourceEventHandlerFuncs{
		AddFunc:    s.OnAdd,
		UpdateFunc: s.OnUpdate,
		DeleteFunc: s.OnDelete,
	}

	s.context = ctx

	s.informerFactory = dynamicinformer.NewFilteredDynamicSharedInformerFactory(s.DynamicClient, SchedulerResyncTimeout, metav1.NamespaceAll, nil)

	if s.schedulePolicyLister == nil {
		if s.NovaClient == nil {
			return fmt.Errorf("scheduler: NovaClient must be set when schedulePolicyLister is not pre-wired")
		}
		if s.policyInformerFactory == nil {
			s.policyInformerFactory = externalversions.NewSharedInformerFactory(s.NovaClient, SchedulerResyncTimeout)
		}
		s.schedulePolicyLister = s.policyInformerFactory.Policy().V1alpha1().SchedulePolicies().Lister()
		if err := s.startPolicyInformer(ctx); err != nil {
			return err
		}
	}

	if err := s.addWatchedGVRInformers(ctx); err != nil {
		return err
	}

	if s.ApiextensionsClient != nil {
		s.crdInformerFactory = apiextensionsinformers.NewSharedInformerFactory(s.ApiextensionsClient, SchedulerResyncTimeout)
		if err := s.addCrdResourceEventHandler(); err != nil {
			return err
		}
		// crdInformerFactory must start after addCrdResourceEventHandler; SharedInformerFactory.Start only launches existing informers.
		s.crdInformerFactory.Start(ctx.Done())
	}

	s.informerFactory.Start(s.context)
	if err := s.ensureStatusMergesNamespace(); err != nil {
		return err
	}
	// this is to force start of reflector for SchedulePolicy for s.Client (not dynamic one)
	policyList := &policyv1alpha1.SchedulePolicyList{}
	if err := s.List(ctx, policyList); err != nil {
		klog.Warning(err)
	}
	s.informerFactory.WaitForCacheSync(s.context.Done())

	<-s.context.Done()
	klog.Infof("Stopped scheduler")
	return nil
}

// addWatchedGVRInformers adds informers for WatchedGVRs and for the OptionalWatchedGVRs the API server serves.
// The served set is read once, so a kind enabled on the API server later is picked up on scheduler restart. With
// WorkloadAwareScheduling, it first waits for the API server to serve all of them.
func (s *Scheduler) addWatchedGVRInformers(ctx context.Context) error {
	var served []schema.GroupVersionResource
	var err error
	if s.WorkloadAwareScheduling {
		served, err = waitForOptionalWatchedGVRs(ctx, s.DiscoverClient)
	} else {
		served, err = servedOptionalWatchedGVRs(s.DiscoverClient)
	}
	if err != nil {
		return err
	}
	s.servedOptionalGVRs = served
	klog.Infof("watching optional resources served by this API server: %v", served)

	for _, watchedGVR := range slices.Concat(WatchedGVRs, s.servedOptionalGVRs) {
		informer, _ := s.informerFactory.ForResource(watchedGVR)
		if informer == nil {
			return fmt.Errorf("nil watchedGVR informer at startup")
		}
		if _, err := informer.Informer().AddEventHandler(s.eventHandler); err != nil {
			return err
		}
	}
	return nil
}

// crdWithTypeMeta returns a DeepCopy with TypeMeta populated.
// Informers strip it; toUnstructured needs it for apiVersion/kind.
func crdWithTypeMeta(crd *v1.CustomResourceDefinition) *v1.CustomResourceDefinition {
	c := crd.DeepCopy()
	c.TypeMeta = metav1.TypeMeta{
		Kind:       "CustomResourceDefinition",
		APIVersion: "apiextensions.k8s.io/v1",
	}
	return c
}

// crdSpecChanged returns true when the CRD's spec-affecting fields differ
// (group, versions, established state, missing informers).
func (s *Scheduler) crdSpecChanged(oldCrd, newCrd *v1.CustomResourceDefinition) bool {
	if oldCrd.Spec.Group != newCrd.Spec.Group {
		return true
	}
	if !versionListsEqual(oldCrd.Spec.Versions, newCrd.Spec.Versions) {
		return true
	}
	// CRD just became established — may expose new GVRs.
	if !isCRDEstablished(oldCrd) && isCRDEstablished(newCrd) {
		return true
	}
	// Established but informers are missing (discovery lag on first OnAdd).
	if isCRDEstablished(newCrd) && s.hasMissingInformersForCRD(newCrd) {
		return true
	}
	return false
}

func (s *Scheduler) addCrdResourceEventHandler() error {
	if s.crdInformerFactory == nil {
		return fmt.Errorf("crdInformerFactory is nil: ApiextensionsClient must be set before Start")
	}
	crdInformer := s.crdInformerFactory.Apiextensions().V1().CustomResourceDefinitions().Informer()
	_, err := crdInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			crd, ok := obj.(*v1.CustomResourceDefinition)
			if !ok {
				return
			}
			s.handleCRDOnAdd(crd)
			s.OnAdd(crdWithTypeMeta(crd))
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldCrd, ok1 := oldObj.(*v1.CustomResourceDefinition)
			newCrd, ok2 := newObj.(*v1.CustomResourceDefinition)
			if !ok1 || !ok2 {
				return
			}
			if oldCrd.GetResourceVersion() == newCrd.GetResourceVersion() {
				return
			}
			// Prevent unnecessary informer teardown/rebuild that leaks goroutines.
			if s.crdSpecChanged(oldCrd, newCrd) {
				s.handleCRDOnUpdate(oldCrd, newCrd)
				s.OnAdd(crdWithTypeMeta(newCrd))
				return
			}
			// Spec unchanged (status-only heartbeats land here): re-evaluate the CRD
			// as a schedulable object when a manifest-relevant metadata field changed.
			if oldCrd.Generation != newCrd.Generation ||
				!maps.Equal(oldCrd.Labels, newCrd.Labels) ||
				!maps.Equal(oldCrd.Annotations, newCrd.Annotations) ||
				!slices.Equal(oldCrd.Finalizers, newCrd.Finalizers) {
				s.OnAdd(crdWithTypeMeta(newCrd))
			}
		},
		DeleteFunc: func(obj interface{}) {
			crd, ok := obj.(*v1.CustomResourceDefinition)
			if !ok {
				return
			}
			s.handleCRDOnDelete(crd)
			s.OnDelete(crdWithTypeMeta(crd))
		},
	})
	return err
}

func (s *Scheduler) handleCRDOnAdd(newCrd *v1.CustomResourceDefinition) {
	if isElotlCrd(newCrd) {
		return
	}
	for _, version := range newCrd.Spec.Versions {
		groupVersion := newCrd.Spec.Group + "/" + version.Name
		registeredGVRs := GetDeletableResources(s.DiscoverClient, groupVersion)
		for gvr := range getGVRsFromCrd(newCrd, OneCRDVersion) {
			_, isRegistered := registeredGVRs[gvr]
			if isRegistered {
				if informer, isNew := s.informerFactory.ForResource(gvr); isNew {
					klog.V(4).Infof("Adding informer for %s", gvr)
					_, err := informer.Informer().AddEventHandler(s.eventHandler)
					if err != nil {
						klog.Errorf("unable to add event handler to informer: %s", err)
					}
					s.informerFactory.Start(s.context)
					s.informerFactory.WaitForCacheSync(s.context.Done())
				}
			}
		}
	}
}

func (s *Scheduler) handleCRDOnDelete(crd *v1.CustomResourceDefinition) {
	if isElotlCrd(crd) {
		return
	}
	// Unlike handleCRDOnAdd, this does not gate on discovery: by the time the CRD's
	// DELETE event fires, the CRD (and its GVR) is already gone from the apiserver's
	// discovery document, so a discovery-based check would never find it "registered"
	// and would leave the informer running forever, spamming reflector errors against
	// the now-nonexistent resource. RemoveResource is a no-op if the GVR was never watched.
	for gvr := range getGVRsFromCrd(crd, OneCRDVersion) {
		klog.V(4).Infof("Removing informer for %s", gvr)
		s.informerFactory.RemoveResource(gvr)
	}
}

func (s *Scheduler) handleCRDOnUpdate(oldCrd, newCrd *v1.CustomResourceDefinition) {
	s.handleCRDOnDelete(oldCrd)
	s.handleCRDOnAdd(newCrd)
}

// forEachPolicyWorkload iterates every watched informer store and calls fn for
// each object matched by the policy.
func (s *Scheduler) forEachPolicyWorkload(
	policy *policyv1alpha1.SchedulePolicy,
	fn func(unstr *unstructured.Unstructured),
) {
	for _, gvr := range slices.Concat(WatchedGVRs, s.servedOptionalGVRs) {
		inf, _ := s.informerFactory.ForResource(gvr)
		for _, obj := range inf.Informer().GetStore().List() {
			rObj, ok := obj.(runtime.Object)
			if !ok {
				continue
			}
			unstr, err := toUnstructured(rObj)
			if err != nil {
				continue
			}
			if GetPolicy(unstr, []*policyv1alpha1.SchedulePolicy{policy}) != nil {
				fn(unstr)
			}
		}
	}
}

// reEvaluateObjectsForPolicy re-schedules objects matching policy after the
// policy was updated: either it gained grouping (objects matched before were
// left unscheduled on the deprecated non-group path) or its selector /
// spread constraints changed.
func (s *Scheduler) reEvaluateObjectsForPolicy(
	policy *policyv1alpha1.SchedulePolicy,
) {
	klog.Infof(
		"policy %s update (grouping enabled or clusterSelector/spreadConstraints changed), re-evaluating "+
			"matching objects",
		policy.GetName(),
	)
	s.forEachPolicyWorkload(policy, func(unstr *unstructured.Unstructured) {
		// Delete the old schedule so the workload leaves the old cluster.
		if oldCluster, found := getTargetClusterLabel(unstr); found {
			if err := s.ScheduleReconciler.ReconcileSchedule(
				s.context, unstr, true, oldCluster, policy); err != nil {
				klog.Errorf(
					"policy %s: failed to delete old schedule for %s/%s from cluster %s: %v",
					policy.GetName(),
					unstr.GetNamespace(),
					unstr.GetName(),
					oldCluster,
					err,
				)
			}
		}
		s.OnAdd(unstr)
	})
}

// groupingEnabledTransition reports whether a policy update turned
// grouping on, i.e. spec.groupBy went from unset to set.  Objects
// matched while the policy had no groupBy are processed on the
// deprecated non-group path and never receive a target cluster, so
// they must be re-triggered when grouping becomes enabled.  This
// covers the policy controller's implicit GroupBy{ForceGroupByKey}
// defaulting, which lands as an update shortly after policy creation.
func groupingEnabledTransition(
	oldPolicy, newPolicy *policyv1alpha1.SchedulePolicy,
) bool {
	return !oldPolicy.GroupingEnabled() && newPolicy.GroupingEnabled()
}

func (s *Scheduler) startPolicyInformer(ctx context.Context) error {
	_, err := s.policyInformerFactory.Policy().V1alpha1().SchedulePolicies().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			policy, ok := obj.(*policyv1alpha1.SchedulePolicy)
			if !ok {
				return
			}
			// Run async (WaitForCacheSync blocks until AddFunc returns), handing the
			// goroutine a DeepCopy so it never reads a shared informer-cache object.
			go s.triggerObjectsForPolicy(policy.DeepCopy())
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldPolicy, ok1 := oldObj.(*policyv1alpha1.SchedulePolicy)
			newPolicy, ok2 := newObj.(*policyv1alpha1.SchedulePolicy)
			if !ok1 || !ok2 {
				return
			}
			// Grouping-enabled transitions must re-evaluate matching objects:
			// objects matched while the policy had no groupBy were processed
			// on the deprecated non-group path and never received a target
			// cluster.  reEvaluateObjectsForPolicy additionally removes any
			// stale schedules, which covers policies that regain grouping.
			if groupingEnabledTransition(oldPolicy, newPolicy) ||
				spreadConstraintsOrClusterSelectorChanged(oldPolicy, newPolicy) {
				// Run async, mirroring AddFunc, so scanning all matched objects never
				// blocks delivery of other policy events. The goroutine gets a DeepCopy
				// of the policy; overlapping/out-of-order runs are possible and converge
				// via idempotent, retried schedule writes.
				go s.reEvaluateObjectsForPolicy(newPolicy.DeepCopy())
			}
		},
	})
	if err != nil {
		return err
	}
	s.policyInformerFactory.Start(ctx.Done())
	s.policyInformerFactory.WaitForCacheSync(ctx.Done())
	return nil
}

// triggerObjectsForPolicy calls OnAdd for objects matching policy without deleting existing schedules.
func (s *Scheduler) triggerObjectsForPolicy(policy *policyv1alpha1.SchedulePolicy) {
	klog.Infof("policy %s added, triggering scheduling for matching objects", policy.GetName())
	s.forEachPolicyWorkload(policy, func(unstr *unstructured.Unstructured) {
		s.OnAdd(unstr)
	})
}

func isCRDEstablished(crd *v1.CustomResourceDefinition) bool {
	for _, c := range crd.Status.Conditions {
		if c.Type == v1.Established && c.Status == v1.ConditionTrue {
			return true
		}
	}
	return false
}

// hasMissingInformersForCRD returns true if any GVR from the CRD lacks an informer,
// catching discovery lag where handleCRDOnAdd ran before the resource was registered.
func (s *Scheduler) hasMissingInformersForCRD(crd *v1.CustomResourceDefinition) bool {
	for gvr := range getGVRsFromCrd(crd, OneCRDVersion) {
		if !s.informerFactory.HasResource(gvr) {
			return true
		}
	}
	return false
}

// versionListsEqual compares CRD version lists to detect GVR-affecting spec changes.
func versionListsEqual(a, b []v1.CustomResourceDefinitionVersion) bool {
	if len(a) != len(b) {
		return false
	}
	// Sort copies to avoid false negatives from ordering differences.
	aSorted := make([]v1.CustomResourceDefinitionVersion, len(a))
	bSorted := make([]v1.CustomResourceDefinitionVersion, len(b))
	copy(aSorted, a)
	copy(bSorted, b)
	sort.Slice(aSorted, func(i, j int) bool { return aSorted[i].Name < aSorted[j].Name })
	sort.Slice(bSorted, func(i, j int) bool { return bSorted[i].Name < bSorted[j].Name })
	for i := range aSorted {
		if aSorted[i].Name != bSorted[i].Name || aSorted[i].Served != bSorted[i].Served || aSorted[i].Storage != bSorted[i].Storage {
			return false
		}
	}
	return true
}

// listSchedulePolicies returns policies matching the object's namespace.
//
// The returned objects point into the shared informer cache: treat them as
// read-only and DeepCopy before any mutation, or the cache gets corrupted.
func (s *Scheduler) listSchedulePolicies(u *unstructured.Unstructured) ([]*policyv1alpha1.SchedulePolicy, error) {
	policies, err := s.schedulePolicyLister.List(labels.Everything())
	if err != nil {
		return nil, err
	}

	var ns *corev1.Namespace
	if u.GetNamespace() != "" {
		ns, err = s.NamespaceLister.Get(u.GetNamespace())
		if err != nil {
			// Cache miss: fall through with ns=nil to conservatively avoid silently dropping events.
			klog.V(4).Infof("namespace %s not yet in lister cache, skipping namespace selector filtering: %v", u.GetNamespace(), err)
		}
	}

	filteredPolicies := make([]*policyv1alpha1.SchedulePolicy, 0, len(policies))
	for _, sp := range policies {
		if schedulePolicyMatchesNamespace(ns, sp) {
			filteredPolicies = append(filteredPolicies, sp)
		}
	}

	return filteredPolicies, nil
}

func (s *Scheduler) ensureStatusMergesNamespace() error {
	statusMergeNamespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: SpecialNamespaceForStatusCMs},
	}
	err := s.Create(s.context, statusMergeNamespace)
	if apierrors.IsAlreadyExists(err) {
		klog.V(4).Infof("namespace %s already exists", SpecialNamespaceForStatusCMs)
		return nil
	}
	return err
}

func (s *Scheduler) placeCopyOntoCluster(
	unstr *unstructured.Unstructured,
	targetCluster string,
	targetClustersReplicas map[string]int64,
	isDelete bool,
	policy *policyv1alpha1.SchedulePolicy,
) {
	// Pass mutations so upsertSchedule applies them to the re-fetched full object.
	mutate := func(u *unstructured.Unstructured) {
		applyObjectSpreadMutations(u, targetCluster, targetClustersReplicas)
	}
	if err := s.ScheduleReconciler.ReconcileSchedule(s.context, unstr, isDelete, targetCluster, policy, mutate); err != nil {
		klog.Errorf("failed to reconcile %s : %v", unstr.GetName(), err)
	}
}

func (s *Scheduler) spreadOntoClusters(
	unstr *unstructured.Unstructured,
	spreadTargetClusters string,
	isDelete bool,
	policy *policyv1alpha1.SchedulePolicy,
) {
	mode, eachClusterHasAssignedValue, targetClustersWithAnyValues, rayWithMultiClusterSpread :=
		parseSpreadOntoAnnotation(spreadTargetClusters)
	targetClustersReplicas := map[string]int64{}
	gvk := unstr.GroupVersionKind()
	switch gvk.Kind {
	case DeploymentKind, StatefulSetKind, ReplicaSetKind, NIMServiceKind:
		replicas, err := getReplicas(unstr)
		if err != nil {
			break
		}
		targetClustersReplicas = getSpread(
			unstr, eachClusterHasAssignedValue, targetClustersWithAnyValues, mode, replicas)

	case JobKind:
		parallelism, err := getParallelism(unstr)
		if err != nil {
			break
		}
		targetClustersReplicas = getSpread(
			unstr, eachClusterHasAssignedValue, targetClustersWithAnyValues, mode, parallelism)
	case RayJobKind, RayServiceKind, RayClusterKind:
		if rayWithMultiClusterSpread {
			// For this case, Nova initially places the Ray object on the Ray Head target cluster;
			// KubeRay on that cluster creates the additional pods which will be spread by the Nova agent.
			targetClustersReplicas = getTargetClustersReplicas(targetClustersWithAnyValues, 0, RayHeadPod)
			for targetCluster := range targetClustersReplicas {
				s.placeCopyOntoCluster(unstr, targetCluster, targetClustersReplicas, isDelete, policy)
				return
			}
		}
	}

	for _, targetClusterWithAnyValue := range targetClustersWithAnyValues {
		targetCluster := getTargetClusterNameFromAnnotation(targetClusterWithAnyValue)
		s.placeCopyOntoCluster(unstr, targetCluster, targetClustersReplicas, isDelete, policy)
	}
}

func (s *Scheduler) handleSpreadDeletionIfNeeded(oldObj interface{}, newObj interface{}) {
	oldUnstr := s.getObjectUnstructured(oldObj)
	newUnstr := s.getObjectUnstructured(newObj)
	if oldUnstr == nil || newUnstr == nil {
		return
	}
	oldSpreadClusters := oldUnstr.GetAnnotations()[SpreadAcrossAnnotation]
	newSpreadClusters := newUnstr.GetAnnotations()[SpreadAcrossAnnotation]
	if oldSpreadClusters == "" && newSpreadClusters != "" {
		return
	}

	if oldSpreadClusters == newSpreadClusters {
		return
	}
	oldClusters := strings.Split(removePerClusterValuesFromAnnotation(oldSpreadClusters), ",")
	newClusters := strings.Split(removePerClusterValuesFromAnnotation(newSpreadClusters), ",")
	oldClustersMap := make(map[string]struct{}, len(oldClusters))
	newClustersMap := make(map[string]struct{}, len(newClusters))
	for _, cluster := range newClusters {
		newClustersMap[cluster] = struct{}{}
	}
	for _, oldC := range oldClusters {
		oldClustersMap[oldC] = struct{}{}
	}

	var toDelete []string
	for k := range oldClustersMap {
		if _, ok := newClustersMap[k]; !ok {
			klog.Infof("%s had been running in the %s but now it will be deleted from there", newUnstr.GetName(), k)
			toDelete = append(toDelete, k)
		}
	}

	for _, noLongerTargetCluster := range toDelete {
		err := s.ScheduleReconciler.ReconcileSchedule(s.context, newUnstr, true, noLongerTargetCluster, nil)
		if err != nil {
			klog.Errorf("cannot delete schedule for target cluster %s obj: (%s) %s/%s: %s",
				noLongerTargetCluster, newUnstr.GetKind(), newUnstr.GetNamespace(), newUnstr.GetName(), err)
		}
	}

}

// shouldSkipSchedulingFromConfig checks whether the scheduler should skip obj for scheduling
func shouldSkipSchedulingFromConfig(obj interface{}, configManager *scheduler.SchedulerConfigManager) bool {
	metaObj, gvk, err := extractObjectMetadata(obj)
	if err != nil {
		klog.Warningf("Skip object: %v", err)
		return true
	}

	exclusions := configManager.GetExclusions()

	shouldExclude, reason := exclusions.ShouldExclude(
		configManager.GetNamespace(),
		metaObj.GetNamespace(),
		gvk.Kind,
		metaObj.GetName(),
		metaObj.GetLabels(),
	)

	if shouldExclude {
		klog.V(4).Infof("Skipping %v %s/%s: %s",
			gvk, metaObj.GetNamespace(), metaObj.GetName(), reason)
	}

	return shouldExclude
}

func extractObjectMetadata(obj interface{}) (metav1.Object, schema.GroupVersionKind, error) {
	runtimeObj, ok := obj.(runtime.Object)
	if !ok {
		return nil, schema.GroupVersionKind{}, fmt.Errorf("not a runtime object")
	}

	metaObj, err := meta.Accessor(runtimeObj)
	if err != nil {
		return nil, schema.GroupVersionKind{}, fmt.Errorf("unable to access metadata: %v", err)
	}

	gvk := runtimeObj.GetObjectKind().GroupVersionKind()
	return metaObj, gvk, nil
}

func wasTargetClusterLabelUpdatedByScheduler(oldUnstr, newUnstr *unstructured.Unstructured) (bool, bool) {
	oldTargetClusterInfo, foundOld := getTargetClusterLabel(oldUnstr)
	newTargetClusterInfo, foundNew := getTargetClusterLabel(newUnstr)

	isLabelAdded := !foundOld && foundNew
	isLabelUpdated := foundOld && foundNew && oldTargetClusterInfo != newTargetClusterInfo
	labelUpdatedByScheduler := isLabelAdded || isLabelUpdated

	labelNeedsSettingByScheduler := false
	if !labelUpdatedByScheduler && !foundOld && !foundNew {
		_, foundOldSpread := getSpreadAcrossAnnotation(oldUnstr)
		_, foundNewSpread := getSpreadAcrossAnnotation(newUnstr)
		if !foundOldSpread && !foundNewSpread {
			labelNeedsSettingByScheduler = true
		}
	}

	return labelUpdatedByScheduler, labelNeedsSettingByScheduler
}
