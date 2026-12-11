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

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
)

const ForceGroupByKey = "nova.elotl.co/force-group-by-key"

type PolicyController struct {
	context       context.Context
	Client        client.Client
	DynamicClient dynamic.Interface
}

// Add GroupBy field if policy does not include it.
func (c *PolicyController) onAdd(obj interface{}) {
	policy := toSchedulePolicy(obj)
	if !policy.GroupingEnabled() {
		policy.Spec.GroupBy = &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey}
		err := c.Client.Update(c.context, policy)
		if err != nil {
			klog.Errorf("could not update policy %s with GroupBy field, err: %s", policy.GetName(), err)
		}
	}
}

func (c *PolicyController) onDelete(obj interface{}) {
	// let's delete all schedule groups for policy. Objects will remain in the clusters.
	p := toSchedulePolicy(obj)
	groupList, err := selectGroupsForPolicy(c.context, c.Client, p)
	if err != nil {
		klog.Errorf("cannot get groups for deleted schedule policy %s %s", p.GetName(), err)
		return
	}
	for _, group := range groupList {
		if err := c.Client.Delete(c.context, &group); err != nil {
			klog.Warningf("cannot delete schedule group %s for deleted policy, err: %s", group.GetName(), err)
		}
	}
}

func (c *PolicyController) onUpdate(oldObj, newObj interface{}) {
	oldPolicy := toSchedulePolicy(oldObj)
	newPolicy := toSchedulePolicy(newObj)
	if oldPolicy == nil || newPolicy == nil {
		klog.Warning("unexpectedly got nil oldPolicy or newPolicy")
		return
	}

	if !newPolicy.GroupingEnabled() {
		klog.Errorf("Deprecated path: update of non-group policy %s", newPolicy.GetName())
		return
	}
	klog.V(4).Infof("policy: %s updated (grouping enabled)", newPolicy.GetName())
	c.handleReschedulingForPolicyWithGroupingEnabled(oldPolicy, newPolicy)
}

func (c *PolicyController) handleReschedulingForPolicyWithGroupingEnabled(oldPolicy, newPolicy *policyv1alpha1.SchedulePolicy) {

	klog.Infof("Handling rescheduling for a policy with grouping enabled")

	// Determine if policy needs to be re-evaluated due to cluster membership change
	forceEvalPolicy := false
	oldClusterMembershipChanged, oldFound := oldPolicy.GetAnnotations()[novaClusterMembershipChanged]
	newClusterMembershipChanged, newFound := newPolicy.GetAnnotations()[novaClusterMembershipChanged]
	if newFound {
		if oldFound {
			forceEvalPolicy = oldClusterMembershipChanged != newClusterMembershipChanged
		} else {
			forceEvalPolicy = true
		}
	}

	switch {
	case forceEvalPolicy:
		klog.Infof("forcing re-evaluation of policy %s because cluster membership changed", newPolicy.GetName())
	case !spreadConstraintsOrClusterSelectorChanged(oldPolicy, newPolicy):
		klog.Infof("spread constraints of policy %s or cluster selector HASN'T changed", newPolicy.GetName())
		return
	default:
		klog.Infof("spread constraints of policy %s changed or cluster selector or ordered cluster selector changed",
			newPolicy.GetName())
	}

	groups, err := selectGroupsForPolicy(c.context, c.Client, newPolicy)
	if err != nil {
		klog.Errorf("cannot get schedule groups for policy %s %s", newPolicy.GetName(), err)
		return
	}
	for _, group := range groups {
		klog.Infof("rescheduling schedule group %s because spread constraints/cluster selector/ ordered cluster selector"+
			" in policy %s changed or cluster membership changed", group.GetName(), newPolicy.GetName())
		if err := markScheduleGroupAsNotScheduled(c.context, c.Client, &group, GroupUpdateRescheduleKey); err != nil {
			klog.Error("error marking schedule group as not scheduled:", err)
		}
	}
}

// Start implements Controller Manager's Runnable interface, so that scheduler can be managed by controller manager
func (c *PolicyController) Start(ctx context.Context) error {
	klog.Infof("Starting policy controller")
	c.context = ctx

	// set up event handler for add/update/delete events of schedule policies
	eventHandler := cache.ResourceEventHandlerFuncs{
		AddFunc:    c.onAdd,
		UpdateFunc: c.onUpdate,
		DeleteFunc: c.onDelete,
	}
	// Create informer factory with custom transform for metadata-only SchedulePolicy objects
	informerFactory := dynamicinformer.NewDynamicSharedInformerFactory(c.DynamicClient)

	// Get the base informer and apply metadata-only transform
	informer, _ := informerFactory.ForResource(policyv1alpha1.SchedulePolicyGVR)
	if informer == nil {
		return fmt.Errorf("nil informer at startup")
	}

	// Apply metadata-only transform to reduce memory usage.
	//
	// Since SetTransform replaces the base dynamic informer transform, we use the
	// shared StripCacheFields helper which strips managedFields, selfLink,
	// creationTimestamp, and status.
	if err := informer.Informer().SetTransform(dynamicinformer.StripCacheFields); err != nil {
		klog.Errorf("Failed to set metadata-only transform for PolicyController: %v", err)
		// Continue without optimization if transform fails
	}
	_, err := informer.Informer().AddEventHandler(eventHandler)
	if err != nil {
		return err
	}

	informerFactory.Start(c.context)
	informerFactory.WaitForCacheSync(c.context.Done())

	<-ctx.Done()
	klog.Infof("Stopped policy controller")
	return nil
}
