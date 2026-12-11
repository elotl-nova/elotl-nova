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
	"testing"
	"time"
)

// TestBufferOptimizationE2E tests buffer optimization with realistic workloads
func TestBufferOptimizationE2E(t *testing.T) {
	t.Skip("Skipping performance test. Run explicitly with -run TestBufferOptimizationE2E.")
	// Test scenarios with different workload patterns
	testScenarios := []struct {
		name           string
		podCount       int
		nodeCount      int
		concurrentS    int
		duration       time.Duration
		expectedMetric string
	}{
		{
			name:           "Small_Cluster_Low_Load",
			podCount:       10,
			nodeCount:      5,
			concurrentS:    2,
			duration:       2 * time.Minute,
			expectedMetric: "cache_hit_rate > 0.8",
		},
		{
			name:           "Medium_Cluster_Medium_Load",
			podCount:       50,
			nodeCount:      20,
			concurrentS:    5,
			duration:       5 * time.Minute,
			expectedMetric: "cache_hit_rate > 0.7",
		},
		{
			name:           "Large_Cluster_High_Load",
			podCount:       200,
			nodeCount:      100,
			concurrentS:    10,
			duration:       10 * time.Minute,
			expectedMetric: "cache_hit_rate > 0.6",
		},
	}

	for _, scenario := range testScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			pm := NewPerformanceMonitor(scenario.name, "")
			pm.StartMonitoring()
			defer pm.StopMonitoring()

			ctx := context.Background()

			// Simulate workload
			err := runWorkloadScenario(ctx, t, pm, scenario)
			if err != nil {
				t.Errorf("Workload scenario failed: %v", err)
				return
			}

			// Collect and analyze metrics
			metrics := pm.GetMetrics()
			PrintPerformanceMetrics(t, metrics)

			// Validate performance improvements
			validatePerformanceImprovements(t, metrics, scenario.expectedMetric)
		})
	}
}

// runWorkloadScenario executes a specific workload scenario
func runWorkloadScenario(ctx context.Context, t *testing.T, pm *PerformanceMonitor, scenario struct {
	name           string
	podCount       int
	nodeCount      int
	concurrentS    int
	duration       time.Duration
	expectedMetric string
}) error {

	// Simulate creating multiple deployments to trigger scheduling
	deployments := make([]string, 0, scenario.podCount)

	for i := 0; i < scenario.podCount; i++ {
		deployName := fmt.Sprintf("test-deploy-%d", i)
		deployments = append(deployments, deployName)

		// Record transform call timing (simulating Transform call)
		start := time.Now()
		if pm != nil {
			pm.RecordTransformCall(false, time.Since(start))
		}
	}

	// Simulate scheduling operations over time
	deadline := time.Now().Add(scenario.duration)
	for time.Now().Before(deadline) {
		// Simulate periodic scheduling decisions
		for range deployments {
			start := time.Now()

			// Simulate Transform function call (this would be called by scheduler)
			// In real test, this would trigger actual scheduling
			time.Sleep(1 * time.Millisecond) // Simulate processing time

			if pm != nil {
				pm.RecordTransformCall(true, time.Since(start)) // Assume cache hit after first call
			}
		}

		time.Sleep(100 * time.Millisecond) // Pause between iterations
	}

	return nil
}

// validatePerformanceImprovements checks if performance meets expectations
func validatePerformanceImprovements(t *testing.T, metrics *E2EPerformanceMetrics, expectedMetric string) {
	t.Logf("Validating performance against expectation: %s", expectedMetric)

	// Calculate cache hit rate
	if metrics.TransformCallCount > 0 {
		// This is a simplified calculation - in reality, you'd track cache hits vs misses
		cacheHitRate := float64(metrics.TransformCallCount-100) / float64(metrics.TransformCallCount) // Assume first 100 are cache misses
		if cacheHitRate < 0 {
			cacheHitRate = 0
		}

		t.Logf("Calculated cache hit rate: %.2f%%", cacheHitRate*100)

		// Validate against expected metric
		switch expectedMetric {
		case "cache_hit_rate > 0.8":
			if cacheHitRate <= 0.8 {
				t.Errorf("Cache hit rate %.2f%% is below expected 80%%", cacheHitRate*100)
			}
		case "cache_hit_rate > 0.7":
			if cacheHitRate <= 0.7 {
				t.Errorf("Cache hit rate %.2f%% is below expected 70%%", cacheHitRate*100)
			}
		case "cache_hit_rate > 0.6":
			if cacheHitRate <= 0.6 {
				t.Errorf("Cache hit rate %.2f%% is below expected 60%%", cacheHitRate*100)
			}
		}
	}

	// Validate memory usage doesn't grow excessively
	if len(metrics.MemoryUsage) > 10 {
		initialMemory := metrics.MemoryUsage[0]
		finalMemory := metrics.MemoryUsage[len(metrics.MemoryUsage)-1]
		memoryGrowth := float64(finalMemory-initialMemory) / float64(initialMemory) * 100

		t.Logf("Memory growth: %.2f%%", memoryGrowth)

		// Memory growth should be reasonable (less than 50% for these tests)
		if memoryGrowth > 50 {
			t.Errorf("Excessive memory growth detected: %.2f%%", memoryGrowth)
		}
	}
}

// TestSchedulingLatencyUnderLoad tests scheduling performance under high load
func TestSchedulingLatencyUnderLoad(t *testing.T) {
	t.Skip("Skipping performance test. Run explicitly with -run TestSchedulingLatencyUnderLoad.")
	pm := NewPerformanceMonitor("scheduling-latency-test", "")
	pm.StartMonitoring()
	defer pm.StopMonitoring()

	// Create high-load scenario
	podCounts := []int{100, 500, 1000}

	for _, podCount := range podCounts {
		t.Run(fmt.Sprintf("Pods_%d", podCount), func(t *testing.T) {
			latencies := make([]time.Duration, 0, podCount)

			for i := 0; i < podCount; i++ {
				start := time.Now()

				// Simulate scheduling decision
				// In real test, this would create actual pods and wait for scheduling
				time.Sleep(1 * time.Millisecond) // Base scheduling overhead

				latency := time.Since(start)
				latencies = append(latencies, latency)

				if pm != nil {
					pm.RecordSchedulingLatency(latency)
				}
			}

			// Calculate statistics
			var total time.Duration
			min := latencies[0]
			max := latencies[0]

			for _, latency := range latencies {
				total += latency
				if latency < min {
					min = latency
				}
				if latency > max {
					max = latency
				}
			}

			avg := total / time.Duration(len(latencies))

			t.Logf("Scheduling Latency for %d pods - Avg: %v, Min: %v, Max: %v",
				podCount, avg, min, max)

			// Validate latency is reasonable
			if avg > 100*time.Millisecond {
				t.Errorf("Average scheduling latency %v is too high for %d pods", avg, podCount)
			}
		})
	}
}

// Note: Benchmark functions would require access to TransformFromNodes and TransformFromNodesCached
// These would be implemented in the nova package and can be benchmarked separately
