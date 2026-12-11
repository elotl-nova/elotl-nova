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

: ${GO=go}
REPO_ROOT=$(git rev-parse --show-toplevel)
cd "${REPO_ROOT}"

export GOPATH=$(go env GOPATH | awk -F ':' '{print $1}')
export PATH=$PATH:$GOPATH/bin

echo "generating with controller-gen ..."
readonly controller_gen_version=v0.20.1
GO111MODULE=on "$GO" install sigs.k8s.io/controller-tools/cmd/controller-gen@$controller_gen_version

controller-gen crd paths=./pkg/apis/cluster/... output:crd:dir=cmd/nova/scheduler/crds
controller-gen crd paths=./pkg/apis/policy/... output:crd:dir=cmd/nova/scheduler/crds
controller-gen crd paths=./pkg/apis/recovery/... output:crd:dir=cmd/nova/scheduler/crds

controller-gen crd paths=./pkg/apis/... output:stdout > ./manifests/nova/install/base/crds/nova_crds.yaml

# Prepend the license header. controller-gen starts each file with a "---"
# separator; drop it so the header is part of the first YAML document rather
# than a separate comment-only document (single-document decoders, such as
# cmd/nova/scheduler/ensure_crds.go, only read the first document).
for f in cmd/nova/scheduler/crds/*.yaml ./manifests/nova/install/base/crds/nova_crds.yaml; do
    { cat scripts/boilerplate.yaml.txt; sed '1{/^---$/d;}' "$f"; } > "$f.tmp" && mv "$f.tmp" "$f"
done

echo "done"
