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
	"flag"
	"os"
	"testing"
)

var e2eFlag = flag.Bool("e2etest", false, "run e2e tests")
var e2eKindFlag = flag.String("e2e-kind", "", "run e2e tests against a pre-created pool of Kind clusters. The value is the path to the kubeconfigs directory created by systest/nova/kind/setup.sh")
var e2eExistingClustersFlag = flag.Bool("e2e-existing-clusters", false, "run e2e tests serially on clusters that already have Nova installed (used by the EKS/GKE runners)")
var e2eJitFlag = flag.Bool("e2etest-jit", false, "run long-running JIT e2e tests that scale agents up/down, enter/exit standby, and create/delete kind clusters. These tests must run serially and cannot be parallelized with other e2e tests.")

func skipJit(t *testing.T) {
	if !*e2eJitFlag {
		t.Skip("skipping e2etest because -e2etest-jit flag was not set")
	}
}

// skipOnCloudProvider skips Kind-only tests in the EKS/GKE runs.
func skipOnCloudProvider(t *testing.T) {
	t.Helper()
	if os.Getenv("CLOUDPROVIDER_E2E_TEST") == "true" {
		t.Skip("Skipping test. Can only be run on kind.")
	}
}
