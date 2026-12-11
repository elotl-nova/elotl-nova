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

# Propagate versions from k8s-versions.env into files that cannot read it at
# runtime (Helm chart values, Dockerfile defaults, the public try-nova scripts).
#
# Usage:
#   scripts/sync-k8s-versions.sh          # rewrite files in place
#   scripts/sync-k8s-versions.sh --check  # exit 1 if any file is out of sync

set -euo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT"

# shellcheck source=k8s-versions.env
source k8s-versions.env

check=false
if [[ "${1:-}" == "--check" ]]; then
    check=true
fi

drift=0

# replace <file> <perl regex> <new value>
# The regex (applied to the whole file, multi-line mode) must have two capture
# groups surrounding the version; the text between them is set to <new value>.
replace() {
    local file=$1 pattern=$2 value=$3
    local updated
    if ! updated=$(P="$pattern" V="$value" perl -0777 -pe '
            s{$ENV{P}}{$1$ENV{V}$2}mg or die "pattern not found\n"' "$file"); then
        echo "ERROR: pattern not found in $file: $pattern" >&2
        exit 2
    fi
    if [[ "$updated" != "$(cat "$file")" ]]; then
        if $check; then
            echo "out of sync: $file (expected $value)" >&2
            drift=1
        else
            printf '%s\n' "$updated" >"$file"
            echo "updated: $file -> $value"
        fi
    fi
}

values=charts/scheduler/values.yaml
replace "$values" '(repository: registry\.k8s\.io/kube-apiserver\n\s*tag: ")[^"]*(")' "$K8S_VERSION"
replace "$values" '(repository: registry\.k8s\.io/kube-controller-manager\n\s*tag: ")[^"]*(")' "$K8S_VERSION"
replace "$values" '(repository: alpine/kubectl\n\s*tag: ")[^"]*(")' "$KUBECTL_IMAGE_TAG"

replace Dockerfile.nova-scheduler '^(ARG KUBECTL_VERSION=)\S*()$' "$KUBECTL_VERSION"

replace try-nova-public-dir/scripts/setup_kind_cluster.sh.inc \
    '^(NOVA_K8S_VERSION=\$\{NOVA_E2E_K8S_VERSION:-")[^"]*("\})' "$K8S_VERSION"

if $check && [[ $drift -ne 0 ]]; then
    echo "Run 'make sync-k8s-versions' after editing k8s-versions.env." >&2
    exit 1
fi
