#!/usr/bin/env bash
# Copyright The Nova Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0


set -o errexit
set -o nounset
set -o pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "${REPO_ROOT}"

: ${GO=go}

export GOPATH=$("$GO" env GOPATH | awk -F ':' '{print $1}')
export PATH=$PATH:$GOPATH/bin

readonly code_generator_version=v0.36.4
# Install the required binaries
GO111MODULE=on "$GO" install \
    k8s.io/code-generator/cmd/deepcopy-gen@$code_generator_version \
    k8s.io/code-generator/cmd/register-gen@$code_generator_version \
    k8s.io/code-generator/cmd/client-gen@$code_generator_version \
    k8s.io/code-generator/cmd/lister-gen@$code_generator_version \
    k8s.io/code-generator/cmd/informer-gen@$code_generator_version

# deepcopy-gen for each group
for group in cluster policy recovery; do
    deepcopy-gen "./pkg/apis/${group}/v1alpha1" \
      --go-header-file "scripts/boilerplate.go.txt" \
      --output-file "zz_generated.deepcopy.go" \
      -v 1
done

# register-gen for each group
for group in cluster policy recovery; do
    register-gen "./pkg/apis/${group}/v1alpha1" \
      --go-header-file "scripts/boilerplate.go.txt" \
      --output-file "zz_generated.register.go" \
      -v 1
done

# client-gen
client-gen \
    --go-header-file "scripts/boilerplate.go.txt" \
    --input-base 'github.com/elotl-nova/elotl-nova' \
    --input "./pkg/apis/cluster/v1alpha1,./pkg/apis/policy/v1alpha1,./pkg/apis/recovery/v1alpha1" \
    --output-dir "./pkg/generated/clientset" \
    --output-pkg 'github.com/elotl-nova/elotl-nova/pkg/generated/clientset' \
    --clientset-name "versioned"

# lister-gen
lister-gen \
    --go-header-file "scripts/boilerplate.go.txt" \
    --output-dir "./pkg/generated/listers" \
    --output-pkg 'github.com/elotl-nova/elotl-nova/pkg/generated/listers' \
    "./pkg/apis/cluster/v1alpha1" "./pkg/apis/policy/v1alpha1" "./pkg/apis/recovery/v1alpha1"

# informer-gen
informer-gen \
    --go-header-file "scripts/boilerplate.go.txt" \
    --output-dir "./pkg/generated/informers" \
    --output-pkg 'github.com/elotl-nova/elotl-nova/pkg/generated/informers' \
    --versioned-clientset-package=github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned \
    --listers-package=github.com/elotl-nova/elotl-nova/pkg/generated/listers \
    "./pkg/apis/cluster/v1alpha1" "./pkg/apis/policy/v1alpha1" "./pkg/apis/recovery/v1alpha1"
