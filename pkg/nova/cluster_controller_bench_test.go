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
	"context"
	"fmt"
	"io"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/klog/v2"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
)

// makeNode creates a test node with the given name and allocatable resources.
func makeNode(name string, cpu, memory string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"kubernetes.io/hostname": name,
			},
		},
		Spec: corev1.NodeSpec{
			Unschedulable: false,
			Taints:        []corev1.Taint{},
		},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(cpu),
				corev1.ResourceMemory: resource.MustParse(memory),
			},
			Capacity: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(cpu),
				corev1.ResourceMemory: resource.MustParse(memory),
			},
		},
	}
}

// makePod creates a test pod scheduled on the given node with specified resource requests.
func makePod(name, nodeName, namespace string, cpuRequest, memoryRequest string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{{
				Name:  "main",
				Image: "busybox",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse(cpuRequest),
						corev1.ResourceMemory: resource.MustParse(memoryRequest),
					},
				},
			}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
		},
	}
}

// generateCluster creates a set of nodes and pods for benchmarking.
// Returns the nodes, pods, and a fake clientset pre-populated with them.
func generateCluster(numNodes, podsPerNode int) ([]*corev1.Node, []*corev1.Pod, *fake.Clientset) {
	nodes := make([]*corev1.Node, 0, numNodes)
	pods := make([]*corev1.Pod, 0, numNodes*podsPerNode)

	for i := 0; i < numNodes; i++ {
		nodeName := fmt.Sprintf("node-%d", i)
		nodes = append(nodes, makeNode(nodeName, "16", "64Gi"))

		for j := 0; j < podsPerNode; j++ {
			podName := fmt.Sprintf("pod-%d-%d", i, j)
			pods = append(pods, makePod(podName, nodeName, "default", "100m", "256Mi"))
		}
	}

	// Build fake clientset with all objects.
	objs := make([]runtime.Object, 0, len(nodes)+len(pods))
	for i := range nodes {
		objs = append(objs, nodes[i])
	}
	for i := range pods {
		objs = append(objs, pods[i])
	}
	client := fake.NewSimpleClientset(objs...)

	return nodes, pods, client
}

// BenchmarkReportClusterNodesResourcesAndTaints benchmarks the lister-based
// node/pod listing in reportClusterNodesResourcesAndTaints across different
// cluster sizes. This measures the agent-side hot path improvement.
func BenchmarkReportClusterNodesResourcesAndTaints(b *testing.B) {
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	benchmarks := []struct {
		name        string
		numNodes    int
		podsPerNode int
	}{
		{"1_node_10_pods", 1, 10},
		{"5_nodes_10_pods", 5, 10},
		{"10_nodes_50_pods", 10, 50},
		{"50_nodes_100_pods", 50, 100},
		{"100_nodes_50_pods", 100, 50},
	}

	for _, bm := range benchmarks {
		b.Run(bm.name, func(b *testing.B) {
			nodes, pods, client := generateCluster(bm.numNodes, bm.podsPerNode)

			nodeLister := fakeNodeLister(nodes...)
			podLister := fakePodLister(pods...)

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cluster := &clusterv1alpha1.Cluster{
					Status: clusterv1alpha1.ClusterStatus{},
				}
				err := reportClusterNodesResourcesAndTaints(
					context.Background(), client, cluster, nodeLister, podLister,
				)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkReportClusterNodesResourcesAndTaints_Iterative measures repeated
// calls to reportClusterNodesResourcesAndTaints on the same cluster object,
// simulating the real-world wait.Until loop where maps are reused via clear().
func BenchmarkReportClusterNodesResourcesAndTaints_Iterative(b *testing.B) {
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	nodes, pods, client := generateCluster(10, 50)
	nodeLister := fakeNodeLister(nodes...)
	podLister := fakePodLister(pods...)

	cluster := &clusterv1alpha1.Cluster{
		Status: clusterv1alpha1.ClusterStatus{},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		err := reportClusterNodesResourcesAndTaints(
			context.Background(), client, cluster, nodeLister, podLister,
		)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDistributePodsByNode benchmarks the single-pass pod distribution step.
func BenchmarkDistributePodsByNode(b *testing.B) {
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	nodes, pods, _ := generateCluster(10, 50)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = distributePodsByNode(pods, nodes)
	}
}
