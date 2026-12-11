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

	controllerruntime "sigs.k8s.io/controller-runtime"

	"github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	RecoveryPlanNameLabel  = "nova.elotl.co/recovery-plan-name"
	ReceivedAlertNameLabel = "nova.elotl.co/received-alert-name"
)

type ReceivedAlertController struct {
	context       context.Context
	planLister    func() ([]runtime.Object, error)
	Client        client.Client
	DynamicClient dynamic.Interface
}

func toReceivedAlert(obj interface{}) *v1alpha1.ReceivedAlert {
	unstr, ok := obj.(*unstructured.Unstructured)
	if !ok {
		klog.Errorf("Expected Unstructured, got %T", obj)
		return nil
	}
	run := &v1alpha1.ReceivedAlert{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(unstr.UnstructuredContent(), run); err != nil {
		klog.Errorf("Failed to convert to ReceivedAlert: %v", err)
		return nil
	}
	return run
}

func toRecoveryPlan(obj interface{}) *v1alpha1.RecoveryPlan {
	unstr, ok := obj.(*unstructured.Unstructured)
	if !ok {
		klog.Errorf("Expected Unstructured, got %T", obj)
		return nil
	}
	plan := &v1alpha1.RecoveryPlan{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(unstr.UnstructuredContent(), plan); err != nil {
		klog.Errorf("Failed to convert to RecoveryPlan: %v", err)
		return nil
	}
	return plan
}

func isMapSubset(subset, set map[string]string) bool {
	for key, value := range subset {
		setValue, ok := set[key]
		if !ok || setValue != value {
			return false
		}
	}
	return true
}

func (c *ReceivedAlertController) startRecoveryRun(alert *v1alpha1.ReceivedAlert, plan *v1alpha1.RecoveryPlan) error {
	// Define the RecoveryRun object
	run := &v1alpha1.RecoveryRun{
		ObjectMeta: v1.ObjectMeta{
			GenerateName: fmt.Sprintf("%v-", alert.Name),
			Labels: map[string]string{
				RecoveryPlanNameLabel:  plan.GetName(),
				ReceivedAlertNameLabel: alert.GetName(),
			},
		},
		Spec: v1alpha1.RecoveryRunSpec{
			AlertSpec: v1alpha1.AlertSpec{
				Labels: alert.Spec.Labels,
				Name:   alert.Name,
			},
			Steps: plan.Spec.Steps,
		},
	}

	klog.Infof("Creating recovery run %v with steps %v from plan %v with steps %v", run, &run.Spec.Steps, plan.Name, &plan.Spec.Steps)

	// this sets owner reference. It will also allow k8s garbage collector to delete
	// recovery run when recovery plan gets deleted.
	if err := controllerruntime.SetControllerReference(plan, run, c.Client.Scheme()); err != nil {
		return err
	}
	// Create the RecoveryRun
	if err := c.Client.Create(c.context, run, &client.CreateOptions{}); err != nil {
		return fmt.Errorf("failed to create RecoveryRun for alert %v: %v", alert.Name, err)
	}

	return nil
}

func (c *ReceivedAlertController) matchAndAssignPlan(alert *v1alpha1.ReceivedAlert) (*v1alpha1.RecoveryPlan, error) {
	recoveryPlans, err := c.planLister()
	if err != nil {
		klog.Errorf("Failed to list RecoveryPlans: %v", err)
		return nil, err
	}

	return matchRecoveryPlan(alert, recoveryPlans)
}

func matchRecoveryPlan(alert *v1alpha1.ReceivedAlert, recoveryPlans []runtime.Object) (*v1alpha1.RecoveryPlan, error) {
	for _, obj := range recoveryPlans {
		plan := toRecoveryPlan(obj)
		if plan != nil && isMapSubset(plan.Spec.AlertLabels, alert.Spec.Labels) {
			return plan, nil
		}
	}

	return nil, fmt.Errorf("ReceivedAlert %v not matched with any RecoveryPlan", alert.Name)
}

func (c *ReceivedAlertController) onAdd(obj interface{}) {
	alert := toReceivedAlert(obj)
	if alert == nil {
		return
	}
	plan, err := c.matchAndAssignPlan(alert)
	if err != nil {
		klog.Errorf("%v", err)
		return
	}

	if err := c.startRecoveryRun(alert, plan); err != nil {
		klog.Errorf("%v", err)
		return
	}
}

func (c *ReceivedAlertController) onUpdate(oldObj, newObj interface{}) {}

func (c *ReceivedAlertController) onDelete(obj interface{}) {}

func (c *ReceivedAlertController) Start(ctx context.Context) error {
	klog.Info("Starting RecoveryRunController")
	c.context = ctx

	informerFactory := dynamicinformer.NewDynamicSharedInformerFactory(c.DynamicClient)
	receivedAlertsInformer, _ := informerFactory.ForResource(v1alpha1.ReceivedAlertGVR)
	if receivedAlertsInformer == nil {
		return fmt.Errorf("nil receivedAlertsInformer at startup")
	}

	planInformer, _ := informerFactory.ForResource(v1alpha1.RecoveryPlanGVR)
	if planInformer == nil {
		return fmt.Errorf("nil planInformer at startup")
	}

	// Apply metadata-only transform to reduce memory usage
	// ReceivedAlertController only needs: metadata.name and spec.alertLabels from RecoveryPlan
	if err := planInformer.Informer().SetTransform(c.createRecoveryPlanMetadataOnlyTransform()); err != nil {
		klog.Errorf("Failed to set metadata-only transform for ReceivedAlertController: %v", err)
		// Continue without optimization if transform fails
	}

	c.planLister = func() ([]runtime.Object, error) {
		return planInformer.Lister().List(labels.Everything())
	}

	informerFactory.Start(c.context)
	if !cache.WaitForCacheSync(ctx.Done(), receivedAlertsInformer.Informer().HasSynced, planInformer.Informer().HasSynced) {
		return fmt.Errorf("failed to sync informers")
	}

	// The event handler is registered only after both caches are
	// synced.  Registering it earlier lets alert Add events fire
	// while the plan cache is still empty, so alerts arriving during
	// controller startup find no matching plan and are dropped.
	// Registering after the sync is safe: a handler added to an
	// already-synced informer receives Add events for all objects
	// already in the store, so no alert is missed.
	_, err := receivedAlertsInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.onAdd,
		UpdateFunc: c.onUpdate,
		DeleteFunc: c.onDelete,
	})
	if err != nil {
		return err
	}

	klog.Info("ReceivedAlertController started")
	<-ctx.Done()
	klog.Info("Stopping ReceivedAlertController")

	return nil
}

// createRecoveryPlanMetadataOnlyTransform returns the standard StripCacheFields transform.
// Since SetTransform replaces the base dynamic informer transform, we use the shared
// StripCacheFields helper which strips managedFields, selfLink, creationTimestamp, and status.
func (c *ReceivedAlertController) createRecoveryPlanMetadataOnlyTransform() func(obj interface{}) (interface{}, error) {
	return dynamicinformer.StripCacheFields
}
