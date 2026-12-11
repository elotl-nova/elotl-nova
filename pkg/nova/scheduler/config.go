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

package scheduler

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// SchedulingExclusionsConfigMapName is the name of the ConfigMap that contains scheduling exclusions
const SchedulingExclusionsConfigMapName = "nova-scheduling-exclusions"

// SchedulingExclusions contains patterns for resources that should be excluded from scheduling
type SchedulingExclusions struct {
	Namespaces   []string `yaml:"namespaces"`
	ClusterScope []string `yaml:"cluster-scoped"`
	Labels       []string `yaml:"labels"`
}

// ShouldExclude checks if a resource matches any exclusion pattern
// nolint:cyclop
func (e *SchedulingExclusions) ShouldExclude(novaNamespace, namespace, kind, name string, resourceLabels map[string]string) (bool, string) {
	// Always exclude the kubernetes service running in the Nova control plane
	if name == "kubernetes" && namespace == "default" && kind == "Service" {
		return true, "service kind matches default/kubernetes service"
	}
	// Always exclude the novaNamespace itself and objects in the novaNamespace
	if kind == "Namespace" && name == novaNamespace {
		return true, fmt.Sprintf("namespace kind matches novaNamespace %s", novaNamespace)
	}
	if namespace == novaNamespace {
		return true, fmt.Sprintf("object in novaNamespace %s", novaNamespace)
	}

	// Check namespace exclusions
	if namespace != "" {
		for _, pattern := range e.Namespaces {
			if matched, _ := filepath.Match(pattern, namespace); matched {
				return true, fmt.Sprintf("namespace matches pattern %q", pattern)
			}
		}
	}

	// Check cluster-scoped resource exclusions
	if namespace == "" && kind != "" && name != "" {
		resourcePath := fmt.Sprintf("%s/%s", kind, name)
		for _, pattern := range e.ClusterScope {
			if matched, _ := filepath.Match(pattern, resourcePath); matched {
				return true, fmt.Sprintf("cluster resource matches pattern %q", pattern)
			}
		}
	}

	// Check label exclusions
	if len(resourceLabels) > 0 {
		for _, labelSelector := range e.Labels {
			selector, err := labels.Parse(labelSelector)
			if err != nil {
				klog.Warningf("Invalid label selector %q: %v", labelSelector, err)
				continue
			}
			if selector.Matches(labels.Set(resourceLabels)) {
				return true, fmt.Sprintf("labels match selector %q", labelSelector)
			}
		}
	}

	return false, ""
}

// SchedulerConfigManager manages the scheduler configuration
type SchedulerConfigManager struct {
	mu         sync.RWMutex
	exclusions *SchedulingExclusions
	namespace  string
	client     client.Client
}

// NewSchedulerConfigManager creates a new SchedulerConfigManager
func NewSchedulerConfigManager(client client.Client, namespace string) *SchedulerConfigManager {
	return &SchedulerConfigManager{
		exclusions: &SchedulingExclusions{},
		namespace:  namespace,
		client:     client,
	}
}

// Initialize loads the initial configuration
func (s *SchedulerConfigManager) Initialize(ctx context.Context) error {
	if err := s.loadConfig(ctx); err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to load config: %v", err)
		}
		klog.Info("No ConfigMap found, using empty configuration")
	}
	return nil
}

// WithControllerManager sets up the config manager as a controller and initializes it
func (s *SchedulerConfigManager) WithControllerManager(mgr manager.Manager) error {
	if err := s.Initialize(context.Background()); err != nil {
		return fmt.Errorf("failed to initialize scheduler config: %v", err)
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.ConfigMap{}).
		WithEventFilter(predicate.Funcs{
			CreateFunc: func(e event.CreateEvent) bool {
				return e.Object.GetNamespace() == s.namespace && e.Object.GetName() == SchedulingExclusionsConfigMapName
			},
			UpdateFunc: func(e event.UpdateEvent) bool {
				return e.ObjectNew.GetNamespace() == s.namespace && e.ObjectNew.GetName() == SchedulingExclusionsConfigMapName
			},
			DeleteFunc: func(e event.DeleteEvent) bool {
				return e.Object.GetNamespace() == s.namespace && e.Object.GetName() == SchedulingExclusionsConfigMapName
			},
		}).
		Complete(s)
}

// Reconcile implements the reconcile.Reconciler interface
func (s *SchedulerConfigManager) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	if req.Namespace != s.namespace || req.Name != SchedulingExclusionsConfigMapName {
		return reconcile.Result{}, nil
	}

	if err := s.loadConfig(ctx); err != nil {
		klog.Errorf("Failed to update scheduler config: %v", err)
		return reconcile.Result{}, err
	}

	return reconcile.Result{}, nil
}

// GetExclusions returns the current scheduling exclusions
func (s *SchedulerConfigManager) GetExclusions() *SchedulingExclusions {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.exclusions
}

func (s *SchedulerConfigManager) GetNamespace() string {
	return s.namespace
}

func (s *SchedulerConfigManager) loadConfig(ctx context.Context) error {
	configMap := &corev1.ConfigMap{}
	err := s.client.Get(ctx, client.ObjectKey{
		Namespace: s.namespace,
		Name:      SchedulingExclusionsConfigMapName,
	}, configMap)

	if err != nil {
		if apierrors.IsNotFound(err) {
			klog.Warningf("ConfigMap '%s' not found in namespace '%s', using empty configuration", SchedulingExclusionsConfigMapName, s.namespace)
			return err
		}
		return fmt.Errorf("failed to get config map: %v", err)
	}

	exclusions := &SchedulingExclusions{
		Namespaces:   parseConfigMapValue(configMap.Data["namespaces"]),
		ClusterScope: parseConfigMapValue(configMap.Data["cluster-scoped"]),
		Labels:       parseConfigMapValue(configMap.Data["labels"]),
	}

	s.mu.Lock()
	s.exclusions = exclusions
	s.mu.Unlock()

	klog.Info("Scheduler configuration loaded from ConfigMap")
	return nil
}

func parseConfigMapValue(value string) []string {
	if value == "" {
		return nil
	}
	// Split by newlines and trim whitespace
	lines := strings.Split(strings.TrimSpace(value), "\n")
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
