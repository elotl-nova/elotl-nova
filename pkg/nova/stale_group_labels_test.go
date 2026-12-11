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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

func TestDeleteObjectRefPreservesLabelsOnEmptyGroup(t *testing.T) {
	tests := []struct {
		name               string
		initialObjectRefs  []policyv1alpha1.ObjectRef
		initialGroupLabels map[string]string
		deleteObjNamespace string
		deleteObjName      string
		expectObjRefsLen   int
		expectScheduled    bool
		expectHasTarget    bool
	}{
		{
			name: "preserves labels and Scheduled when last object ref is removed",
			initialObjectRefs: []policyv1alpha1.ObjectRef{
				{
					GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "my-deployment"},
				},
			},
			initialGroupLabels: map[string]string{
				SchedulePolicyLabelKey:     "test-policy",
				TargetClusterLabelKey:      "old-cluster",
				GroupUpdateRescheduleKey:   "true",
				PlacementFailRescheduleKey: "true",
			},
			deleteObjNamespace: "test-ns",
			deleteObjName:      "my-deployment",
			expectObjRefsLen:   0,
			expectScheduled:    true,
			expectHasTarget:    true,
		},
		{
			name: "preserves labels when group still has remaining object refs",
			initialObjectRefs: []policyv1alpha1.ObjectRef{
				{
					GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "deployment-1"},
				},
				{
					GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "deployment-2"},
				},
			},
			initialGroupLabels: map[string]string{
				SchedulePolicyLabelKey: "test-policy",
				TargetClusterLabelKey:  "old-cluster",
			},
			deleteObjNamespace: "test-ns",
			deleteObjName:      "deployment-1",
			expectObjRefsLen:   1,
			expectScheduled:    true,
			expectHasTarget:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			policy := &policyv1alpha1.SchedulePolicy{
				ObjectMeta: v1.ObjectMeta{
					Name: "test-policy",
				},
			}

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name:   "test-group",
					Labels: tc.initialGroupLabels,
				},
				Scheduled:  true,
				ObjectRefs: tc.initialObjectRefs,
				Policy:     policyv1alpha1.NamespacedName{Name: "test-policy"},
			}

			scheme := runtime.NewScheme()
			_ = policyv1alpha1.Install(scheme)
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(policy, group).
				Build()

			unstrObj := &unstructured.Unstructured{}
			unstrObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})
			unstrObj.SetNamespace(tc.deleteObjNamespace)
			unstrObj.SetName(tc.deleteObjName)

			err := deleteObjectRef(ctx, fakeClient, policy, unstrObj)
			assert.NoError(t, err)

			updatedGroup := &policyv1alpha1.ScheduleGroup{}
			err = fakeClient.Get(ctx, types.NamespacedName{Name: "test-group"}, updatedGroup)
			assert.NoError(t, err)

			assert.Equal(t, tc.expectObjRefsLen, len(updatedGroup.ObjectRefs))
			assert.Equal(t, tc.expectScheduled, updatedGroup.Scheduled)

			_, hasTargetCluster := updatedGroup.GetLabels()[TargetClusterLabelKey]
			assert.Equal(t, tc.expectHasTarget, hasTargetCluster,
				"TargetClusterLabelKey presence should be %v", tc.expectHasTarget)

			_, hasPolicyLabel := updatedGroup.GetLabels()[SchedulePolicyLabelKey]
			assert.True(t, hasPolicyLabel, "SchedulePolicyLabelKey should always be preserved")
		})
	}
}

func TestAddObjectRefClearsStaleLabelsOnEmptyGroup(t *testing.T) {
	tests := []struct {
		name                     string
		initialObjectRefs        []policyv1alpha1.ObjectRef
		initialGroupLabels       map[string]string
		expectTargetClusterLabel bool
		expectGroupUpdateResched bool
	}{
		{
			name:              "clears stale TargetClusterLabelKey when adding to empty group",
			initialObjectRefs: nil,
			initialGroupLabels: map[string]string{
				SchedulePolicyLabelKey:     "test-policy",
				TargetClusterLabelKey:      "stale-cluster",
				GroupUpdateRescheduleKey:   "true",
				PlacementFailRescheduleKey: "true",
			},
			expectTargetClusterLabel: false,
			expectGroupUpdateResched: true, // re-added by SetScheduleGroupFieldsForReschedule
		},
		{
			name: "preserves TargetClusterLabelKey when adding to non-empty group",
			initialObjectRefs: []policyv1alpha1.ObjectRef{
				{
					GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "existing-deploy"},
				},
			},
			initialGroupLabels: map[string]string{
				SchedulePolicyLabelKey: "test-policy",
				TargetClusterLabelKey:  "current-cluster",
			},
			expectTargetClusterLabel: true,
			expectGroupUpdateResched: true,
		},
		{
			name:              "no-op when empty group has no stale TargetClusterLabelKey",
			initialObjectRefs: nil,
			initialGroupLabels: map[string]string{
				SchedulePolicyLabelKey: "test-policy",
			},
			expectTargetClusterLabel: false,
			expectGroupUpdateResched: true, // added by SetScheduleGroupFieldsForReschedule
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name:   "test-group",
					Labels: tc.initialGroupLabels,
				},
				Scheduled:  true,
				ObjectRefs: tc.initialObjectRefs,
				Policy:     policyv1alpha1.NamespacedName{Name: "test-policy"},
			}

			scheme := runtime.NewScheme()
			_ = policyv1alpha1.Install(scheme)
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(group).
				Build()

			reconciler := &ScheduleReconciler{
				Context: ctx,
				Client:  fakeClient,
			}

			newRef := policyv1alpha1.ObjectRef{
				GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
				NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "new-deploy"},
			}

			err := reconciler.addObjectRefToScheduleGroup(group, newRef)
			assert.NoError(t, err)

			updatedGroup := &policyv1alpha1.ScheduleGroup{}
			err = fakeClient.Get(ctx, types.NamespacedName{Name: "test-group"}, updatedGroup)
			assert.NoError(t, err)

			// The new ref should always be added
			assert.True(t, GroupHasObjectRefAlready(updatedGroup, newRef),
				"new object ref should be added to the group")

			// SetScheduleGroupFieldsForReschedule always sets Scheduled=false
			assert.False(t, updatedGroup.Scheduled,
				"Scheduled should be false after addObjectRefToScheduleGroup")

			_, hasTargetCluster := updatedGroup.GetLabels()[TargetClusterLabelKey]
			assert.Equal(t, tc.expectTargetClusterLabel, hasTargetCluster,
				"TargetClusterLabelKey presence should be %v", tc.expectTargetClusterLabel)

			_, hasGroupUpdate := updatedGroup.GetLabels()[GroupUpdateRescheduleKey]
			assert.Equal(t, tc.expectGroupUpdateResched, hasGroupUpdate,
				"GroupUpdateRescheduleKey presence should be %v", tc.expectGroupUpdateResched)

			// PlacementFailRescheduleKey should be cleared when stale labels are cleaned up
			if !tc.expectTargetClusterLabel {
				_, hasPlaceFail := updatedGroup.GetLabels()[PlacementFailRescheduleKey]
				assert.False(t, hasPlaceFail, "PlacementFailRescheduleKey should be cleared along with stale labels")
			}

			_, hasPolicyLabel := updatedGroup.GetLabels()[SchedulePolicyLabelKey]
			assert.True(t, hasPolicyLabel, "SchedulePolicyLabelKey should always be preserved")
		})
	}
}

// deleteObjectRef must not write into the caller's SchedulePolicy object.
// Callers (Scheduler.OnDelete and ScheduleReconciler.applySchedule) pass
// pointers into the shared SchedulePolicy informer cache (see
// Scheduler.listSchedulePolicies); client.Get unmarshals into its
// destination, so a Get into that pointer corrupts the shared cache object
// for every other reader and causes nondeterministic scheduling.
func TestDeleteObjectRefDoesNotMutateCallerPolicy(t *testing.T) {
	ctx := context.Background()

	storedPolicy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: v1.ObjectMeta{Name: "test-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: "api-value"},
		},
	}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{
			Name:   "test-group",
			Labels: map[string]string{SchedulePolicyLabelKey: "test-policy"},
		},
		Scheduled: true,
		ObjectRefs: []policyv1alpha1.ObjectRef{
			{
				GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
				NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "my-deployment"},
			},
		},
		Policy: policyv1alpha1.NamespacedName{Name: "test-policy"},
	}

	scheme := runtime.NewScheme()
	require.NoError(t, policyv1alpha1.Install(scheme))
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(storedPolicy, group).
		Build()

	// Simulates the object handed in from the shared informer cache: same
	// policy, but its content differs from what the API currently holds. If
	// deleteObjectRef Gets into it, the differing field gets overwritten.
	cachedPolicy := storedPolicy.DeepCopy()
	cachedPolicy.Spec.GroupBy.LabelKey = "cache-value"
	pristine := cachedPolicy.DeepCopy()

	unstrObj := &unstructured.Unstructured{}
	unstrObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})
	unstrObj.SetNamespace("test-ns")
	unstrObj.SetName("my-deployment")

	err := deleteObjectRef(ctx, fakeClient, cachedPolicy, unstrObj)
	require.NoError(t, err)

	assert.Equal(t, pristine, cachedPolicy,
		"deleteObjectRef must not mutate the caller's SchedulePolicy object")

	// The actual cleanup must still happen: the ref is removed from the group.
	updatedGroup := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, fakeClient.Get(ctx, types.NamespacedName{Name: "test-group"}, updatedGroup))
	assert.Empty(t, updatedGroup.ObjectRefs)
}
