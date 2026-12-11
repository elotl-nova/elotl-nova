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

REPO_ROOT=$(git rev-parse --show-toplevel)

"${REPO_ROOT}/systest/nova/setup_e2e_test_novactl.sh"

"${REPO_ROOT}/systest/nova/run_tests_novactl.sh" $@
if [[ "${KEEP_CLUSTERS}" != "yes" ]]
then
  "${REPO_ROOT}/systest/nova/teardown_kind_cluster.sh"
fi
