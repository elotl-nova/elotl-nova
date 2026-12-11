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

	extensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// informerRemover is the subset of controller-runtime's cache.Cache used here,
// kept narrow so removeControllersForDeletedCRD and removeControllersForCRDUpdate
// can be unit tested without a real controller-runtime cache/manager.
type informerRemover interface {
	RemoveInformer(ctx context.Context, obj crclient.Object) error
}

// WatchWorkloadClusterCRDDeletions makes the Nova agent stop watching GVKs whose
// backing CRD is deleted from the workload cluster, or whose version stops being
// served by an update to that CRD.
//
// Without this, a status controller added via ControllerFactory.AddControllerForGvk
// (schedule_controller.go's addStatusControllerForSchedule, triggered whenever the
// control plane schedules a CRD-backed kind such as NIMService/Dynamo/a vendor CR
// onto this cluster) keeps its controller-runtime watch/informer registered for the
// life of the process. If that CRD is later deleted, or updated to no longer serve
// the version backing that GVK, the informer's reflector retries list/watch against
// the now-nonexistent resource forever, spamming "failed to list ... the server
// could not find the requested resource" errors.
func WatchWorkloadClusterCRDDeletions(ctx context.Context, mgr controllerruntime.Manager, factory *ControllerFactory) error {
	if err := extensionsv1.AddToScheme(mgr.GetScheme()); err != nil {
		return fmt.Errorf("cannot install apiextensions v1 scheme: %w", err)
	}

	informer, err := mgr.GetCache().GetInformer(ctx, &extensionsv1.CustomResourceDefinition{})
	if err != nil {
		return fmt.Errorf("getting CRD informer from workload cluster cache failed: %w", err)
	}
	sharedInformer, ok := informer.(cache.SharedIndexInformer)
	if !ok {
		return fmt.Errorf("workload cluster CRD informer does not implement SharedIndexInformer")
	}

	_, err = sharedInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldCrd, ok := oldObj.(*extensionsv1.CustomResourceDefinition)
			if !ok {
				klog.Errorf("unexpected old object type in workload cluster CRD update handler: %T", oldObj)
				return
			}
			newCrd, ok := newObj.(*extensionsv1.CustomResourceDefinition)
			if !ok {
				klog.Errorf("unexpected new object type in workload cluster CRD update handler: %T", newObj)
				return
			}
			removeControllersForCRDUpdate(ctx, mgr.GetCache(), factory, oldCrd, newCrd)
		},
		DeleteFunc: func(obj interface{}) {
			crd, ok := obj.(*extensionsv1.CustomResourceDefinition)
			if !ok {
				tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
				if !ok {
					klog.Errorf("unexpected object type in workload cluster CRD delete handler: %T", obj)
					return
				}
				crd, ok = tombstone.Obj.(*extensionsv1.CustomResourceDefinition)
				if !ok {
					klog.Errorf("unexpected tombstone object type in workload cluster CRD delete handler: %T", tombstone.Obj)
					return
				}
			}
			removeControllersForDeletedCRD(ctx, mgr.GetCache(), factory, crd)
		},
	})
	if err != nil {
		return fmt.Errorf("adding workload cluster CRD event handler failed: %w", err)
	}
	return nil
}

// removeControllersForDeletedCRD stops watching every GVK backed by crd, since none
// of them are served any more once the CRD itself is gone.
func removeControllersForDeletedCRD(ctx context.Context, cacheHandle informerRemover, factory *ControllerFactory, crd *extensionsv1.CustomResourceDefinition) {
	if isElotlCrd(crd) {
		return
	}
	removeControllersForGvks(ctx, cacheHandle, factory, crd.Name, getGVKsFromCrd(crd))
}

// removeControllersForCRDUpdate stops watching any GVK backed by crd that was served
// before the update but is no longer served after it -- e.g. a version removed from
// spec.versions, or left in place but flipped to served: false. Without this, only a
// full CRD deletion is handled, and dropping a served version via update leaves the
// status controller + informer watching a now-unserved GVK: the same eternal
// reflector-error leak as deletion, just triggered by an update instead.
func removeControllersForCRDUpdate(ctx context.Context, cacheHandle informerRemover, factory *ControllerFactory, oldCrd, newCrd *extensionsv1.CustomResourceDefinition) {
	if isElotlCrd(newCrd) {
		return
	}
	newGVKs := getGVKsFromCrd(newCrd)
	dropped := make(map[schema.GroupVersionKind]struct{})
	for gvk := range getGVKsFromCrd(oldCrd) {
		if _, stillServed := newGVKs[gvk]; !stillServed {
			dropped[gvk] = struct{}{}
		}
	}
	removeControllersForGvks(ctx, cacheHandle, factory, newCrd.Name, dropped)
}

// removeControllersForGvks stops watching each gvk in gvks: for each one it atomically
// checks whether a controller is registered, removes the cache-level informer (which
// stops its reflector), and drops the ControllerFactory entry, all under the factory's
// lock -- closing a race where a concurrent AddControllerForGvk could otherwise slip in
// between the check and the informer removal and re-add a controller/informer for a gvk
// that is being torn down. Dropping the factory entry lets a later AddControllerForGvk
// (e.g. the CRD gets reinstalled/re-served and the control plane schedules that kind
// again) start a fresh controller instead of treating the stale one as already present.
func removeControllersForGvks(ctx context.Context, cacheHandle informerRemover, factory *ControllerFactory, crdName string, gvks map[schema.GroupVersionKind]struct{}) {
	for gvk := range gvks {
		removed, err := factory.CheckAndRemoveControllerForGvk(gvk, func() error {
			return cacheHandle.RemoveInformer(ctx, newEmptyUnstructured(gvk))
		})
		if err != nil {
			klog.Errorf("failed to remove informer for %s after CRD %s change: %v", gvk, crdName, err)
			continue
		}
		if removed {
			klog.Infof("stopped watching %s: backing CRD %s no longer serves it", gvk, crdName)
		}
	}
}
