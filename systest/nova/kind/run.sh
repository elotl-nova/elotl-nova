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

#
# Create a Kind cluster pool, run e2e tests against it, then tear down.
#
# Usage:
#   ./systest/nova/kind/run.sh -run TestPluginGetClusters
#
# Set KEEP_CLUSTERS=yes to skip teardown after the run (useful for debugging).

set -e

REPO_ROOT=$(git rev-parse --show-toplevel)

"${REPO_ROOT}/systest/nova/kind/setup.sh"

shuffle_seed="${GO_TEST_SHUFFLE_SEED:=on}"

if [ -z "${GO_TEST_JSON_OUTPUT:-}" ]; then
	set +e
	"${REPO_ROOT}/systest/nova/kind/test.sh" -shuffle="$shuffle_seed" "$@"
	TEST_EXIT=$?
	set -e
else
	set +e -o pipefail
	"${REPO_ROOT}/systest/nova/kind/test.sh" -json -shuffle="$shuffle_seed" "$@" | tee "$GO_TEST_JSON_OUTPUT"
	TEST_EXIT=$?
	set -e
fi

if [[ "${KEEP_CLUSTERS}" != "yes" ]]; then
	"${REPO_ROOT}/systest/nova/kind/teardown.sh"
fi

if [[ $TEST_EXIT -eq 0 ]]; then
	echo "--- SUCCESS: all tests passed." >&2
else
	echo "--- FAILURE: tests failed (exit code $TEST_EXIT)." >&2
fi

exit $TEST_EXIT
