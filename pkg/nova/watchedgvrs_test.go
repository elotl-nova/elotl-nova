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
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

type fakeResourceDiscovery struct {
	discovery.ServerResourcesInterface
	resources *metav1.APIResourceList
	err       error
}

func (f *fakeResourceDiscovery) ServerResourcesForGroupVersion(string) (*metav1.APIResourceList, error) {
	return f.resources, f.err
}

func TestServedOptionalWatchedGVRs(t *testing.T) {
	workloads := schema.GroupVersionResource{Group: "scheduling.k8s.io", Version: "v1beta1", Resource: "workloads"}
	podGroups := schema.GroupVersionResource{Group: "scheduling.k8s.io", Version: "v1beta1", Resource: "podgroups"}
	notFound := apierrors.NewNotFound(schema.GroupResource{Group: "scheduling.k8s.io"}, "v1beta1")

	testCases := []struct {
		name      string
		discovery *fakeResourceDiscovery
		expected  []schema.GroupVersionResource
		wantErr   bool
	}{
		{
			name: "both served",
			discovery: &fakeResourceDiscovery{resources: &metav1.APIResourceList{
				APIResources: []metav1.APIResource{{Name: "workloads"}, {Name: "podgroups"}},
			}},
			expected: []schema.GroupVersionResource{workloads, podGroups},
		},
		{
			name: "only one served",
			discovery: &fakeResourceDiscovery{resources: &metav1.APIResourceList{
				APIResources: []metav1.APIResource{{Name: "podgroups"}},
			}},
			expected: []schema.GroupVersionResource{podGroups},
		},
		{
			name:      "group version not served",
			discovery: &fakeResourceDiscovery{err: notFound},
			expected:  []schema.GroupVersionResource{},
		},
		{
			name:      "discovery failure is not treated as not served",
			discovery: &fakeResourceDiscovery{err: errors.New("connection refused")},
			wantErr:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			served, err := servedOptionalWatchedGVRs(tc.discovery)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expected, served)
		})
	}
}

// sequenceDiscovery answers each discovery call with the next of responses, repeating the last one.
type sequenceDiscovery struct {
	discovery.ServerResourcesInterface
	responses []*fakeResourceDiscovery
	calls     int
}

func (f *sequenceDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	response := f.responses[min(f.calls, len(f.responses)-1)]
	f.calls++
	return response.ServerResourcesForGroupVersion(gv)
}

func TestWaitForOptionalWatchedGVRs(t *testing.T) {
	interval, timeout := optionalWatchedGVRsPollInterval, optionalWatchedGVRsTimeout
	t.Cleanup(func() { optionalWatchedGVRsPollInterval, optionalWatchedGVRsTimeout = interval, timeout })
	optionalWatchedGVRsPollInterval, optionalWatchedGVRsTimeout = time.Millisecond, 200*time.Millisecond

	notFound := &fakeResourceDiscovery{err: apierrors.NewNotFound(schema.GroupResource{Group: "scheduling.k8s.io"}, "v1beta1")}
	unavailable := &fakeResourceDiscovery{err: errors.New("connection refused")}
	both := &fakeResourceDiscovery{resources: &metav1.APIResourceList{
		APIResources: []metav1.APIResource{{Name: "workloads"}, {Name: "podgroups"}},
	}}

	t.Run("waits until the API server, restarting, serves them", func(t *testing.T) {
		discoveryClient := &sequenceDiscovery{responses: []*fakeResourceDiscovery{unavailable, notFound, notFound, both}}
		served, err := waitForOptionalWatchedGVRs(context.Background(), discoveryClient)
		require.NoError(t, err)
		assert.Equal(t, OptionalWatchedGVRs, served)
	})
	t.Run("gives up if they are never served", func(t *testing.T) {
		_, err := waitForOptionalWatchedGVRs(context.Background(), &sequenceDiscovery{responses: []*fakeResourceDiscovery{notFound}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not serve")
	})
}
