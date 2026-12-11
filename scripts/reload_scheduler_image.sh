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


set -e
# usage:
# env KUBECONFIG=./kubeconfig-e2e-test-cp ./hack/reload_scheduler_image.sh

readonly app="scheduler"
readonly imageName=elotl/nova-$app-dev:dev
readonly target="cp"
env NOVA_VERSION=dev make "image-nova-$app"
kind load docker-image --name "$target" "$imageName" && echo "$imageName loaded in $target" > /dev/stderr
kubectl delete pods -n elotl -l component=nova-scheduler
