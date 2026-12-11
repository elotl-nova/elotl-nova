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

package kubernetes

import (
	"testing"

	apiv1 "k8s.io/api/core/v1"

	"github.com/stretchr/testify/assert"
)

func TestComputeHash(t *testing.T) {

	t.Run("hash computation should be deterministic", func(t *testing.T) {
		podFile := "testdata/pod_cpu_demo.yaml"
		pod := apiv1.Pod{}
		LoadResourceFromYaml(t, podFile, &pod)

		hashVal := ComputeHash(pod)

		for i := 0; i < 100; i++ {
			assert.Equal(t, hashVal, ComputeHash(pod))
		}
	})

	t.Run("hash computation should ignore key ordering", func(t *testing.T) {
		a := map[string]string{
			"abc": "abc",
			"xyz": "xyz",
			"opq": "opq",
		}
		b := map[string]string{
			"xyz": "xyz",
			"opq": "opq",
			"abc": "abc",
		}
		assert.Equal(t, ComputeHash(a), ComputeHash(b))
	})

	t.Run("hash computation should generate different value for pointers", func(t *testing.T) {
		a := map[string]string{
			"abc": "abc",
		}

		assert.NotEqual(t, ComputeHash(a), ComputeHash(&a))
	})
}

func TestComputeHashFromString(t *testing.T) {
	cases := []string{
		"kind-workload-1",
		"user-user-nova-040rc1-wc2-b-us-east-2-eksctl-io",
		"gke_elotl-dev_us-central1-c_nodemanager-systest-gke",
	}

	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			hash := ComputeHashFromString(tc)
			assert.Len(t, hash, 32)
		})
	}

	t.Run("hash computation should be deterministic", func(t *testing.T) {
		hashVal := "b91a294730074fac1119bc0f83d7d08d"
		for i := 0; i < 100; i++ {
			assert.Equal(t, hashVal, ComputeHashFromString("cluster-123423-sd"))
		}
	})

	t.Run("short hash should be 8 characters", func(t *testing.T) {
		for i := 0; i < 100; i++ {
			hashed := ComputeShortHashFromString("A")
			assert.Len(t, hashed, 8)
			assert.Equal(t, "4e4a6204", hashed)
		}

	})
}

func TestShortHashCollision(t *testing.T) {
	assert.NotEqual(t,
		ComputeShortHashFromString("run-0"),
		ComputeShortHashFromString("run-1"),
	)
}
