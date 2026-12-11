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

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
)

type syncer struct {
	vcURL       string
	clusterPath string
	namespace   string
	capacity    CapacityModel
	kube        kubernetes.Interface
	lastSummary string
}

// runSync mirrors one DRS cluster into one shadow Kubernetes cluster: ESXi hosts become KWOK Nodes and
// powered-on VMs become placeholder Pods bound to their host's Node. A stock nova-agent watching the shadow
// cluster then reports the DRS cluster's per-host free capacity to Nova.
func runSync(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	s := &syncer{}
	var kubeconfig string
	var interval time.Duration
	fs.StringVar(&s.vcURL, "vcenter-url", "", "vCenter SDK URL with credentials, e.g. https://user:pass@vc/sdk")
	fs.StringVar(&s.clusterPath, "drs-cluster", "", "inventory path of the DRS cluster, e.g. /DC0/host/DC0_C0")
	fs.StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig of the shadow Kubernetes cluster for this DRS cluster")
	fs.StringVar(&s.namespace, "namespace", "vmware-vms", "namespace for placeholder Pods of running VMs")
	fs.Float64Var(&s.capacity.VCPUsPerCore, "vcpus-per-core", 1, "vCPU:pCPU overcommit ratio used for host cpu allocatable")
	fs.Float64Var(&s.capacity.HostMemoryReservePercent, "host-memory-reserve-percent", 0,
		"percent of each host's memory held back (HA failover reserve, ESXi overhead)")
	fs.DurationVar(&interval, "interval", 5*time.Second, "resync interval")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if s.vcURL == "" || s.clusterPath == "" || kubeconfig == "" {
		return fmt.Errorf("--vcenter-url, --drs-cluster and --kubeconfig are required")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	s.kube = kubernetes.NewForConfigOrDie(cfg)

	vc, err := connect(ctx, s.vcURL)
	if err != nil {
		return err
	}
	defer func() { _ = vc.Logout(context.Background()) }()

	if err := s.ensureNamespace(ctx); err != nil {
		return err
	}
	log.Printf("sync: mirroring %s every %s", s.clusterPath, interval)
	return every(ctx, interval, func() {
		inv, err := readCluster(ctx, vc.Client, s.clusterPath)
		if err != nil {
			log.Printf("sync: %v", err)
			return
		}
		if err := s.reconcile(ctx, inv); err != nil {
			log.Printf("sync: %v", err)
		}
	})
}

func (s *syncer) ensureNamespace(ctx context.Context) error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: s.namespace}}
	_, err := s.kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func (s *syncer) reconcile(ctx context.Context, inv *ClusterInventory) error {
	if err := s.reconcileNodes(ctx, inv); err != nil {
		return err
	}
	if err := s.reconcilePods(ctx, inv); err != nil {
		return err
	}
	s.logSummary(inv)
	return nil
}

func (s *syncer) reconcileNodes(ctx context.Context, inv *ClusterInventory) error {
	nodes := s.kube.CoreV1().Nodes()
	want := make(map[string]*corev1.Node, len(inv.Hosts))
	for _, h := range inv.Hosts {
		n := hostNode(h, inv.Name, s.capacity)
		want[n.Name] = n
	}

	existing, err := nodes.List(ctx, metav1.ListOptions{LabelSelector: LabelManagedBy + "=" + managedByValue})
	if err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	have := make(map[string]bool, len(existing.Items))
	for i := range existing.Items {
		name := existing.Items[i].Name
		have[name] = true
		if _, ok := want[name]; ok {
			continue
		}
		log.Printf("sync: host %s left cluster %s; deleting node", name, inv.Name)
		if err := nodes.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	for _, name := range slices.Sorted(maps.Keys(want)) {
		n := want[name]
		if !have[name] {
			log.Printf("sync: host %s -> node %s (%s)", n.Annotations[AnnotationHostName], name,
				describeResources(n.Status.Allocatable))
			if _, err := nodes.Create(ctx, n, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("creating node %s: %w", name, err)
			}
			continue
		}
		if err := s.updateNode(ctx, n); err != nil {
			return fmt.Errorf("updating node %s: %w", name, err)
		}
	}
	return nil
}

// updateNode converges labels, cordon state and allocatable. KWOK owns the rest of the Node (conditions,
// heartbeats), so only these fields are touched.
func (s *syncer) updateNode(ctx context.Context, want *corev1.Node) error {
	nodes := s.kube.CoreV1().Nodes()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, err := nodes.Get(ctx, want.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !maps.Equal(cur.Labels, want.Labels) || cur.Spec.Unschedulable != want.Spec.Unschedulable {
			if cur.Spec.Unschedulable != want.Spec.Unschedulable {
				log.Printf("sync: node %s unschedulable=%v", want.Name, want.Spec.Unschedulable)
			}
			cur.Labels = want.Labels
			cur.Spec.Unschedulable = want.Spec.Unschedulable
			if cur, err = nodes.Update(ctx, cur, metav1.UpdateOptions{}); err != nil {
				return err
			}
		}
		if equality.Semantic.DeepEqual(cur.Status.Allocatable, want.Status.Allocatable) {
			return nil
		}
		log.Printf("sync: node %s allocatable -> %s", want.Name, describeResources(want.Status.Allocatable))
		cur.Status.Capacity = want.Status.Capacity
		cur.Status.Allocatable = want.Status.Allocatable
		_, err = nodes.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
		return err
	})
}

func (s *syncer) reconcilePods(ctx context.Context, inv *ClusterInventory) error {
	pods := s.kube.CoreV1().Pods(s.namespace)
	want := make(map[string]*corev1.Pod)
	for _, vm := range inv.VMs {
		// Powered-off VMs hold no CPU/memory on a host, and VMs of hosts outside the cluster have no node.
		if !vm.PoweredOn || vm.HostName == "" {
			continue
		}
		p := vmPod(vm, s.namespace)
		want[p.Name] = p
	}

	existing, err := pods.List(ctx, metav1.ListOptions{LabelSelector: LabelManagedBy + "=" + managedByValue})
	if err != nil {
		return fmt.Errorf("listing placeholder pods: %w", err)
	}
	for i := range existing.Items {
		cur := &existing.Items[i]
		w, ok := want[cur.Name]
		if ok && cur.DeletionTimestamp == nil &&
			cur.Annotations[AnnotationVMSpecHash] == w.Annotations[AnnotationVMSpecHash] {
			delete(want, cur.Name) // up to date
			continue
		}
		if cur.DeletionTimestamp != nil {
			delete(want, cur.Name) // wait for it to go away, recreate next round
			continue
		}
		// Gone, powered off, vMotioned, or resized: pod spec is immutable, so delete (and recreate below).
		log.Printf("sync: VM %s changed or removed; deleting pod %s", cur.Annotations[AnnotationVMName], cur.Name)
		zero := int64(0)
		err := pods.Delete(ctx, cur.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		delete(want, cur.Name)
	}

	for _, name := range slices.Sorted(maps.Keys(want)) {
		p := want[name]
		log.Printf("sync: VM %s on %s -> pod %s (%s)", p.Annotations[AnnotationVMName], p.Spec.NodeName,
			p.Name, describeResources(p.Spec.Containers[0].Resources.Requests))
		if _, err := pods.Create(ctx, p, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating pod %s: %w", p.Name, err)
		}
	}
	return nil
}

func (s *syncer) logSummary(inv *ClusterInventory) {
	running := 0
	for _, vm := range inv.VMs {
		if vm.PoweredOn {
			running++
		}
	}
	summary := fmt.Sprintf("%s: %d hosts, %d powered-on VMs", inv.Name, len(inv.Hosts), running)
	if summary != s.lastSummary {
		log.Printf("sync: %s", summary)
		s.lastSummary = summary
	}
}

// every runs f immediately and then on each tick until ctx is done.
func every(ctx context.Context, interval time.Duration, f func()) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
