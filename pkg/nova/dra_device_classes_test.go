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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func exactDeviceRequest(name, devClass string) resourcev1.DeviceRequest {
	return resourcev1.DeviceRequest{Name: name, Exactly: &resourcev1.ExactDeviceRequest{
		DeviceClassName: devClass, AllocationMode: "ExactCount", Count: 1,
	}}
}

func TestCanNodeHostClaims_DeviceClasses(t *testing.T) {
	t.Cleanup(func() { SetIgnoredDRADeviceClasses(nil) })

	const customClass = "custom-gpu.example.com"
	canHost := func(requests ...resourcev1.DeviceRequest) bool {
		template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: requests}},
		}}
		ok, _, _ := canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0"), nil,
			&PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}}, 1, nil)
		return ok
	}
	firstAvailable := func(devClasses ...string) resourcev1.DeviceRequest {
		request := resourcev1.DeviceRequest{Name: "req"}
		for _, devClass := range devClasses {
			request.FirstAvailable = append(request.FirstAvailable, resourcev1.DeviceSubRequest{
				Name: devClass, DeviceClassName: devClass, AllocationMode: "ExactCount", Count: 1,
			})
		}
		return request
	}

	t.Run("unknown device class is unsatisfiable", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		assert.False(t, canHost(exactDeviceRequest("req", customClass)))
		assert.False(t, canHost(exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass),
			exactDeviceRequest("custom", customClass)))
	})

	t.Run("ComputeDomain device classes are accepted", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		assert.True(t, canHost(exactDeviceRequest("channel", NvidiaDRAComputeDomainChannelDeviceClass)))
		assert.True(t, canHost(exactDeviceRequest("daemon", NvidiaDRAComputeDomainDaemonDeviceClass)))
		assert.True(t, canHost(exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass),
			exactDeviceRequest("channel", NvidiaDRAComputeDomainChannelDeviceClass)))
	})

	t.Run("configured device class is accepted", func(t *testing.T) {
		SetIgnoredDRADeviceClasses([]string{" other.example.com", customClass + " ", ""})
		assert.True(t, canHost(exactDeviceRequest("req", customClass)))
		assert.False(t, canHost(exactDeviceRequest("req", "unlisted.example.com")))
	})

	t.Run("wildcard accepts every device class", func(t *testing.T) {
		SetIgnoredDRADeviceClasses([]string{IgnoreAllDRADeviceClasses})
		assert.True(t, canHost(exactDeviceRequest("req", customClass)))
	})

	t.Run("known device class still requires capacity when wildcard is set", func(t *testing.T) {
		SetIgnoredDRADeviceClasses([]string{IgnoreAllDRADeviceClasses})
		assert.False(t, canHost(exactDeviceRequest("a", NvidiaDRAGPUDeviceClass),
			exactDeviceRequest("b", NvidiaDRAGPUDeviceClass)))
	})

	t.Run("first available falls through an unknown device class", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		assert.True(t, canHost(firstAvailable(customClass, NvidiaDRAGPUDeviceClass)))
		assert.False(t, canHost(firstAvailable(customClass, NvidiaDRAMIGDeviceClass)))
	})

	t.Run("first available with a configured device class is accepted", func(t *testing.T) {
		SetIgnoredDRADeviceClasses([]string{customClass})
		assert.True(t, canHost(firstAvailable(customClass, NvidiaDRAMIGDeviceClass)))
	})

	t.Run("first available stops at a configured device class without consuming later subrequests", func(t *testing.T) {
		SetIgnoredDRADeviceClasses([]string{customClass})
		// The node's only GPU must remain available for the second request.
		assert.True(t, canHost(firstAvailable(customClass, NvidiaDRAGPUDeviceClass),
			exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass)))
	})

	allMode := func(devClass string) resourcev1.DeviceRequest {
		return resourcev1.DeviceRequest{Name: "all", Exactly: &resourcev1.ExactDeviceRequest{
			DeviceClassName: devClass, AllocationMode: "All",
		}}
	}

	t.Run("all allocation mode takes every matching device and needs at least one", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		assert.True(t, canHost(allMode(NvidiaDRAGPUDeviceClass)))
		assert.False(t, canHost(allMode(NvidiaDRAGPUDeviceClass), exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass)),
			"the all request took the node's only GPU")
		assert.False(t, canHost(allMode(NvidiaDRAMIGDeviceClass)), "node has no MIG devices")
		assert.False(t, canHost(allMode(customClass)))
	})

	t.Run("all allocation mode fits at most one replica per node", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{allMode(NvidiaDRAGPUDeviceClass)},
			}},
		}}
		claims := &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}}
		ok, _, _ := canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0", "gpu-1"), nil, claims, 1, nil)
		assert.True(t, ok)
		ok, _, _ = canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0", "gpu-1"), nil, claims, 2, nil)
		assert.False(t, ok)
		ok, consumed, _ := canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0", "gpu-1"), nil, claims, 0, nil)
		assert.True(t, ok)
		assert.Empty(t, consumed[NvidiaDRAGPUDeviceClass].Devices, "0 replicas consume no devices")
	})

	t.Run("all allocation mode fails if any matching device in the node's capacity is in use", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{allMode(NvidiaDRAGPUDeviceClass)},
			}},
		}}
		claims := &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}}
		capacity := gpuDeviceSlice("n1", "gpu-0", "gpu-1")
		ok, _, _ := canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0", "gpu-1"), capacity, claims, 1, nil)
		assert.True(t, ok)
		ok, _, _ = canNodeHostClaims(gpuDeviceSlice("n1", "gpu-1"), capacity, claims, 1, nil)
		assert.False(t, ok, "gpu-0 is allocated")
	})

	t.Run("all allocation mode ignores in-use devices its selectors don't match", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		gpu := func(name, product string) resourcev1.Device {
			return resourcev1.Device{Name: name, Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
				"type":        {StringValue: ptr.To(NvidiaDRAGPUDeviceType)},
				"productName": {StringValue: ptr.To(product)},
			}}
		}
		slices := func(devices ...resourcev1.Device) map[string]resourcev1.ResourceSliceSpec {
			spec := gpuDeviceSlice("n1")
			s := spec[NvidiaDRAGPUDeviceClass]
			s.Devices = devices
			spec[NvidiaDRAGPUDeviceClass] = s
			return spec
		}
		request := allMode(NvidiaDRAGPUDeviceClass)
		request.Exactly.Selectors = []resourcev1.DeviceSelector{{CEL: &resourcev1.CELDeviceSelector{
			Expression: `device.attributes["gpu.nvidia.com"].productName == "Tesla T4"`,
		}}}
		template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{
				Requests: []resourcev1.DeviceRequest{request},
			}},
		}}
		claims := &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}}
		capacity := slices(gpu("gpu-0", "Tesla T4"), gpu("gpu-1", "NVIDIA L4"), gpu("gpu-2", "Tesla T4"))

		ok, _, _ := canNodeHostClaims(slices(gpu("gpu-0", "Tesla T4"), gpu("gpu-2", "Tesla T4")), capacity, claims, 1, nil)
		assert.True(t, ok, "only the unmatched L4 is in use")
		ok, _, _ = canNodeHostClaims(slices(gpu("gpu-0", "Tesla T4"), gpu("gpu-1", "NVIDIA L4")), capacity, claims, 1, nil)
		assert.False(t, ok, "a matched T4 is in use")
	})

	t.Run("known device class with an unsupported allocation mode needs a device of the class", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		futureMode := func(devClass string) resourcev1.DeviceRequest {
			return resourcev1.DeviceRequest{Name: "future", Exactly: &resourcev1.ExactDeviceRequest{
				DeviceClassName: devClass, AllocationMode: "Future",
			}}
		}
		assert.True(t, canHost(futureMode(NvidiaDRAGPUDeviceClass)))
		assert.False(t, canHost(futureMode(NvidiaDRAMIGDeviceClass)), "node has no MIG devices")
	})

	t.Run("first available skips an unsupported allocation mode for a class the node lacks", func(t *testing.T) {
		SetIgnoredDRADeviceClasses(nil)
		request := resourcev1.DeviceRequest{Name: "req", FirstAvailable: []resourcev1.DeviceSubRequest{
			{Name: "mig", DeviceClassName: NvidiaDRAMIGDeviceClass, AllocationMode: "All"},
			{Name: "gpu", DeviceClassName: NvidiaDRAGPUDeviceClass, AllocationMode: "ExactCount", Count: 1},
		}}
		assert.True(t, canHost(request))
		// The second subrequest consumed the node's only GPU.
		assert.False(t, canHost(request, exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass)))
	})
}

func TestCanNodeHostPods_IgnoredClaimsOnNodeWithoutSlices(t *testing.T) {
	t.Cleanup(func() { SetIgnoredDRADeviceClasses(nil) })
	SetIgnoredDRADeviceClasses([]string{"custom-gpu.example.com"})

	podReq := func(requests ...resourcev1.DeviceRequest) *PodRequest {
		template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: requests}},
		}}
		return &PodRequest{
			Name: "pod",
			PodSpec: &v1.PodSpec{Containers: []v1.Container{{Resources: v1.ResourceRequirements{
				Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")},
			}}}},
			Replicas: 1,
			Claims:   &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}},
		}
	}
	node := func() *NodeResource { return &NodeResource{name: "n1", cpu: 1000, mem: 1 << 30} }

	canHost, _ := canNodeHostPods(podReq(
		exactDeviceRequest("channel", NvidiaDRAComputeDomainChannelDeviceClass)), node(), nil)
	assert.Equal(t, int32(1), canHost)
	canHost, _ = canNodeHostPods(podReq(exactDeviceRequest("custom", "custom-gpu.example.com")), node(), nil)
	assert.Equal(t, int32(1), canHost)
	canHost, _ = canNodeHostPods(podReq(exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass)), node(), nil)
	assert.Equal(t, int32(0), canHost)

	firstAvailable := resourcev1.DeviceRequest{Name: "req", FirstAvailable: []resourcev1.DeviceSubRequest{
		{Name: "gpu", DeviceClassName: NvidiaDRAGPUDeviceClass, AllocationMode: "ExactCount", Count: 1},
		{Name: "custom", DeviceClassName: "custom-gpu.example.com", AllocationMode: "ExactCount", Count: 1},
	}}
	canHost, _ = canNodeHostPods(podReq(firstAvailable), node(), nil)
	assert.Equal(t, int32(1), canHost, "the ignored subrequest can be satisfied without slices")

	// A pod sharing a GPU claim already accounted for elsewhere must run where its GPU was allocated.
	sharedClaim := resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "shared"},
		Spec:       resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
	}
	sharedPodReq := podReq()
	sharedPodReq.Claims = &PodClaims{ResClaims: []resourcev1.ResourceClaim{sharedClaim}}
	canHost, _ = canNodeHostPods(sharedPodReq, node(), map[string]struct{}{"ns:shared": {}})
	assert.Equal(t, int32(0), canHost)

	SetIgnoredDRADeviceClasses([]string{IgnoreAllDRADeviceClasses})
	canHost, _ = canNodeHostPods(podReq(exactDeviceRequest("gpu", NvidiaDRAGPUDeviceClass)), node(), nil)
	assert.Equal(t, int32(0), canHost, "GPU requests are checked against capacity even with the wildcard")

	SetIgnoredDRADeviceClasses(nil)
	unresolvedPodReq := podReq()
	unresolvedPodReq.Claims = &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{}}, Unresolved: 1}
	canHost, _ = canNodeHostPods(unresolvedPodReq, node(), nil)
	assert.Equal(t, int32(0), canHost, "a claim template that couldn't be fetched can't be checked")
	gpuNode := node()
	gpuNode.slicesSpecs = gpuDeviceSlice("n1", "gpu-0")
	canHost, _ = canNodeHostPods(unresolvedPodReq, gpuNode, nil)
	assert.Equal(t, int32(0), canHost, "not even on a node with devices")
}

// computeDomainFakeClient returns a fake control-plane client holding objs and a ComputeDomain "ns/cd" whose
// channel template is "cd-channel".
func computeDomainFakeClient(t *testing.T, objs ...client.Object) client.Client {
	return computeDomainFakeClientAt(t, "v1beta1", objs...)
}

// computeDomainFakeClientAt is computeDomainFakeClient with ComputeDomains served at version.
func computeDomainFakeClientAt(t *testing.T, version string, objs ...client.Object) client.Client {
	computeDomain := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": computeDomainGroupKind.Group + "/" + version,
		"kind":       ComputeDomainKind,
		"metadata":   map[string]any{"namespace": "ns", "name": "cd"},
		"spec": map[string]any{"channel": map[string]any{
			"resourceClaimTemplate": map[string]any{"name": "cd-channel"},
		}},
	}}
	scheme := runtime.NewScheme()
	assert.NoError(t, clientgoscheme.AddToScheme(scheme))
	computeDomainGV := schema.GroupVersion{Group: computeDomainGroupKind.Group, Version: version}
	scheme.AddKnownTypeWithName(computeDomainGV.WithKind(ComputeDomainKind), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(computeDomainGV.WithKind(ComputeDomainKind+"List"), &unstructured.UnstructuredList{})
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{computeDomainGV})
	mapper.Add(computeDomainGV.WithKind(ComputeDomainKind), meta.RESTScopeNamespace)
	return runtimefake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).
		WithObjects(append(objs, computeDomain)...).Build()
}

func TestPopulatePodRequestClaims_CountsUnresolved(t *testing.T) {
	present := &resourcev1.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "present"},
		Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
		},
	}
	// The ComputeDomain's channel template is created in the workload cluster, so it's missing here.
	c := computeDomainFakeClient(t, present)
	podReq := &PodRequest{
		Name: "deployment:app:ns",
		PodSpec: &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{
			{Name: "a", ResourceClaimTemplateName: ptr.To("present")},
			{Name: "b", ResourceClaimTemplateName: ptr.To("cd-channel")},
			{Name: "c", ResourceClaimTemplateName: ptr.To("missing")},
			{Name: "d", ResourceClaimName: ptr.To("missing-claim")},
		}},
		Replicas: 1,
	}

	assert.NoError(t, newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq}))

	assert.Equal(t, 2, podReq.Claims.Unresolved, "the missing template and claim")
	assert.Len(t, podReq.Claims.ResClaimTemplates, 3)
	assert.Len(t, podReq.Claims.ResClaims, 1)
	assert.Empty(t, podReq.Claims.ResClaimTemplates[1].Spec.Spec.Devices.Requests,
		"the ComputeDomain's channel template requests nothing Nova checks")
}

func TestPopulatePodRequestClaims_ComputeDomainChannelFitsWithoutSlices(t *testing.T) {
	c := computeDomainFakeClient(t)
	// GPUs come from the device plugin; the DRA driver only provides the ComputeDomain channel.
	podReq := &PodRequest{
		Name: "deployment:app:ns",
		PodSpec: &v1.PodSpec{
			ResourceClaims: []v1.PodResourceClaim{{Name: "channel", ResourceClaimTemplateName: ptr.To("cd-channel")}},
			Containers: []v1.Container{{Resources: v1.ResourceRequirements{
				Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")},
			}}},
		},
		Replicas: 1,
	}

	assert.NoError(t, newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq}))

	canHost, _ := canNodeHostPods(podReq, &NodeResource{name: "n1", cpu: 1000, mem: 1 << 30}, nil)
	assert.Equal(t, int32(1), canHost)
}

func TestWarnDRARateLimited(t *testing.T) {
	const key = "test-key"
	t.Cleanup(func() { draWarningLastLogged.Remove(key) })

	warnDRARateLimited(key, "first")
	first, ok := draWarningLastLogged.Get(key)
	assert.True(t, ok)

	warnDRARateLimited(key, "repeat within the interval")
	repeat, _ := draWarningLastLogged.Get(key)
	assert.Equal(t, first, repeat, "a repeat within the interval must not be logged as a warning")

	stale := first.(time.Time).Add(-draWarningInterval)
	draWarningLastLogged.Add(key, stale)
	warnDRARateLimited(key, "repeat after the interval")
	after, _ := draWarningLastLogged.Get(key)
	assert.True(t, after.(time.Time).After(stale), "a repeat after the interval must be logged as a warning")
}

func TestPopulatePodRequestClaims_ReturnsTransientErrors(t *testing.T) {
	transient := errors.New("connection refused")
	// The template is a ComputeDomain's channel template, but a transient error must not be mistaken for
	// it not existing on the control plane.
	c := interceptor.NewClient(computeDomainFakeClient(t).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*resourcev1.ResourceClaimTemplate); ok {
				return transient
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	podReq := &PodRequest{
		Name: "deployment:app:ns",
		PodSpec: &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{
			{Name: "channel", ResourceClaimTemplateName: ptr.To("cd-channel")},
		}},
		Replicas: 1,
	}

	err := newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq})

	assert.ErrorIs(t, err, transient)
	assert.Equal(t, 1, podReq.Claims.Unresolved, "not mistaken for a ComputeDomain channel template")
}

func TestPopulatePodRequestClaims_PermanentErrorsAreUnresolved(t *testing.T) {
	gr := resourcev1.Resource("resourceclaimtemplates")
	for name, permanent := range map[string]error{
		"forbidden":    apierrors.NewForbidden(gr, "gpu", errors.New("denied")),
		"unauthorized": apierrors.NewUnauthorized("no credentials"),
		"bad request":  apierrors.NewBadRequest("malformed name"),
		"invalid":      apierrors.NewInvalid(resourcev1.SchemeGroupVersion.WithKind("ResourceClaimTemplate").GroupKind(), "gpu", nil),
	} {
		t.Run(name, func(t *testing.T) {
			c := interceptor.NewClient(computeDomainFakeClient(t).(client.WithWatch), interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*resourcev1.ResourceClaimTemplate); ok {
						return permanent
					}
					return c.Get(ctx, key, obj, opts...)
				},
			})
			podReq := &PodRequest{
				Name:     "deployment:app:ns",
				PodSpec:  &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To("gpu")}}},
				Replicas: 1,
			}

			assert.NoError(t, newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq}))
			assert.Equal(t, 1, podReq.Claims.Unresolved)
		})
	}
}

func TestPopulatePodRequestClaims_TimesOut(t *testing.T) {
	defer func(timeout time.Duration) { claimsFetchTimeout = timeout }(claimsFetchTimeout)
	claimsFetchTimeout = 10 * time.Millisecond
	// A cache waiting for an informer that can't sync blocks until the context is done.
	c := interceptor.NewClient(computeDomainFakeClient(t).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	podReq := &PodRequest{
		Name:     "deployment:app:ns",
		PodSpec:  &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To("gpu")}}},
		Replicas: 1,
	}

	err := newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq})

	var claimsErr *ClaimsFetchError
	assert.True(t, errors.As(err, &claimsErr))
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestPopulatePodRequestClaims_ComputeDomainListing(t *testing.T) {
	newPodReq := func(name, template string) *PodRequest {
		return &PodRequest{
			Name:     "deployment:" + name + ":ns",
			PodSpec:  &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{{Name: "c", ResourceClaimTemplateName: ptr.To(template)}}},
			Replicas: 1,
		}
	}

	t.Run("listed once for all pod requests", func(t *testing.T) {
		lists := 0
		c := interceptor.NewClient(computeDomainFakeClient(t).(client.WithWatch), interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				lists++
				return c.List(ctx, list, opts...)
			},
		})
		podReqs := []*PodRequest{newPodReq("a", "cd-channel"), newPodReq("b", "missing")}

		assert.NoError(t, newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), podReqs))
		assert.Equal(t, 1, lists)
		assert.Equal(t, 0, podReqs[0].Claims.Unresolved)
		assert.Equal(t, 1, podReqs[1].Claims.Unresolved)
	})

	t.Run("a transient listing error is returned, and other pod requests are still populated", func(t *testing.T) {
		transient := errors.New("timeout")
		c := interceptor.NewClient(computeDomainFakeClient(t).(client.WithWatch), interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				return transient
			},
		})
		gpuTemplate := &resourcev1.ResourceClaimTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "gpu"}}
		assert.NoError(t, c.Create(context.Background(), gpuTemplate))
		podReqs := []*PodRequest{newPodReq("a", "cd-channel"), newPodReq("b", "gpu")}

		err := newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), podReqs)

		assert.ErrorIs(t, err, transient)
		assert.Equal(t, 1, podReqs[0].Claims.Unresolved)
		assert.NotNil(t, podReqs[1].Claims)
		assert.Equal(t, 0, podReqs[1].Claims.Unresolved)
	})
}

func TestPopulatePodRequestClaims_ComputeDomainAtServedVersion(t *testing.T) {
	c := computeDomainFakeClientAt(t, "v1")
	podReq := &PodRequest{
		Name:     "deployment:app:ns",
		PodSpec:  &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{{Name: "c", ResourceClaimTemplateName: ptr.To("cd-channel")}}},
		Replicas: 1,
	}

	assert.NoError(t, newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq}))
	assert.Equal(t, 0, podReq.Claims.Unresolved)
}

func TestCanNodeHostClaims_SharedAllClaimMayHoldItsDevices(t *testing.T) {
	allRequest := []resourcev1.DeviceRequest{{Name: "all", Exactly: &resourcev1.ExactDeviceRequest{
		DeviceClassName: NvidiaDRAGPUDeviceClass, AllocationMode: "All",
	}}}
	capacity := gpuDeviceSlice("n1", "gpu-0", "gpu-1")
	// The claim already holds both GPUs, so none are available.
	available := gpuDeviceSlice("n1")

	shared := &PodClaims{ResClaims: []resourcev1.ResourceClaim{{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "shared"},
		Spec:       resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: allRequest}},
	}}}
	ok, _, _ := canNodeHostClaims(available, capacity, shared, 1, nil)
	assert.True(t, ok, "a shared claim's devices in use may be its own")

	template := &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{Spec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: allRequest}},
	}}}}
	ok, _, _ = canNodeHostClaims(available, capacity, template, 1, nil)
	assert.False(t, ok, "a template's claim is allocated anew, so devices in use are others'")

	ok, _, _ = canNodeHostClaims(gpuDeviceSlice("n1"), gpuDeviceSlice("n1"), shared, 1, nil)
	assert.False(t, ok, "the node has no matching device at all")
}

func TestCanNodeHostClaims_AdminAccess(t *testing.T) {
	adminTemplate := func(count int64) *PodClaims {
		return &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{{
				Name: "admin", Exactly: &resourcev1.ExactDeviceRequest{
					DeviceClassName: NvidiaDRAGPUDeviceClass, AllocationMode: "ExactCount", Count: count,
					AdminAccess: ptr.To(true),
				},
			}}}},
		}}}}
	}
	capacity := gpuDeviceSlice("n1", "gpu-0", "gpu-1")

	ok, consumed, _ := canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0", "gpu-1"), capacity, adminTemplate(2), 4, nil)
	assert.True(t, ok, "admin access is shared by all replicas")
	assert.Empty(t, consumed[NvidiaDRAGPUDeviceClass].Devices, "admin access consumes no devices")

	ok, _, _ = canNodeHostClaims(gpuDeviceSlice("n1"), capacity, adminTemplate(2), 1, nil)
	assert.True(t, ok, "admin access can be granted devices in use")

	ok, _, _ = canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0", "gpu-1"), capacity, adminTemplate(3), 1, nil)
	assert.False(t, ok, "the node has only 2 GPUs")
}

func TestPopulatePodRequestClaims_KeepsClaimsFetchedDespiteErrors(t *testing.T) {
	transient := errors.New("service unavailable")
	present := &resourcev1.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "present"},
		Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
		},
	}
	c := interceptor.NewClient(computeDomainFakeClient(t, present).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*resourcev1.ResourceClaim); ok {
				return transient
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	podReq := &PodRequest{
		Name: "deployment:app:ns",
		PodSpec: &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{
			{Name: "a", ResourceClaimTemplateName: ptr.To("present")},
			{Name: "b", ResourceClaimName: ptr.To("shared")},
		}},
		Replicas: 1,
	}

	err := newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq})

	assert.ErrorIs(t, err, transient)
	assert.Equal(t, 1, podReq.Claims.Unresolved)
	assert.NotEmpty(t, podReq.Claims.ResClaimTemplates[0].Spec.Spec.Devices.Requests, "the fetched template is kept")
}

func TestPopulatePodRequestClaims_WildcardAcceptsUnresolvedClaims(t *testing.T) {
	t.Cleanup(func() { SetIgnoredDRADeviceClasses(nil) })
	c := computeDomainFakeClient(t)
	unresolved := func() int {
		podReq := &PodRequest{
			Name:     "deployment:app:ns",
			PodSpec:  &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{{Name: "c", ResourceClaimTemplateName: ptr.To("missing")}}},
			Replicas: 1,
		}
		assert.NoError(t, newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq}))
		return podReq.Claims.Unresolved
	}

	SetIgnoredDRADeviceClasses(nil)
	assert.Equal(t, 1, unresolved())
	SetIgnoredDRADeviceClasses([]string{"custom-gpu.example.com"})
	assert.Equal(t, 1, unresolved(), "only the wildcard accepts unresolved claims")
	SetIgnoredDRADeviceClasses([]string{IgnoreAllDRADeviceClasses})
	assert.Equal(t, 0, unresolved())
}

func TestClaimFetcher_ReadsEachClaimOnce(t *testing.T) {
	present := &resourcev1.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "present"},
		Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
		},
	}
	gets, lists := 0, 0
	c := interceptor.NewClient(computeDomainFakeClient(t, present).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			gets++
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lists++
			return c.List(ctx, list, opts...)
		},
	})
	newPodReqs := func() []*PodRequest {
		podReqs := make([]*PodRequest, 0, 2)
		for _, name := range []string{"a", "b"} {
			podReqs = append(podReqs, &PodRequest{
				Name: "deployment:" + name + ":ns",
				PodSpec: &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{
					{Name: "gpu", ResourceClaimTemplateName: ptr.To("present")},
					{Name: "channel", ResourceClaimTemplateName: ptr.To("cd-channel")},
				}},
				Replicas: 1,
			})
		}
		return podReqs
	}

	f := newClaimFetcher(c, c.RESTMapper())
	assert.NoError(t, f.populate(context.Background(), newPodReqs()))
	podReqs := newPodReqs()
	assert.NoError(t, f.populate(context.Background(), podReqs), "e.g. a later step of the same reconcile")

	assert.Equal(t, 2, gets, "each template is read once")
	assert.Equal(t, 1, lists, "ComputeDomains are listed once")
	assert.NotEmpty(t, podReqs[1].Claims.ResClaimTemplates[0].Spec.Spec.Devices.Requests)
	assert.Equal(t, 0, podReqs[1].Claims.Unresolved)
}

func TestPopulatePodRequestClaims_WildcardKeepsTransientFailuresUnresolved(t *testing.T) {
	t.Cleanup(func() { SetIgnoredDRADeviceClasses(nil) })
	SetIgnoredDRADeviceClasses([]string{IgnoreAllDRADeviceClasses})
	transient := errors.New("service unavailable")
	c := interceptor.NewClient(computeDomainFakeClient(t).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "flaky" {
				return transient
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	podReq := &PodRequest{
		Name: "deployment:app:ns",
		PodSpec: &v1.PodSpec{ResourceClaims: []v1.PodResourceClaim{
			{Name: "a", ResourceClaimTemplateName: ptr.To("missing")},
			{Name: "b", ResourceClaimTemplateName: ptr.To("flaky")},
		}},
		Replicas: 1,
	}

	err := newClaimFetcher(c, c.RESTMapper()).populate(context.Background(), []*PodRequest{podReq})

	assert.ErrorIs(t, err, transient)
	assert.Equal(t, 1, podReq.Claims.Unresolved, "only the missing template is accepted, as empty")
}

func TestCanNodeHostClaims_UnknownClassWarningOnlyWhenToBlame(t *testing.T) {
	const unknown = "blame-test.example.com"
	t.Cleanup(func() {
		draWarningMu.Lock()
		draWarningLastLogged.Remove(unknown)
		draWarningMu.Unlock()
	})
	firstAvailable := func(subrequests ...resourcev1.DeviceSubRequest) *PodClaims {
		return &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{Spec: resourcev1.ResourceClaimTemplateSpec{
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{{
				Name: "req", FirstAvailable: subrequests,
			}}}},
		}}}}
	}
	gpus := resourcev1.DeviceSubRequest{Name: "gpus", DeviceClassName: NvidiaDRAGPUDeviceClass, AllocationMode: "ExactCount", Count: 8}
	other := resourcev1.DeviceSubRequest{Name: "other", DeviceClassName: unknown, AllocationMode: "ExactCount", Count: 1}
	warned := func() bool {
		draWarningMu.Lock()
		defer draWarningMu.Unlock()
		_, ok := draWarningLastLogged.Get(unknown)
		return ok
	}

	ok, _, _ := canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0"), nil, firstAvailable(gpus, other), 1, nil)
	assert.False(t, ok)
	assert.False(t, warned(), "the GPU subrequest may fit on another node")

	ok, _, _ = canNodeHostClaims(gpuDeviceSlice("n1", "gpu-0"), nil, firstAvailable(other), 1, nil)
	assert.False(t, ok)
	assert.True(t, warned())
}

func TestCanNodeHostPods_UnknownClassOnNodeWithoutSlicesWarns(t *testing.T) {
	const unknown = "no-slices-test.example.com"
	t.Cleanup(func() {
		draWarningMu.Lock()
		draWarningLastLogged.Remove(unknown)
		draWarningMu.Unlock()
	})
	template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{
			Requests: []resourcev1.DeviceRequest{exactDeviceRequest("req", unknown)},
		}},
	}}
	podReq := &PodRequest{
		Name: "pod",
		PodSpec: &v1.PodSpec{Containers: []v1.Container{{Resources: v1.ResourceRequirements{
			Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m")},
		}}}},
		Replicas: 1,
		Claims:   &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}},
	}

	canHost, _ := canNodeHostPods(podReq, &NodeResource{name: "n1", cpu: 1000, mem: 1 << 30}, nil)

	assert.Equal(t, int32(0), canHost)
	draWarningMu.Lock()
	_, warned := draWarningLastLogged.Get(unknown)
	draWarningMu.Unlock()
	assert.True(t, warned, "the operator is told how to have the class accepted")
}
