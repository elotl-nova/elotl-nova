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
	"sync"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type Controller interface {
	Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error)
}

type ControllerInitFunc func(gvk schema.GroupVersionKind) (Controller, error)

type ControllerFactory struct {
	controllerInitFunc ControllerInitFunc
	lock               *sync.RWMutex
	addedControllers   map[schema.GroupVersionKind]Controller
}

// AddControllerForGvk adds a controller for GVK with factory's ControllerInitFunc
// it's up to the client to make sure the gvk is registered with workload cluster
func (factory *ControllerFactory) AddControllerForGvk(gvk schema.GroupVersionKind) error {
	factory.lock.Lock()
	defer factory.lock.Unlock()

	_, found := factory.addedControllers[gvk]
	if !found {
		ctrl, err := factory.controllerInitFunc(gvk)
		if err == nil {
			factory.addedControllers[gvk] = ctrl
		}
		return err
	}
	return nil
}

// RemoveControllerForGvk drops the controller entry for gvk, if any, so that a
// later AddControllerForGvk call for the same gvk re-runs the ControllerInitFunc
// instead of treating it as already present. It does not stop any underlying
// watch/informer the controller registered; callers own that separately (e.g.
// via a controller-runtime cache's RemoveInformer).
func (factory *ControllerFactory) RemoveControllerForGvk(gvk schema.GroupVersionKind) {
	factory.lock.Lock()
	defer factory.lock.Unlock()

	delete(factory.addedControllers, gvk)
}

// CheckAndRemoveControllerForGvk atomically checks whether a controller is
// registered for gvk and, if so, invokes removeInformer (typically a
// controller-runtime cache's RemoveInformer) and drops the controller entry --
// all while holding factory's lock. Doing the check, the informer removal, and
// the map delete under a single critical section closes a race where a
// concurrent AddControllerForGvk could observe the entry as already removed
// and start a fresh controller/informer before the old informer is actually
// torn down.
//
// It returns whether a controller was found for gvk (and thus whether
// removeInformer was invoked). If removeInformer errors, the controller entry
// is left in place so the caller can retry later.
func (factory *ControllerFactory) CheckAndRemoveControllerForGvk(gvk schema.GroupVersionKind, removeInformer func() error) (bool, error) {
	factory.lock.Lock()
	defer factory.lock.Unlock()

	if _, found := factory.addedControllers[gvk]; !found {
		return false, nil
	}
	if err := removeInformer(); err != nil {
		return false, err
	}
	delete(factory.addedControllers, gvk)
	return true, nil
}

func (factory *ControllerFactory) DoesControllerExistForGvk(gvk schema.GroupVersionKind) bool {
	factory.lock.RLock()
	defer factory.lock.RUnlock()

	_, found := factory.addedControllers[gvk]

	return found
}

func NewControllerFactory(controllerInitFunc ControllerInitFunc) *ControllerFactory {
	return &ControllerFactory{
		lock:               &sync.RWMutex{},
		controllerInitFunc: controllerInitFunc,
		addedControllers:   map[schema.GroupVersionKind]Controller{},
	}
}

func newFakeControllerFactory() *ControllerFactory {
	return NewControllerFactory(func(gvk schema.GroupVersionKind) (Controller, error) {
		return nil, nil
	})
}
