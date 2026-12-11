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

# Compare fleet-test pprof captures of two builds; see pprof_compare.py.
# Usage: ./compare_fleet_pprof_runs.sh <base_dir>[,<base_dir>...] <candidate_dir>[,<candidate_dir>...] [base_label] [candidate_label]
exec python3 "$(dirname "${BASH_SOURCE[0]}")/pprof_compare.py" fleet "$@"
