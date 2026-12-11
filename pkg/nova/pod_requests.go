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
	"time"

	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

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

// PodRequestsAndLimits returns a dictionary of all defined resources summed up for all
// containers of the pod. If pod overhead is non-nil, the pod overhead is added to the
// total container resource requests and to the total container limits which have a
// non-zero quantity.
func PodRequestsAndLimits(podSpec *corev1.PodSpec) (reqs, limits corev1.ResourceList) {
	reqs, limits = corev1.ResourceList{}, corev1.ResourceList{}
	for _, container := range podSpec.Containers {
		addResourceList(reqs, container.Resources.Requests)
		addResourceList(limits, container.Resources.Limits)
	}
	// init containers define the minimum of any resource
	for _, container := range podSpec.InitContainers {
		maxResourceList(reqs, container.Resources.Requests)
		maxResourceList(limits, container.Resources.Limits)
	}

	// Add overhead for running a pod to the sum of requests and to non-zero limits:
	if podSpec.Overhead != nil {
		addResourceList(reqs, podSpec.Overhead)

		for name, quantity := range podSpec.Overhead {
			if value, ok := limits[name]; ok && !value.IsZero() {
				value.Add(quantity)
				limits[name] = value
			}
		}
	}
	return
}

func getPodResClaimNames(podSpec *corev1.PodSpec) (rcNames, rcTemplateNames []string) {
	rcNames = make([]string, 0)
	rcTemplateNames = make([]string, 0)

	for _, podResClaim := range podSpec.ResourceClaims {
		klog.V(4).Infof("Got pod ResClaim: %+v", podResClaim)
		// Exactly one of ResourceClaimName and ResourceClaimTemplateName is set
		if podResClaim.ResourceClaimName != nil {
			rcNames = append(rcNames, *podResClaim.ResourceClaimName)
		} else {
			rcTemplateNames = append(rcTemplateNames, *podResClaim.ResourceClaimTemplateName)
		}
	}

	return
}

// isPermanentFetchError reports whether err, from fetching a DRA object from the control plane, won't go away
// on retry: the object doesn't exist, the control plane doesn't serve its API, Nova isn't allowed to read it,
// or the request is invalid (e.g. a malformed name).
func isPermanentFetchError(err error) bool {
	return apierrors.IsNotFound(err) || meta.IsNoMatchError(err) || apierrors.IsForbidden(err) ||
		apierrors.IsUnauthorized(err) || apierrors.IsBadRequest(err) || apierrors.IsInvalid(err)
}

// claimsFetchTimeout bounds fetching pods' DRA claims, e.g. from an unresponsive API server, or a cache-backed
// reader waiting for an informer that can't sync, so the reconcile is retried rather than hung.
var claimsFetchTimeout = 30 * time.Second // a variable for tests

// claimFetcher fetches pods' DRA claims and claim templates from the control plane. It caches what it fetches,
// errors included, so that, shared by the fetches of one reconcile (see withClaimFetcher), it reads each once.
// It is not safe for concurrent use.
type claimFetcher struct {
	reader               client.Reader
	mapper               meta.RESTMapper
	claims               map[types.NamespacedName]fetchedClaim
	templates            map[types.NamespacedName]fetchedTemplate
	channelTemplateNames map[string]fetchedNames // by namespace; listed only if a template is missing
}

type fetchedClaim struct {
	claim resourcev1.ResourceClaim
	err   error
}

type fetchedTemplate struct {
	template resourcev1.ResourceClaimTemplate
	err      error
}

type fetchedNames struct {
	names map[string]struct{}
	err   error
}

func newClaimFetcher(reader client.Reader, mapper meta.RESTMapper) *claimFetcher {
	return &claimFetcher{
		reader:               reader,
		mapper:               mapper,
		claims:               make(map[types.NamespacedName]fetchedClaim),
		templates:            make(map[types.NamespacedName]fetchedTemplate),
		channelTemplateNames: make(map[string]fetchedNames),
	}
}

type claimFetcherKey struct{}

// withClaimFetcher returns ctx carrying f, for the claim fetches made with it to share (see claimFetcherFrom).
func withClaimFetcher(ctx context.Context, f *claimFetcher) context.Context {
	return context.WithValue(ctx, claimFetcherKey{}, f)
}

// claimFetcherFrom returns the claimFetcher ctx carries, or nil.
func claimFetcherFrom(ctx context.Context) *claimFetcher {
	f, _ := ctx.Value(claimFetcherKey{}).(*claimFetcher)
	return f
}

// computeDomainGroupKind identifies NVIDIA's ComputeDomain objects, which Nova schedules (see ComputeDomainKind).
var computeDomainGroupKind = schema.GroupKind{Group: "resource.nvidia.com", Kind: ComputeDomainKind}

// computeDomainChannelTemplateNames returns the names of the channel ResourceClaimTemplates declared by the
// ComputeDomains in namespace. Such a template is created by NVIDIA's ComputeDomain controller in the
// workload cluster, so it doesn't exist on the control plane. If ComputeDomains permanently can't be listed
// (e.g. their CRD isn't installed), there are none; any other error is returned.
func (f *claimFetcher) computeDomainChannelTemplateNames(ctx context.Context, namespace string) (map[string]struct{}, error) {
	if fetched, ok := f.channelTemplateNames[namespace]; ok {
		return fetched.names, fetched.err
	}
	names := map[string]struct{}{}
	list := &unstructured.UnstructuredList{}
	// List at whichever version the control plane serves, rather than assume one.
	mapping, err := f.mapper.RESTMapping(computeDomainGroupKind)
	if err == nil {
		list.SetGroupVersionKind(mapping.GroupVersionKind.GroupVersion().WithKind(ComputeDomainKind + "List"))
		err = f.reader.List(ctx, list, client.InNamespace(namespace))
	}
	switch {
	case err == nil:
	case !isPermanentFetchError(err):
		err = fmt.Errorf("listing ComputeDomains in namespace %s: %w", namespace, err)
		f.channelTemplateNames[namespace] = fetchedNames{err: err}
		return nil, err
	case meta.IsNoMatchError(err):
		klog.V(4).Infof("Cannot list ComputeDomains in namespace %s: %s", namespace, err)
	default:
		// E.g. not permitted: workloads using ComputeDomain channel templates won't be placed.
		warnDRARateLimited("computedomains/"+namespace, "Cannot list ComputeDomains in namespace %s: %s", namespace, err)
	}
	for _, computeDomain := range list.Items {
		name, found, _ := unstructured.NestedString(computeDomain.Object, "spec", "channel", "resourceClaimTemplate", "name")
		if found && name != "" {
			names[name] = struct{}{}
		}
	}
	f.channelTemplateNames[namespace] = fetchedNames{names: names}
	return names, nil
}

// claim fetches a ResourceClaim, used for shared GPUs.
func (f *claimFetcher) claim(ctx context.Context, key types.NamespacedName) (resourcev1.ResourceClaim, error) {
	if fetched, ok := f.claims[key]; ok {
		return fetched.claim, fetched.err
	}
	var fetched fetchedClaim
	if err := f.reader.Get(ctx, key, &fetched.claim); err != nil {
		fetched = fetchedClaim{err: fmt.Errorf("fetching resource claim %s: %w", key, err)}
		if isPermanentFetchError(err) {
			warnDRARateLimited("unresolved-claim/"+key.String(), "Cannot fetch resource claim %s: %s", key, err)
		}
	} else {
		klog.V(4).Infof("Got resource claim for %s: %+v", key, fetched.claim)
	}
	f.claims[key] = fetched
	return fetched.claim, fetched.err
}

// template fetches a ResourceClaimTemplate, used for exclusive GPUs. A template that doesn't exist is returned
// empty, without error, if it is a ComputeDomain's channel template (see computeDomainChannelTemplateNames): it
// requests only an IMEX channel, which Nova accepts without a capacity check, as it does an empty template.
func (f *claimFetcher) template(ctx context.Context, key types.NamespacedName) (resourcev1.ResourceClaimTemplate, error) {
	if fetched, ok := f.templates[key]; ok {
		return fetched.template, fetched.err
	}
	var fetched fetchedTemplate
	if err := f.reader.Get(ctx, key, &fetched.template); err != nil {
		fetched = fetchedTemplate{err: fmt.Errorf("fetching resource claim template %s: %w", key, err)}
		if apierrors.IsNotFound(err) {
			channelTemplateNames, listErr := f.computeDomainChannelTemplateNames(ctx, key.Namespace)
			if listErr != nil {
				fetched.err = listErr // whether it's a ComputeDomain channel template is unknown for now
			} else if _, ok := channelTemplateNames[key.Name]; ok {
				klog.V(4).Infof("Resource claim template %s is a ComputeDomain channel template", key)
				fetched.err = nil
			}
		}
		if fetched.err != nil && isPermanentFetchError(fetched.err) {
			warnDRARateLimited("unresolved-template/"+key.String(),
				"Cannot fetch resource claim template %s: %s", key, err)
		}
	} else {
		klog.V(4).Infof("Got resource claim template for %s: %+v", key, fetched.template)
	}
	f.templates[key] = fetched
	return fetched.template, fetched.err
}

// populatePodRequestClaims fetches podReq's claims and claim templates. Those that can't be fetched are left
// empty and counted in PodClaims.Unresolved; errors that may be transient (see isPermanentFetchError) are also
// returned, since Nova can't judge fit without them. The rest are populated even so, so callers that go ahead
// despite the error (e.g. to reserve capacity) keep them.
func (f *claimFetcher) populatePodRequestClaims(ctx context.Context, podReq *PodRequest) error {
	resClaimNames, resClaimTemplateNames := getPodResClaimNames(podReq.PodSpec)
	if len(resClaimNames) == 0 && len(resClaimTemplateNames) == 0 {
		return nil
	}

	namespace := getPodRequestNamespace(podReq)
	var errs []error
	permanent, transient := 0, 0
	record := func(err error) {
		switch {
		case err == nil:
		case isPermanentFetchError(err):
			permanent++
		default:
			transient++
			errs = append(errs, err)
		}
	}
	podClaims := PodClaims{
		ResClaims:         make([]resourcev1.ResourceClaim, len(resClaimNames)),
		ResClaimTemplates: make([]resourcev1.ResourceClaimTemplate, len(resClaimTemplateNames)),
	}
	for i, name := range resClaimNames {
		var err error
		podClaims.ResClaims[i], err = f.claim(ctx, types.NamespacedName{Namespace: namespace, Name: name})
		record(err)
	}
	for i, name := range resClaimTemplateNames {
		var err error
		podClaims.ResClaimTemplates[i], err = f.template(ctx, types.NamespacedName{Namespace: namespace, Name: name})
		record(err)
	}
	podClaims.Unresolved = permanent + transient
	if ignoresAllDRADeviceClasses() {
		// Claims missing from the control plane are accepted, as empty; those that may be fetched later aren't.
		podClaims.Unresolved = transient
	}
	podReq.Claims = &podClaims
	return errors.Join(errs...)
}

// populate fetches the DRA claims and claim templates podReqs' pods use. f's reader should read the API server
// directly, rather than a cache, so that e.g. not being permitted to read claims is reported as such. If any
// can't be fetched for a reason that may be transient (see isPermanentFetchError), it returns a
// *ClaimsFetchError, rather than have fit judged on incomplete information, so the caller can retry. Every pod
// request's claims are still populated, those that couldn't be fetched counted in PodClaims.Unresolved.
func (f *claimFetcher) populate(ctx context.Context, podReqs []*PodRequest) error {
	ctx, cancel := context.WithTimeout(ctx, claimsFetchTimeout)
	defer cancel()
	var errs []error
	for _, podReq := range podReqs {
		if err := f.populatePodRequestClaims(ctx, podReq); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return &ClaimsFetchError{err: errors.Join(errs...)}
	}
	return nil
}

// ClaimsFetchError reports that DRA claims or claim templates couldn't be fetched for a reason that may be
// transient (see isPermanentFetchError), so whether pods fit is unknown for now and placement should be retried.
type ClaimsFetchError struct {
	err error
}

func (e *ClaimsFetchError) Error() string {
	return "cannot fetch DRA claims: " + e.err.Error()
}

func (e *ClaimsFetchError) Unwrap() error {
	return e.err
}
