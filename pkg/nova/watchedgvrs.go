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
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/klog/v2"
)

var WatchedGVRs = []schema.GroupVersionResource{
	// Group, Version, Resource
	{Group: "", Version: "v1", Resource: "configmaps"},
	{Group: "", Version: "v1", Resource: "namespaces"},
	{Group: "", Version: "v1", Resource: "persistentvolumeclaims"},
	{Group: "", Version: "v1", Resource: "pods"},
	{Group: "", Version: "v1", Resource: "secrets"},
	{Group: "", Version: "v1", Resource: "serviceaccounts"},
	{Group: "", Version: "v1", Resource: "services"},

	{Group: "apps", Version: "v1", Resource: "daemonsets"},
	{Group: "apps", Version: "v1", Resource: "deployments"},
	{Group: "apps", Version: "v1", Resource: "replicasets"},
	{Group: "apps", Version: "v1", Resource: "statefulsets"},

	{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"},

	{Group: "batch", Version: "v1", Resource: "cronjobs"},
	{Group: "batch", Version: "v1", Resource: "jobs"},

	{Group: "networking.k8s.io", Version: "v1", Resource: "ingressclasses"},
	{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
	{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"},

	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"},

	// admission APIs
	{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "mutatingwebhookconfigurations"},
	{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"},

	{Group: "scheduling.k8s.io", Version: "v1", Resource: "priorityclasses"},

	{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaimtemplates"},
	{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims"},
}

// OptionalWatchedGVRs lists built-in kinds that Nova watches only on API servers that serve them. The
// Workload-Aware Scheduling APIs are off by default in Kubernetes v1.37, and an informer for a resource the
// server does not serve never syncs, which would block scheduler startup.
var OptionalWatchedGVRs = []schema.GroupVersionResource{
	{Group: "scheduling.k8s.io", Version: "v1beta1", Resource: "workloads"},
	{Group: "scheduling.k8s.io", Version: "v1beta1", Resource: "podgroups"},
}

// servedOptionalWatchedGVRs returns the OptionalWatchedGVRs that the API server serves. It returns an error if
// discovery fails for any reason other than the group version not being served, so a transient failure is not
// mistaken for the kinds being unavailable.
func servedOptionalWatchedGVRs(discoveryClient discovery.ServerResourcesInterface) ([]schema.GroupVersionResource, error) {
	served := make([]schema.GroupVersionResource, 0, len(OptionalWatchedGVRs))
	resourcesByGroupVersion := make(map[string]map[string]struct{})
	for _, gvr := range OptionalWatchedGVRs {
		groupVersion := gvr.GroupVersion().String()
		resources, discovered := resourcesByGroupVersion[groupVersion]
		if !discovered {
			resourceList, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("discovering resources of %s: %w", groupVersion, err)
			}
			resources = make(map[string]struct{})
			if err == nil {
				for i := range resourceList.APIResources {
					resources[resourceList.APIResources[i].Name] = struct{}{}
				}
			}
			resourcesByGroupVersion[groupVersion] = resources
		}
		if _, ok := resources[gvr.Resource]; ok {
			served = append(served, gvr)
		}
	}
	return served, nil
}

// How long, and how often, waitForOptionalWatchedGVRs checks for the OptionalWatchedGVRs.
var (
	optionalWatchedGVRsPollInterval = 5 * time.Second
	optionalWatchedGVRsTimeout      = 5 * time.Minute
)

// waitForOptionalWatchedGVRs waits until the API server serves every one of the OptionalWatchedGVRs, and returns
// them. It is for an API server expected to serve them, which may not yet do so when it is restarted with them at
// the same time as the caller. It returns an error if they are not all served within optionalWatchedGVRsTimeout.
func waitForOptionalWatchedGVRs(
	ctx context.Context, discoveryClient discovery.ServerResourcesInterface,
) ([]schema.GroupVersionResource, error) {
	var served []schema.GroupVersionResource
	var lastErr error
	err := wait.PollUntilContextTimeout(ctx, optionalWatchedGVRsPollInterval, optionalWatchedGVRsTimeout, true,
		func(context.Context) (bool, error) {
			served, lastErr = servedOptionalWatchedGVRs(discoveryClient)
			if lastErr == nil && len(served) == len(OptionalWatchedGVRs) {
				return true, nil
			}
			klog.Infof("waiting for the API server to serve %v (served: %v, error: %v)", OptionalWatchedGVRs, served, lastErr)
			return false, nil
		})
	if err != nil {
		return nil, fmt.Errorf("the API server does not serve all of %v (served: %v, last error: %v): %w",
			OptionalWatchedGVRs, served, lastErr, err)
	}
	return served, nil
}
