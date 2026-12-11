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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestControllerFactory(t *testing.T) {
	gvk := schema.GroupVersionKind{
		Group:   "test",
		Version: "test",
		Kind:    "test",
	}

	t.Run("good init func", func(t *testing.T) {
		initFunc := func(gvk schema.GroupVersionKind) (Controller, error) {
			return nil, nil
		}

		factory := NewControllerFactory(initFunc)

		assert.False(t, factory.DoesControllerExistForGvk(gvk))
		err := factory.AddControllerForGvk(gvk)
		assert.NoError(t, err)
		assert.True(t, factory.DoesControllerExistForGvk(gvk))
	})

	t.Run("bad init func", func(t *testing.T) {
		testErr := fmt.Errorf("test error")
		initFunc := func(gvk schema.GroupVersionKind) (Controller, error) {
			return nil, testErr
		}

		factory := NewControllerFactory(initFunc)

		assert.False(t, factory.DoesControllerExistForGvk(gvk))
		err := factory.AddControllerForGvk(gvk)
		assert.Equal(t, err, testErr)
		assert.False(t, factory.DoesControllerExistForGvk(gvk))
	})

	t.Run("remove then re-add", func(t *testing.T) {
		initCalls := 0
		initFunc := func(gvk schema.GroupVersionKind) (Controller, error) {
			initCalls++
			return nil, nil
		}

		factory := NewControllerFactory(initFunc)

		assert.NoError(t, factory.AddControllerForGvk(gvk))
		assert.True(t, factory.DoesControllerExistForGvk(gvk))
		assert.Equal(t, 1, initCalls)

		// Re-adding while present is a no-op.
		assert.NoError(t, factory.AddControllerForGvk(gvk))
		assert.Equal(t, 1, initCalls)

		factory.RemoveControllerForGvk(gvk)
		assert.False(t, factory.DoesControllerExistForGvk(gvk))

		// Removing an already-absent gvk is a safe no-op.
		factory.RemoveControllerForGvk(gvk)
		assert.False(t, factory.DoesControllerExistForGvk(gvk))

		// After removal, re-adding runs the init func again.
		assert.NoError(t, factory.AddControllerForGvk(gvk))
		assert.True(t, factory.DoesControllerExistForGvk(gvk))
		assert.Equal(t, 2, initCalls)
	})
}

func TestControllerFactory_CheckAndRemoveControllerForGvk(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "test", Version: "test", Kind: "test"}
	initFunc := func(gvk schema.GroupVersionKind) (Controller, error) {
		return nil, nil
	}

	t.Run("removes an existing controller and calls removeInformer", func(t *testing.T) {
		factory := NewControllerFactory(initFunc)
		require.NoError(t, factory.AddControllerForGvk(gvk))

		removeInformerCalls := 0
		removed, err := factory.CheckAndRemoveControllerForGvk(gvk, func() error {
			removeInformerCalls++
			return nil
		})
		assert.NoError(t, err)
		assert.True(t, removed)
		assert.Equal(t, 1, removeInformerCalls)
		assert.False(t, factory.DoesControllerExistForGvk(gvk))
	})

	t.Run("no-op for a gvk that was never added", func(t *testing.T) {
		factory := NewControllerFactory(initFunc)

		removeInformerCalls := 0
		removed, err := factory.CheckAndRemoveControllerForGvk(gvk, func() error {
			removeInformerCalls++
			return nil
		})
		assert.NoError(t, err)
		assert.False(t, removed)
		assert.Equal(t, 0, removeInformerCalls, "removeInformer must not run for an untracked gvk")
	})

	t.Run("keeps the controller entry when removeInformer errors", func(t *testing.T) {
		factory := NewControllerFactory(initFunc)
		require.NoError(t, factory.AddControllerForGvk(gvk))

		testErr := fmt.Errorf("boom")
		removed, err := factory.CheckAndRemoveControllerForGvk(gvk, func() error {
			return testErr
		})
		assert.Equal(t, testErr, err)
		assert.False(t, removed)
		assert.True(t, factory.DoesControllerExistForGvk(gvk), "entry must survive a failed informer removal")
	})

	t.Run("a concurrent AddControllerForGvk cannot observe the entry as removed before the informer is torn down", func(t *testing.T) {
		factory := NewControllerFactory(initFunc)
		require.NoError(t, factory.AddControllerForGvk(gvk))

		// While CheckAndRemoveControllerForGvk holds factory.lock inside
		// removeInformer, a concurrent AddControllerForGvk for the same gvk
		// must block rather than slip in and recreate the controller/informer
		// before the old one is actually gone.
		addStarted := make(chan struct{})
		addDone := make(chan error, 1)
		removeInformerCalled := make(chan struct{})

		removed, err := factory.CheckAndRemoveControllerForGvk(gvk, func() error {
			close(removeInformerCalled)
			go func() {
				close(addStarted)
				addDone <- factory.AddControllerForGvk(gvk)
			}()
			<-addStarted
			// Give the concurrent AddControllerForGvk a chance to run if it
			// were (incorrectly) able to acquire the lock right now.
			time.Sleep(10 * time.Millisecond)
			select {
			case addErr := <-addDone:
				t.Errorf("AddControllerForGvk completed (err: %v) while CheckAndRemoveControllerForGvk still held the lock", addErr)
			default:
			}
			return nil
		})
		require.NoError(t, err)
		require.True(t, removed)

		require.NoError(t, <-addDone)
		assert.True(t, factory.DoesControllerExistForGvk(gvk))
	})
}
