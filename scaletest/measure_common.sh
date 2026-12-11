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


############################
# Shared measurement helpers
#
# Source this file from scale test scripts to get measurement init/capture
# functions. Requires CLUSTER_NAME_PREFIX and REPO_ROOT to be set by the
# calling script before sourcing this file.
############################

# Initialize measurement capture: warns if script is missing, then sets
# MEASURE_OUTPUT (either a new init dir or the most recent existing one).
#
# Usage: measure_init
measure_init() {
  MEASURE_SCRIPT="${REPO_ROOT}/scaletest/measure_scale_test.sh"
  if [[ ! -f "$MEASURE_SCRIPT" ]]; then
    echo "WARNING: ${MEASURE_SCRIPT} not found, skipping measurement capture"
    return 0
  elif [[ ! -x "$MEASURE_SCRIPT" ]]; then
    echo "WARNING: ${MEASURE_SCRIPT} is not executable (run: chmod +x ${MEASURE_SCRIPT})"
    return 0
  fi

  # Check for existing results directory; create a new one if none found
  local existing
  existing=$(ls -td "${REPO_ROOT}/scaletest/results-incremental-"* 2>/dev/null | head -1 || true)
  if [[ -n "$existing" ]]; then
    MEASURE_OUTPUT="$existing"
  else
    MEASURE_OUTPUT=$("$MEASURE_SCRIPT" -c "${CLUSTER_NAME_PREFIX}" init)
  fi
  echo "Measurement output directory: ${MEASURE_OUTPUT}"
}

# Initialize measurement capture into a brand-new results directory.
# Unlike measure_init, this never reuses an existing directory, so a fresh
# setup run never appends onto a previous run's files. Sets MEASURE_OUTPUT.
#
# Usage: measure_init_fresh
measure_init_fresh() {
  MEASURE_SCRIPT="${REPO_ROOT}/scaletest/measure_scale_test.sh"
  if [[ ! -f "$MEASURE_SCRIPT" ]]; then
    echo "WARNING: ${MEASURE_SCRIPT} not found, skipping measurement capture"
    return 0
  elif [[ ! -x "$MEASURE_SCRIPT" ]]; then
    echo "WARNING: ${MEASURE_SCRIPT} is not executable (run: chmod +x ${MEASURE_SCRIPT})"
    return 0
  fi

  MEASURE_OUTPUT=$("$MEASURE_SCRIPT" -c "${CLUSTER_NAME_PREFIX}" init)
  echo "Measurement output directory: ${MEASURE_OUTPUT}"
}

# Initialize measurement capture using only an existing results directory.
# Unlike measure_init, this never creates a new directory. Sets
# MEASURE_OUTPUT only if an existing results dir is found.
#
# Usage: measure_init_existing
measure_init_existing() {
  MEASURE_SCRIPT="${REPO_ROOT}/scaletest/measure_scale_test.sh"
  if [[ ! -f "$MEASURE_SCRIPT" ]]; then
    echo "WARNING: ${MEASURE_SCRIPT} not found, skipping measurement capture"
    return 0
  elif [[ ! -x "$MEASURE_SCRIPT" ]]; then
    echo "WARNING: ${MEASURE_SCRIPT} is not executable (run: chmod +x ${MEASURE_SCRIPT})"
    return 0
  fi

  local existing
  existing=$(ls -td "${REPO_ROOT}/scaletest/results-incremental-"* 2>/dev/null | head -1 || true)
  if [[ -n "$existing" ]]; then
    MEASURE_OUTPUT="$existing"
  else
    echo "WARNING: No existing results directory found, skipping measurement capture"
  fi
}

# Capture a measurement snapshot for the given phase.
#
# Usage: measure_capture <phase-label>
measure_capture() {
  local phase="${1:?phase argument required}"
  if [[ -x "${MEASURE_SCRIPT:-}" ]]; then
    "$MEASURE_SCRIPT" -c "${CLUSTER_NAME_PREFIX}" -o "${MEASURE_OUTPUT}" capture "$phase"
  fi
}
