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


set -euo pipefail

# Package the Nova release tarball.
# Called from the Makefile package-nova target.
# Required env vars: NOVA_VERSION, GOOS, GOARCH, NOVA_CLI_BIN_NAME,
#   NOVA_JIT_HELPER_BIN_NAME, NOVA_AGENT_RELEASE_REPO,
#   NOVA_SCHEDULER_RELEASE_REPO, NOVA_IMAGE_REGISTRY_HOST.

: "${NOVA_VERSION:?NOVA_VERSION must be set}"
: "${GOOS:?GOOS must be set}"
: "${GOARCH:?GOARCH must be set}"
: "${NOVA_CLI_BIN_NAME:?NOVA_CLI_BIN_NAME must be set}"
: "${NOVA_JIT_HELPER_BIN_NAME:?NOVA_JIT_HELPER_BIN_NAME must be set}"
: "${NOVA_AGENT_RELEASE_REPO:?NOVA_AGENT_RELEASE_REPO must be set}"
: "${NOVA_SCHEDULER_RELEASE_REPO:?NOVA_SCHEDULER_RELEASE_REPO must be set}"
: "${NOVA_IMAGE_REGISTRY_HOST:?NOVA_IMAGE_REGISTRY_HOST must be set}"

cli_bin="${NOVA_CLI_BIN_NAME}"
jit_bin="${NOVA_JIT_HELPER_BIN_NAME}"

staging="nova-${GOOS}-${GOARCH}-${NOVA_VERSION}"

rm -rf "$staging"
mkdir -p "$staging/nova"

cp manifests/nova/README.md "$staging/"
cp -r try-nova-public-dir/examples "$staging/nova"
cp -r manifests/nova/install "$staging/nova"
cp "$cli_bin" "$staging/"
cp "$jit_bin" "$staging/"
cp -r charts/ "$staging/"

# Point the packaged charts at this build's release images and registry
# (NOVA_IMAGE_REGISTRY in the Makefile), whatever the defaults in the repo say.
set_chart_value() { # file, perl regex matching the whole line, replacement line
    REPL="$3" perl -i -pe "s|$2|\$ENV{REPL}|" "$1"
    grep -qxF "$3" "$1" || { echo "package-nova.sh: no line matching '$2' in $1" >&2; exit 1; }
}
set_chart_value "$staging/charts/agent/values.yaml" '^  repository: \S+/nova-agent$' "  repository: ${NOVA_AGENT_RELEASE_REPO}"
set_chart_value "$staging/charts/agent/values.yaml" '^  registry: \S+$' "  registry: ${NOVA_IMAGE_REGISTRY_HOST}"
set_chart_value "$staging/charts/scheduler/values.yaml" '^    repository: \S+/nova-scheduler$' "    repository: ${NOVA_SCHEDULER_RELEASE_REPO}"
set_chart_value "$staging/charts/scheduler/values.yaml" '^  registry: \S+$' "  registry: ${NOVA_IMAGE_REGISTRY_HOST}"

# Bake registry credentials into the chart values only when provided.
if [[ -n "${NOVA_DOCKER_USERNAME:-}" && -n "${NOVA_DOCKER_PASSWORD:-}" ]]; then
    for chart in scheduler agent; do
        sed -i "s/username: \"\"/username: \"${NOVA_DOCKER_USERNAME}\"/" "$staging/charts/${chart}/values.yaml"
        sed -i "s/password: \"\"/password: \"${NOVA_DOCKER_PASSWORD}\"/" "$staging/charts/${chart}/values.yaml"
    done
fi

tar -czvf "${staging}.tar.gz" "$staging"
rm -rf "$staging"
