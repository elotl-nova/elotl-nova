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
	"testing"
)

func TestFillandSpillSchedGrpReverseAlpha(t *testing.T) {
	f := NewKindFixture(t, 2)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	ctx := t.Context()

	// check that fill and spill scheduling works for schedule groups
	// we use a prioritized list of target clusters that is in reverse alphabetical order
	groupPolicy := loadFillAndSpillPolicy(t,
		"testdata/fillandspill/fill_and_spill_group_policy_reverse_alpha.yaml",
		cluster2.ClusterName(), cluster1.ClusterName())
	testScheduleGroupWithSingleCluster(ctx, f.ControlPlane().RuntimeClient(),
		cluster2.Cluster(), cluster2.Runtime(), groupPolicy, t)
}

func TestFillandSpillSchedGrpAlpha(t *testing.T) {
	f := NewKindFixture(t, 2)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	ctx := t.Context()

	// check that fill and spill scheduling works for schedule groups
	// we use a prioritized list of target clusters that is in alphabetical order
	groupPolicy := loadFillAndSpillPolicy(t,
		"testdata/fillandspill/fill_and_spill_group_policy_alpha.yaml",
		cluster1.ClusterName(), cluster2.ClusterName())
	testScheduleGroupWithSingleCluster(ctx, f.ControlPlane().RuntimeClient(),
		cluster1.Cluster(), cluster1.Runtime(), groupPolicy, t)
}
