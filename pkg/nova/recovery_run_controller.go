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
	"bytes"
	"context"
	"fmt"
	"html/template"
	"strings"

	"encoding/json"

	"github.com/elotl-nova/elotl-nova/pkg/nova/fieldpath"

	"github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type RecoveryRunController struct {
	Client        client.Client
	DynamicClient dynamic.Interface
	context       context.Context
}

func (c *RecoveryRunController) processRecoveryRun(run *v1alpha1.RecoveryRun) {
	runIdentifier := types.NamespacedName{Namespace: run.GetNamespace(), Name: run.GetName()}
	retryErr := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latestRun, err := c.fetchLatestRecoveryRun(run)
		if err != nil {
			klog.Infof("Fetching %s failed -> %v", runIdentifier.String(), err)
			return err
		}

		if latestRun.Status.Phase == v1alpha1.RecoveryCompleted {
			klog.V(5).Infof("Skipping already-completed recovery run %s", runIdentifier.String())
			return nil
		}

		if latestRun.Status.Phase != v1alpha1.RecoveryInProgress {
			latestRun.Status.Phase = v1alpha1.RecoveryInProgress
			if err := c.updateRecoveryRunStatus(latestRun); err != nil {
				klog.Infof("Updating recovery run %s status failed -> %v", runIdentifier.String(), err)
				return err
			}
		}

		for _, step := range latestRun.Spec.Steps {
			if err := c.executeRecoveryStep(&step, latestRun); err != nil {
				c.addRecoveryRunCondition(latestRun, v1alpha1.RecoveryRunFailure, "Failure", err.Error())
				latestRun.Status.Phase = v1alpha1.RecoveryCompleted
				klog.Infof("Failure, updating recovery run %s status", runIdentifier.String())
				return c.updateRecoveryRunStatus(latestRun)
			}
		}

		klog.Infof("Adding condition about recovery run %s success", runIdentifier.String())
		c.addRecoveryRunCondition(latestRun, v1alpha1.RecoveryRunSuccess, "Success", "Recovery steps completed successfully")
		latestRun.Status.Phase = v1alpha1.RecoveryCompleted
		return c.updateRecoveryRunStatus(latestRun)
	})

	if retryErr != nil {
		klog.Errorf("Failed to process RecoveryRun %s: %v", runIdentifier.String(), retryErr)
	}
}

func (c *RecoveryRunController) fetchLatestRecoveryRun(run *v1alpha1.RecoveryRun) (*v1alpha1.RecoveryRun, error) {
	latestRun := &v1alpha1.RecoveryRun{}
	err := retry.OnError(retry.DefaultBackoff, func(err error) bool { return true }, func() error {
		return c.Client.Get(c.context, types.NamespacedName{Name: run.Name, Namespace: run.Namespace}, latestRun)
	})
	if err != nil {
		return nil, err
	}
	return latestRun, nil
}

func (c *RecoveryRunController) addRecoveryRunCondition(run *v1alpha1.RecoveryRun, conditionType v1alpha1.RecoveryConditionType, reason, message string) {
	condition := v1alpha1.RecoveryCondition{
		Type:               conditionType,
		Status:             "True",
		LastProbeTime:      metav1.Now(),
		LastTransitionTime: metav1.Now(),
		Reason:             reason,
		Message:            message,
	}
	run.Status.Conditions = append(run.Status.Conditions, condition)
}

func (c *RecoveryRunController) updateRecoveryRunStatus(run *v1alpha1.RecoveryRun) error {
	return c.Client.Status().Update(c.context, run, &client.SubResourceUpdateOptions{})
}

func (c *RecoveryRunController) executeRecoveryStep(step *v1alpha1.RecoveryStep, run *v1alpha1.RecoveryRun) error {
	switch step.Type {
	case v1alpha1.PatchStep:
		return c.executePatchStep(step.Patch, run)
	case v1alpha1.JobStep:
		return c.executeJobStep(step.Job, run)
	case v1alpha1.ReadFieldStep:
		return c.executeReadFieldStep(step.ReadField, run)
	default:
		return fmt.Errorf("invalid recovery step type %v for RecoveryRun %v", step.Type, run.Name)
	}
}

func (c *RecoveryRunController) executeReadFieldStep(spec *v1alpha1.ReadFieldSpec, run *v1alpha1.RecoveryRun) error {
	// Parse Group and Version from apiVersion
	runIdentifier := types.NamespacedName{Namespace: run.GetNamespace(), Name: run.GetName()}
	gv, err := schema.ParseGroupVersion(spec.APIVersion)
	if err != nil {
		return fmt.Errorf("failed to parse apiVersion %s: %w", spec.APIVersion, err)
	}

	gvr := schema.GroupVersionResource{
		Group:    gv.Group,
		Version:  gv.Version,
		Resource: spec.Resource,
	}
	obj, err := c.DynamicClient.Resource(gvr).Namespace(spec.Namespace).Get(c.context, spec.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("recovery run: %s: failed to get object %v %s/%s to read: %v", runIdentifier.String(), gvr, spec.Namespace, spec.Name, err)
	}

	// Extract value using fieldpath
	res, err := extractValueFromJSON(obj, spec.FieldPath)
	if err != nil {
		return fmt.Errorf("no results found for FieldPath in RecoveryRun %s : %v", runIdentifier.String(), err)
	}

	// res is interface{}, parse it to string
	value := fmt.Sprintf("%v", res)

	// Update RecoveryRun's context
	if run.Status.Values == nil {
		run.Status.Values = make(map[string]string, 1)
	}
	run.Status.Values[spec.OutputKey] = value

	// Update the RecoveryRun status
	if err := c.Client.Status().Update(c.context, run); err != nil {
		return fmt.Errorf("failed to update RecoveryRun status for %s: %v", runIdentifier.String(), err)
	}
	return nil
}

func (c *RecoveryRunController) executePatchStep(patch *v1alpha1.PatchSpec, run *v1alpha1.RecoveryRun) error {
	runId := types.NamespacedName{Namespace: run.GetNamespace(), Name: run.GetName()}
	var rawValue v1alpha1.PatchOverride
	if err := json.Unmarshal(patch.Override.Value.Raw, &rawValue); err != nil {
		klog.V(3).Infof("Failed unmarshaling value raw -> %v", &rawValue)
		return err
	}

	switch v := rawValue.Raw.(type) {
	case string:
		// if rawValue is of type string, run templating and overwrite rawValue with result of templating
		tmplOutput, err := renderRecoveryTemplate(rawValue.Raw.(string), &run.Status.Values, run.Spec.AlertSpec.Labels)
		if err != nil {
			return err
		}
		rawValue.Raw = tmplOutput
	case map[string]interface{}:
		strVal, err := json.Marshal(rawValue.Raw)
		if err != nil {
			klog.V(3).Infof("Failed marshaling override struct to string for rendering -> %v", err)
			return err
		}
		tmplOutput, err := renderRecoveryTemplate(string(strVal), &run.Status.Values, run.Spec.AlertSpec.Labels)
		if err != nil {
			klog.V(3).Infof("Failed rendering template for struct override -> %v", err)
			return err
		}
		if err := json.Unmarshal([]byte(tmplOutput), &rawValue.Raw); err != nil {
			klog.V(3).Infof("Failed unmarshaling rendered template back to object")
			return err
		}

	default:
		klog.Infof("Overriding with value type %v that doesn't support templating, skip rendering", v)
	}

	patchData, err := generatePatch(&patch.Override, rawValue.Raw)
	if err != nil {
		return fmt.Errorf("failed to generate patch data for RecoveryRun %v: %w", run.Name, err)
	}

	// Parse Group and Version from apiVersion
	gv, err := schema.ParseGroupVersion(patch.APIVersion)
	if err != nil {
		klog.Infof("Failed parsing apiVersion -> %v", patch.APIVersion)
		return fmt.Errorf("failed to parse apiVersion %s: %w", patch.APIVersion, err)
	}

	gvr := schema.GroupVersionResource{
		Group:    gv.Group,
		Version:  gv.Version,
		Resource: patch.Resource,
	}

	// Prepare object reference
	objRef := types.NamespacedName{
		Name:      patch.Name,
		Namespace: patch.Namespace,
	}

	// Apply the patch using dynamic client
	if _, err := c.DynamicClient.Resource(gvr).Namespace(objRef.Namespace).Patch(c.context, objRef.Name, patch.PatchType, []byte(patchData), metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("failed to apply patch for RecoveryRun %s: %w", runId, err)
	}

	klog.Infof("Applied patch to %v/%v for RecoveryRun %s", objRef.Namespace, objRef.Name, runId.String())
	return nil
}

func (c *RecoveryRunController) executeJobStep(jobSpec *batchv1.JobSpec, run *v1alpha1.RecoveryRun) error {
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: run.Name + "-recovery-",
			Namespace:    run.Namespace,
		},
		Spec: *jobSpec,
	}
	if err := c.Client.Create(c.context, job, &client.CreateOptions{}); err != nil {
		return fmt.Errorf("failed to create job for RecoveryRun %v: %w", run.Name, err)
	}
	klog.Infof("Created recovery job %v for RecoveryRun %v", job.Name, run.Name)
	return nil
}

func (c *RecoveryRunController) onAdd(obj interface{}) { c.processRecoveryRun(toRecoveryRun(obj)) }

func (c *RecoveryRunController) onUpdate(_, _ interface{}) {} // TODO: should this be handled?

func (c *RecoveryRunController) onDelete(_ interface{}) {} // TODO: should this be handled?

func (c *RecoveryRunController) Start(ctx context.Context) error {
	klog.V(5).Info("Starting RecoveryStepController")

	// Setting the controller's context to the provided one
	c.context = ctx

	// Setting up informers for RecoveryRun resources
	informerFactory := dynamicinformer.NewDynamicSharedInformerFactory(c.DynamicClient)
	recoveryRunInformer, _ := informerFactory.ForResource(v1alpha1.RecoveryRunGVR)
	if recoveryRunInformer == nil {
		return fmt.Errorf("nil recoveryRunInformer at startup")
	}

	// Event handlers for RecoveryRun resources
	_, err := recoveryRunInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.onAdd,
		UpdateFunc: func(oldObj, newObj interface{}) {
			c.onUpdate(oldObj, newObj)
		},
		DeleteFunc: c.onDelete,
	})

	if err != nil {
		return err
	}

	// Start the informer factory to begin populating the informer caches
	informerFactory.Start(c.context)

	// Wait for the caches to be synced before starting workers
	klog.V(5).Info("Waiting for informer caches to sync")
	if synced := cache.WaitForCacheSync(ctx.Done(), recoveryRunInformer.Informer().HasSynced); !synced {
		return fmt.Errorf("failed to sync caches for RecoveryRun informer")
	}

	klog.V(5).Info("RecoveryStepController started")

	// Block until the context is done
	<-ctx.Done()
	klog.V(5).Info("Stopping RecoveryStepController")

	return nil
}

// Helpers

func extractValueFromJSON(u *unstructured.Unstructured, path string) (interface{}, error) {
	p, err := fieldpath.PaveObject(u)
	if err != nil {
		klog.Error(err)
		return nil, err
	}
	return p.GetString(path)
}

func renderRecoveryTemplate(tmplString string, values *v1alpha1.RecoveryRunValues, labels map[string]string) (string, error) {
	if !isTemplateString(tmplString) {
		return tmplString, nil
	}

	tmplData := map[string]interface{}{
		"Values": values,
		"Labels": labels,
	}

	funcMap := template.FuncMap{
		"b64enc": B64Enc,
	}
	tmpl, err := template.New("patch").Funcs(funcMap).Parse(tmplString)
	if err != nil {
		return tmplString, err
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, tmplData); err != nil {
		return tmplString, err
	}

	tmplOutput := buf.String()

	// Check if the output is same as input, which indicates a recursive template
	if tmplOutput == tmplString {
		return tmplString, fmt.Errorf("recursive template rendering detected")
	}

	klog.V(5).Infof("Rendered template -> %v", tmplOutput)
	tmplString = tmplOutput
	return tmplString, nil
}

func isTemplateString(s string) bool {
	return strings.Contains(s, "{{") && strings.Contains(s, "}}")
}

func generatePatch(o *v1alpha1.OverrideInObj, value interface{}) ([]byte, error) {
	fieldPathParts := strings.Split(o.FieldPath, ".")
	klog.Infof("FieldPathParts: %v", fieldPathParts)
	patchMap := make(map[string]interface{}, len(fieldPathParts))
	currentMap := patchMap
	for i, part := range fieldPathParts {
		if i == len(fieldPathParts)-1 {
			currentMap[part] = value
		} else {
			klog.Infof("Adding nested map")
			newMap := make(map[string]interface{}, len(fieldPathParts))
			currentMap[part] = newMap
			currentMap = newMap
		}
	}
	res, err := json.Marshal(patchMap)
	return res, err
}

func toRecoveryRun(obj interface{}) *v1alpha1.RecoveryRun {
	unstr, ok := obj.(*unstructured.Unstructured)
	if !ok {
		klog.Errorf("Expected Unstructured, got %T", obj)
		return nil
	}
	run := &v1alpha1.RecoveryRun{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(unstr.UnstructuredContent(), run); err != nil {
		klog.Errorf("Failed to convert to ReceivedAlert: %v", err)
		return nil
	}
	return run
}
