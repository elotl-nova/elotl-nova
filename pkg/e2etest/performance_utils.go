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

package e2etest

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/push"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// PerformanceMetrics captures E2E performance data
type E2EPerformanceMetrics struct {
	TestName           string
	NodeCount          int
	SchedulingLatency  []time.Duration
	MemoryUsage        []uint64
	AllocationCount    []uint64
	TransformCallCount int
	CacheHitRate       float64
	StartTime          time.Time
	EndTime            time.Time
}

// PerformanceMonitor tracks performance during E2E tests
type PerformanceMonitor struct {
	metrics            *E2EPerformanceMetrics
	pushgateway        string
	metricsRegistry    *prometheus.Registry
	transformCounter   *prometheus.CounterVec
	transformHistogram *prometheus.HistogramVec
	memoryGauge        *prometheus.GaugeVec
}

// NewPerformanceMonitor creates a new performance monitor
func NewPerformanceMonitor(testName string, pushgateway string) *PerformanceMonitor {
	registry := prometheus.NewRegistry()

	transformCounter := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "nova_transform_calls_total",
			Help: "Total number of Transform function calls",
		},
		[]string{"test_name", "type"}, // type: cached, uncached
	)

	transformHistogram := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "nova_transform_duration_seconds",
			Help:    "Duration of Transform function calls",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"test_name", "type"},
	)

	memoryGauge := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "nova_memory_usage_bytes",
			Help: "Memory usage during tests",
		},
		[]string{"test_name", "metric_type"}, // metric_type: heap, alloc, gc_count
	)

	registry.MustRegister(transformCounter)
	registry.MustRegister(transformHistogram)
	registry.MustRegister(memoryGauge)

	return &PerformanceMonitor{
		metrics: &E2EPerformanceMetrics{
			TestName: testName,
		},
		pushgateway:        pushgateway,
		metricsRegistry:    registry,
		transformCounter:   transformCounter,
		transformHistogram: transformHistogram,
		memoryGauge:        memoryGauge,
	}
}

// StartMonitoring begins performance monitoring
func (pm *PerformanceMonitor) StartMonitoring() {
	pm.metrics.StartTime = time.Now()
	go pm.monitorMemory()
}

// StopMonitoring ends performance monitoring
func (pm *PerformanceMonitor) StopMonitoring() {
	pm.metrics.EndTime = time.Now()
	if pm.pushgateway != "" {
		pm.pushMetrics()
	}
}

// RecordSchedulingLatency records scheduling operation latency
func (pm *PerformanceMonitor) RecordSchedulingLatency(duration time.Duration) {
	pm.metrics.SchedulingLatency = append(pm.metrics.SchedulingLatency, duration)
	pm.transformHistogram.WithLabelValues(pm.metrics.TestName, "scheduling").Observe(duration.Seconds())
}

// RecordTransformCall records a Transform function call
func (pm *PerformanceMonitor) RecordTransformCall(cached bool, duration time.Duration) {
	pm.metrics.TransformCallCount++

	callType := "uncached"
	if cached {
		callType = "cached"
	}

	pm.transformCounter.WithLabelValues(pm.metrics.TestName, callType).Inc()
	pm.transformHistogram.WithLabelValues(pm.metrics.TestName, callType).Observe(duration.Seconds())
}

// monitorMemory continuously monitors memory usage
func (pm *PerformanceMonitor) monitorMemory() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)

		pm.metrics.MemoryUsage = append(pm.metrics.MemoryUsage, m.HeapAlloc)
		pm.metrics.AllocationCount = append(pm.metrics.AllocationCount, m.Mallocs)

		pm.memoryGauge.WithLabelValues(pm.metrics.TestName, "heap").Set(float64(m.HeapAlloc))
		pm.memoryGauge.WithLabelValues(pm.metrics.TestName, "alloc").Set(float64(m.TotalAlloc))
		pm.memoryGauge.WithLabelValues(pm.metrics.TestName, "gc_count").Set(float64(m.NumGC))
	}
}

// pushMetrics pushes metrics to Prometheus pushgateway
func (pm *PerformanceMonitor) pushMetrics() {
	pusher := push.New(pm.pushgateway, "nova-e2e-performance").
		Gatherer(pm.metricsRegistry).
		Grouping("instance", pm.metrics.TestName)

	if err := pusher.Push(); err != nil {
		fmt.Printf("Failed to push metrics: %v\n", err)
	}
}

// GetMetrics returns the collected metrics
func (pm *PerformanceMonitor) GetMetrics() *E2EPerformanceMetrics {
	return pm.metrics
}

// WaitForDeploymentRunningWithMetrics waits for deployment with performance monitoring
func WaitForDeploymentRunningWithMetrics(ctx context.Context, t *testing.T, c kubernetes.Interface,
	pm *PerformanceMonitor, namespace, deployName string, replicas int32, timeout time.Duration) error {

	start := time.Now()
	defer func() {
		duration := time.Since(start)
		if pm != nil {
			pm.RecordSchedulingLatency(duration)
		}
	}()

	if t != nil {
		t.Logf("waiting for %s/%s reaching %v available replicas for %s", namespace, deployName, replicas, timeout)
	}
	return PollUntilTimeout(ctx, time.Second, timeout, true, IsDeploymentReplicasAvailable(ctx, t, c, deployName, namespace, replicas))
}

// MeasureClusterSchedulingPerformance measures scheduling performance across different cluster sizes
func MeasureClusterSchedulingPerformance(ctx context.Context, t *testing.T, c kubernetes.Interface,
	pm *PerformanceMonitor, namespace string, nodeCounts []int) error {

	for _, nodeCount := range nodeCounts {
		t.Run(fmt.Sprintf("ClusterSize_%d", nodeCount), func(t *testing.T) {
			// Create test pods to trigger scheduling
			deployments := []struct {
				name     string
				replicas int32
				cpu      string
				memory   string
			}{
				{"test-deploy-1", 5, "100m", "128Mi"},
				{"test-deploy-2", 3, "200m", "256Mi"},
				{"test-deploy-3", 2, "500m", "512Mi"},
			}

			for _, deploy := range deployments {
				// Create deployment manifest
				deployment := &v1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      deploy.name,
						Namespace: namespace,
					},
					Spec: v1.PodSpec{
						Containers: []v1.Container{
							{
								Name:  "test-container",
								Image: "nginx:latest",
								Resources: v1.ResourceRequirements{
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse(deploy.cpu),
										v1.ResourceMemory: resource.MustParse(deploy.memory),
									},
								},
							},
						},
					},
				}

				// Measure deployment creation and scheduling
				start := time.Now()
				_, err := c.CoreV1().Pods(namespace).Create(ctx, deployment, metav1.CreateOptions{})
				if err != nil {
					t.Errorf("Failed to create deployment %s: %v", deploy.name, err)
					continue
				}

				// Wait for scheduling to complete
				err = WaitForPodInPhase(ctx, t, c, namespace, deploy.name, v1.PodRunning, 5*time.Minute)
				duration := time.Since(start)

				if pm != nil {
					pm.RecordSchedulingLatency(duration)
				}

				if err != nil {
					t.Errorf("Deployment %s failed to schedule: %v", deploy.name, err)
				}

				// Cleanup
				if err := c.CoreV1().Pods(namespace).Delete(ctx, deploy.name, metav1.DeleteOptions{}); err != nil {
					t.Logf("Failed to delete pod %s: %v", deploy.name, err)
				}
			}
		})
	}

	return nil
}

// PrintPerformanceSummary prints a summary of performance metrics
func PrintPerformanceMetrics(t *testing.T, metrics *E2EPerformanceMetrics) {
	t.Logf("=== Performance Summary for %s ===", metrics.TestName)
	t.Logf("Test Duration: %v", metrics.EndTime.Sub(metrics.StartTime))
	t.Logf("Transform Calls: %d", metrics.TransformCallCount)

	if len(metrics.SchedulingLatency) > 0 {
		var total time.Duration
		min := metrics.SchedulingLatency[0]
		max := metrics.SchedulingLatency[0]

		for _, latency := range metrics.SchedulingLatency {
			total += latency
			if latency < min {
				min = latency
			}
			if latency > max {
				max = latency
			}
		}

		avg := total / time.Duration(len(metrics.SchedulingLatency))
		t.Logf("Scheduling Latency - Avg: %v, Min: %v, Max: %v", avg, min, max)
	}

	if len(metrics.MemoryUsage) > 0 {
		var total uint64
		max := metrics.MemoryUsage[0]
		min := metrics.MemoryUsage[0]

		for _, usage := range metrics.MemoryUsage {
			total += usage
			if usage > max {
				max = usage
			}
			if usage < min {
				min = usage
			}
		}

		avg := total / uint64(len(metrics.MemoryUsage))
		t.Logf("Memory Usage - Avg: %d bytes, Min: %d bytes, Max: %d bytes", avg, min, max)
	}
}
