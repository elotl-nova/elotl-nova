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

// Package webhook implements Nova's Kubernetes admission webhooks: validation of
// SchedulePolicy and RecoveryPlan resources, ingestion of Alertmanager alerts that
// can trigger disaster-recovery runs, and the Luna-autoscaler mutating webhook that
// labels pod specs for Luna's consideration.
package webhook
