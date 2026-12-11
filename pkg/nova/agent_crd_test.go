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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	extensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// fakeInformerRemover records RemoveInformer calls instead of touching a real cache,
// so removeControllersForDeletedCRD can be tested without a controller-runtime manager.
type fakeInformerRemover struct {
	removed []schema.GroupVersionKind
	errFor  schema.GroupVersionKind
}

func (f *fakeInformerRemover) RemoveInformer(_ context.Context, obj crclient.Object) error {
	gvk := obj.GetObjectKind().GroupVersionKind()
	if f.errFor == gvk {
		return fmt.Errorf("boom")
	}
	f.removed = append(f.removed, gvk)
	return nil
}

func widgetsCRD() *extensionsv1.CustomResourceDefinition {
	return &extensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"},
		Spec: extensionsv1.CustomResourceDefinitionSpec{
			Group: "example.com",
			Names: extensionsv1.CustomResourceDefinitionNames{Kind: "Widget", Plural: "widgets"},
			Versions: []extensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
		},
	}
}

func TestRemoveControllersForDeletedCRD_RemovesWatchedGvk(t *testing.T) {
	crd := widgetsCRD()
	gvk := schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(gvk))
	require.True(t, factory.DoesControllerExistForGvk(gvk))

	remover := &fakeInformerRemover{}
	removeControllersForDeletedCRD(context.Background(), remover, factory, crd)

	assert.False(t, factory.DoesControllerExistForGvk(gvk), "controller entry should be removed")
	assert.Equal(t, []schema.GroupVersionKind{gvk}, remover.removed)
}

func TestRemoveControllersForDeletedCRD_IgnoresUnwatchedGvk(t *testing.T) {
	crd := widgetsCRD()
	factory := newFakeControllerFactory()

	remover := &fakeInformerRemover{}
	removeControllersForDeletedCRD(context.Background(), remover, factory, crd)

	assert.Empty(t, remover.removed, "should not touch the cache for a gvk that was never watched")
}

func TestRemoveControllersForDeletedCRD_IgnoresElotlCrd(t *testing.T) {
	crd := &extensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "clusters.cluster.elotl.co"},
		Spec: extensionsv1.CustomResourceDefinitionSpec{
			Group: "cluster.elotl.co",
			Names: extensionsv1.CustomResourceDefinitionNames{Kind: "Cluster", Plural: "clusters"},
			Versions: []extensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1alpha1", Served: true, Storage: true},
			},
		},
	}
	gvk := schema.GroupVersionKind{Group: "cluster.elotl.co", Version: "v1alpha1", Kind: "Cluster"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(gvk))

	remover := &fakeInformerRemover{}
	removeControllersForDeletedCRD(context.Background(), remover, factory, crd)

	assert.True(t, factory.DoesControllerExistForGvk(gvk), "elotl CRDs are never torn down here")
	assert.Empty(t, remover.removed)
}

func TestRemoveControllersForDeletedCRD_KeepsControllerOnRemoveInformerError(t *testing.T) {
	crd := widgetsCRD()
	gvk := schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(gvk))

	remover := &fakeInformerRemover{errFor: gvk}
	removeControllersForDeletedCRD(context.Background(), remover, factory, crd)

	assert.True(t, factory.DoesControllerExistForGvk(gvk), "must not drop the controller entry if the informer removal failed")
}

func widgetsCRDWithVersions(versions ...extensionsv1.CustomResourceDefinitionVersion) *extensionsv1.CustomResourceDefinition {
	crd := widgetsCRD()
	crd.Spec.Versions = versions
	return crd
}

func TestRemoveControllersForCRDUpdate_RemovesGvkForDroppedVersion(t *testing.T) {
	oldCrd := widgetsCRDWithVersions(
		extensionsv1.CustomResourceDefinitionVersion{Name: "v1", Served: true, Storage: true},
		extensionsv1.CustomResourceDefinitionVersion{Name: "v1beta1", Served: true},
	)
	newCrd := widgetsCRDWithVersions(
		extensionsv1.CustomResourceDefinitionVersion{Name: "v1", Served: true, Storage: true},
	)
	keptGvk := schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}
	droppedGvk := schema.GroupVersionKind{Group: "example.com", Version: "v1beta1", Kind: "Widget"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(keptGvk))
	require.NoError(t, factory.AddControllerForGvk(droppedGvk))

	remover := &fakeInformerRemover{}
	removeControllersForCRDUpdate(context.Background(), remover, factory, oldCrd, newCrd)

	assert.True(t, factory.DoesControllerExistForGvk(keptGvk), "still-served version must keep its controller")
	assert.False(t, factory.DoesControllerExistForGvk(droppedGvk), "dropped version's controller must be removed")
	assert.Equal(t, []schema.GroupVersionKind{droppedGvk}, remover.removed)
}

func TestRemoveControllersForCRDUpdate_RemovesGvkForServedFlippedToFalse(t *testing.T) {
	oldCrd := widgetsCRDWithVersions(
		extensionsv1.CustomResourceDefinitionVersion{Name: "v1", Served: true, Storage: true},
	)
	newCrd := widgetsCRDWithVersions(
		extensionsv1.CustomResourceDefinitionVersion{Name: "v1", Served: false, Storage: true},
	)
	gvk := schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(gvk))

	remover := &fakeInformerRemover{}
	removeControllersForCRDUpdate(context.Background(), remover, factory, oldCrd, newCrd)

	assert.False(t, factory.DoesControllerExistForGvk(gvk))
	assert.Equal(t, []schema.GroupVersionKind{gvk}, remover.removed)
}

func TestRemoveControllersForCRDUpdate_NoChangeWhenServedSetUnchanged(t *testing.T) {
	crd := widgetsCRD()
	gvk := schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(gvk))

	remover := &fakeInformerRemover{}
	removeControllersForCRDUpdate(context.Background(), remover, factory, crd, crd)

	assert.True(t, factory.DoesControllerExistForGvk(gvk))
	assert.Empty(t, remover.removed)
}

func TestRemoveControllersForCRDUpdate_IgnoresElotlCrd(t *testing.T) {
	oldCrd := &extensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "clusters.cluster.elotl.co"},
		Spec: extensionsv1.CustomResourceDefinitionSpec{
			Group: "cluster.elotl.co",
			Names: extensionsv1.CustomResourceDefinitionNames{Kind: "Cluster", Plural: "clusters"},
			Versions: []extensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1alpha1", Served: true, Storage: true},
			},
		},
	}
	newCrd := oldCrd.DeepCopy()
	newCrd.Spec.Versions = nil
	gvk := schema.GroupVersionKind{Group: "cluster.elotl.co", Version: "v1alpha1", Kind: "Cluster"}

	factory := newFakeControllerFactory()
	require.NoError(t, factory.AddControllerForGvk(gvk))

	remover := &fakeInformerRemover{}
	removeControllersForCRDUpdate(context.Background(), remover, factory, oldCrd, newCrd)

	assert.True(t, factory.DoesControllerExistForGvk(gvk), "elotl CRDs are never torn down here")
	assert.Empty(t, remover.removed)
}
