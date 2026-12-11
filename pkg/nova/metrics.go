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

package nova

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	MetricNamespace = "elotl"
	MetricSubSystem = "nova"

	MetricLabelActionType             = "action_type"
	MetricActionTypeScheduleCreated   = "schedule_created"
	MetricActionTypeScheduleDeleted   = "schedule_deleted"
	MetricActionTypeScheduleFailed    = "schedule_failed"
	MetricActionTypeScheduleUpdated   = "schedule_updated"
	MetricActionTypeScheduleDelegated = "schedule_delegated"

	MetricLabelResult = "result"
	MetricResultOk    = "ok"
	MetricResultErr   = "err"

	MetricLabelClusterName          = "cluster_name"
	MetricLabelTriggeredFromCluster = "triggered_from_cluster"
)

type AgentMetrics struct {
	WorkloadActions   *prometheus.CounterVec
	RescheduleActions *prometheus.CounterVec
}

func NewAgentMetrics() *AgentMetrics {
	workloadActions := promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubSystem,
			Name:      "workload_actions_total",
			Help: "Counts total number of workload actions done by nova agent. " +
				"Labels: action_type (schedule_created, schedule_updated, schedule_deleted)," +
				"cluster_name",
		},
		// schedule_updated, schedule_created, schedule_deleted
		[]string{MetricLabelActionType, MetricLabelClusterName},
	)
	rescheduleActions := promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubSystem,
			Name:      "reschedule_actions_total",
			Help: "Counts total number of times when a ScheduleGroups got rescheduled." +
				"A high number in the short period may indicate a problem with capacity.",
		},
		[]string{MetricLabelTriggeredFromCluster},
	)

	return &AgentMetrics{
		WorkloadActions:   workloadActions,
		RescheduleActions: rescheduleActions,
	}
}

type SchedulerMetrics struct {
	GroupScheduled *prometheus.CounterVec
	GroupSpread    *prometheus.CounterVec
}

func NewSchedulerMetrics() *SchedulerMetrics {
	groupScheduledMetrics := promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubSystem,
			Name:      "groups_scheduled_total",
			Help: "Counts total number of ScheduleGroups scheduled to workload clusters. " +
				"Labels: result (ok, error)",
		},
		[]string{MetricLabelResult}, // success, error
	)
	groupSpreadMetrics := promauto.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubSystem,
			Name:      "groups_spread_total",
			Help: "Counts total number of ScheduleGroups spread across workload clusters. " +
				"Labels: result (ok, error)",
		},
		[]string{MetricLabelResult}, // success, error
	)
	return &SchedulerMetrics{GroupScheduled: groupScheduledMetrics, GroupSpread: groupSpreadMetrics}
}
