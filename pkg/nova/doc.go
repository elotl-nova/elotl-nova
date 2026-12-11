// Copyright The Nova Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

// Package nova is the core Nova library, shared by both the nova-scheduler (control
// plane) and nova-agent (workload cluster) binaries. It implements the schedule,
// cluster, status, and status-merger controllers; the scheduler and policy
// evaluation logic; Group and Spread scheduling semantics; resource estimation for
// capacity-based placement; and Just-in-Time cluster lifecycle management. The
// control plane and agent are distinguished only by which of this package's
// controllers each binary wires up, not by any runtime mode flag within the
// package itself.
package nova
