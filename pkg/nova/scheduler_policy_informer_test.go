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
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"

	fakeElotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned/fake"
	externalversions "github.com/elotl-nova/elotl-nova/pkg/generated/informers/externalversions"

	policy "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

func spreadPoliciesChanged() []*policy.SchedulePolicy {
	mk := func(split []policy.SpreadPercentage) *policy.SchedulePolicy {
		return &policy.SchedulePolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "policy-1"},
			Spec: policy.SchedulePolicySpec{
				SpreadConstraints: &policy.SpreadConstraints{
					SpreadMode:      policy.SpreadModeDivide,
					TopologyKey:     "topology.kubernetes.io/region",
					PercentageSplit: split,
				},
			},
		}
	}
	return []*policy.SchedulePolicy{
		mk([]policy.SpreadPercentage{
			{TopologyValue: "us-east", Percentage: 50},
			{TopologyValue: "us-west", Percentage: 50},
		}),
		mk([]policy.SpreadPercentage{
			{TopologyValue: "us-east", Percentage: 60},
			{TopologyValue: "us-west", Percentage: 40},
		}),
		mk([]policy.SpreadPercentage{
			{TopologyValue: "us-east", Percentage: 70},
			{TopologyValue: "us-west", Percentage: 30},
		}),
	}
}

// TestPolicyUpdateReevaluationBlocking demonstrates the liveness problem behind
// the "run policy re-evaluation asynchronously" fix in Scheduler.startPolicyInformer.
//
// Before the fix, the informer's UpdateFunc ran reEvaluateObjectsForPolicy
// synchronously. That function scans matched workloads and issues blocking API
// round-trips, so a slow re-evaluation tied up the single event-handler goroutine
// and every subsequent policy event queued behind it — a liveness hazard.
//
// This drives a real schedule-policy informer with an UpdateFunc that mirrors
// startPolicyInformer's (checks spreadConstraintsOrClusterSelectorChanged, then
// re-evaluates), delivered two back-to-back policy updates, and observes how many
// times the handler runs. When the re-evaluation is dispatched asynchronously
// (the fix), the handler returns immediately and processes both updates. When it
// runs synchronously (the old code), the handler is stuck on the first update's
// re-evaluation and never reaches the second until it is released.
func TestPolicyUpdateReevaluationBlocking(t *testing.T) {
	updateFuncReevaluation := func(async bool) bool {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		p1, p2, p3 := spreadPoliciesChanged()[0], spreadPoliciesChanged()[1], spreadPoliciesChanged()[2]
		novaClient := fakeElotlclientset.NewSimpleClientset(p1)
		factory := externalversions.NewSharedInformerFactory(novaClient, 0)
		informer := factory.Policy().V1alpha1().SchedulePolicies().Informer()

		var invocations atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})

		_, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: func(interface{}) {},
			UpdateFunc: func(oldObj, newObj interface{}) {
				invocations.Add(1)
				oldPolicy, oldOK := oldObj.(*policy.SchedulePolicy)
				newPolicy, newOK := newObj.(*policy.SchedulePolicy)
				if !oldOK || !newOK || !spreadConstraintsOrClusterSelectorChanged(oldPolicy, newPolicy) {
					return
				}
				reevaluate := func() {
					// Simulates reEvaluateObjectsForPolicy's blocking API round-trips;
					// held open until the test releases the gate.
					select {
					case <-entered:
					default:
						close(entered)
					}
					<-release
				}
				if async {
					go reevaluate()
					return
				}
				reevaluate()
			},
		})
		require.NoError(t, err)

		factory.Start(ctx.Done())
		require.True(t, cache.WaitForCacheSync(ctx.Done(), informer.HasSynced), "policy informer did not sync")

		// Update 1 changes spread constraints -> triggers a (blocked) re-evaluation.
		_, err = novaClient.PolicyV1alpha1().SchedulePolicies().Update(ctx, p2, metav1.UpdateOptions{})
		require.NoError(t, err)
		select {
		case <-entered: // re-evaluation started and is blocked on the gate
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("first re-evaluation never started")
		}

		// Update 2 arrives while the first re-evaluation is still in flight.
		_, err = novaClient.PolicyV1alpha1().SchedulePolicies().Update(ctx, p3, metav1.UpdateOptions{})
		require.NoError(t, err)

		// Give the handler a chance to run for the second event. Asynchronous
		// dispatch processes it immediately; synchronous dispatch cannot because
		// the handler is still inside the first (blocked) re-evaluation.
		secondProcessed := false
		deadline := time.Now().Add(700 * time.Millisecond)
		for time.Now().Before(deadline) {
			if invocations.Load() >= 2 {
				secondProcessed = true
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		select {
		case <-release:
		default:
			close(release)
		}
		return secondProcessed
	}

	t.Run("async dispatch processes both updates promptly", func(t *testing.T) {
		assert.True(t, updateFuncReevaluation(true),
			"async re-evaluation must not block the handler from processing subsequent policy events (the fix)")
	})
	t.Run("synchronous handler stalls on the first re-evaluation", func(t *testing.T) {
		assert.False(t, updateFuncReevaluation(false),
			"synchronous re-evaluation blocks subsequent policy events (the bug)")
	})
}
