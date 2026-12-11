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


# set -e

# Clean up any existing novactl binaries
rm ./novactl-*-*-* || true

# Remove existing kubectl-nova installation
sudo rm /usr/local/bin/kubectl-nova || true

# Build novactl
make novactl

# Install novactl as kubectl plugin
sudo ./novactl-* kubectl-install

echo "novactl built and installed successfully!"

export IMAGE_TAG="$(make get-nova-image-tag)"
export SKIP_PRELOAD_TEST_IMAGES=true
export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64

set +e

# Two easy fixes:
# 1. Source it instead of executing it — this runs it in your current shell so the export sticks:
# // bash
# source ./build_install_novactl.sh   # or: . ./build_install_novactl.sh
# ./systest/nova/run_nova_e2e_novactl.sh
# 2. Move the export before the script call in your workflow:
# // bash
# ./build_install_novactl.sh
# export IMAGE_TAG="$(make get-nova-image-tag)"
# ./systest/nova/run_nova_e2e_novactl.sh