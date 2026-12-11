/*
Copyright 2018 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dynamicinformer

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/informers"
)

// DynamicSharedInformerFactory provides access to a shared informer and lister for dynamic client
type DynamicSharedInformerFactory interface {
	Start(ctx context.Context)
	// ForResource returns a GenericInformer and a boolean for the gvr.
	// The boolean is true if it's a new informer in the factory, or false if the informer already exists
	ForResource(gvr schema.GroupVersionResource) (informers.GenericInformer, bool)
	// HasResource reports whether an informer is already registered for the given GVR.
	HasResource(gvr schema.GroupVersionResource) bool
	WaitForCacheSync(stopCh <-chan struct{}) map[schema.GroupVersionResource]bool
	RemoveResource(gvr schema.GroupVersionResource)
}

// TweakListOptionsFunc defines the signature of a helper function
// that wants to provide more listing options to API
type TweakListOptionsFunc func(*metav1.ListOptions)
