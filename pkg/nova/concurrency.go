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
	"sync"

	"golang.org/x/sync/semaphore"
)

type ConcurrencyLimiter struct {
	sem    *semaphore.Weighted
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewConcurrencyLimiter now accepts a parent context for better lifecycle control
func NewConcurrencyLimiter(parentCtx context.Context, maxConcurrent int64) *ConcurrencyLimiter {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	return &ConcurrencyLimiter{
		sem:    semaphore.NewWeighted(maxConcurrent),
		ctx:    ctx,
		cancel: cancel,
	}
}

// launch assumes a semaphore slot has already been acquired; it runs task in a
// tracked goroutine and releases the slot when task finishes.
func (cl *ConcurrencyLimiter) launch(task func(context.Context)) {
	cl.wg.Add(1)
	go func() {
		defer cl.wg.Done()
		defer cl.sem.Release(1)
		task(cl.ctx)
	}()
}

// submit assumes cl and task are non-nil; it blocks until a slot is available or
// the context is cancelled, then launches task.
func (cl *ConcurrencyLimiter) submit(task func(context.Context)) error {
	if err := cl.sem.Acquire(cl.ctx, 1); err != nil {
		return err // Context cancelled or deadline exceeded
	}

	cl.launch(task)
	return nil
}

// Submit blocks until a slot is available or the context is cancelled; the task cannot observe cancellation.
func (cl *ConcurrencyLimiter) Submit(task func()) error {
	if cl == nil || cl.sem == nil {
		return fmt.Errorf("limiter not initialized")
	}
	if task == nil {
		return nil
	}
	return cl.submit(func(context.Context) { task() })
}

// SubmitWithContext blocks until a slot is available or the context is cancelled; the task receives the context.
func (cl *ConcurrencyLimiter) SubmitWithContext(task func(context.Context)) error {
	if cl == nil || cl.sem == nil {
		return fmt.Errorf("limiter not initialized")
	}
	if task == nil {
		return nil
	}
	return cl.submit(task)
}

// trySubmit assumes task is non-nil; it acquires a slot without blocking and, if
// acquired, launches task. Returns false if at capacity (or the limiter is unusable).
func (cl *ConcurrencyLimiter) trySubmit(task func(context.Context)) bool {
	if cl == nil || cl.sem == nil {
		return false
	}
	if !cl.sem.TryAcquire(1) {
		return false
	}

	cl.launch(task)
	return true
}

// TrySubmit attempts to run task immediately. Returns false if at capacity.
// The task does not receive a context, so it cannot check for cancellation.
func (cl *ConcurrencyLimiter) TrySubmit(task func()) bool {
	if task == nil {
		return false
	}
	return cl.trySubmit(func(context.Context) { task() })
}

// TrySubmitWithContext attempts to run task immediately. Returns false if at capacity.
// The task receives the limiter's context, so it can check for cancellation.
func (cl *ConcurrencyLimiter) TrySubmitWithContext(task func(context.Context)) bool {
	if task == nil {
		return false
	}
	return cl.trySubmit(task)
}

// Wait waits for all in-flight tasks to finish
func (cl *ConcurrencyLimiter) Wait() {
	if cl != nil {
		cl.wg.Wait()
	}
}

// Stop cancels pending acquires and waits for active tasks to drain
func (cl *ConcurrencyLimiter) Stop() {
	if cl != nil {
		cl.cancel()
		cl.wg.Wait()
	}
}

// Global Management with Thread Safety
// Using sync.Once ensures that your global limiters aren't accidentally re-initialized (which would cause you to lose track of active goroutines), and it allows you to pass a context from your main() or app package.
var (
	DefaultLimiter   *ConcurrencyLimiter
	RBACLimiter      *ConcurrencyLimiter
	ReadinessLimiter *ConcurrencyLimiter
	initOnce         sync.Once
)

func Initialize(ctx context.Context) {
	initOnce.Do(func() {
		DefaultLimiter = NewConcurrencyLimiter(ctx, 10)
		RBACLimiter = NewConcurrencyLimiter(ctx, 3)
		ReadinessLimiter = NewConcurrencyLimiter(ctx, 5)
	})
}

func Shutdown() {
	// Individual nil checks are handled inside Stop()
	DefaultLimiter.Stop()
	RBACLimiter.Stop()
	ReadinessLimiter.Stop()
}
