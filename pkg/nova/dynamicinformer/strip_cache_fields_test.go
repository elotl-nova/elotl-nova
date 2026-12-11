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

package dynamicinformer_test

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
)

func TestProjectedKindResource(t *testing.T) {
	projected := map[string]string{
		"Deployment":  "deployments",
		"StatefulSet": "statefulsets",
		"ReplicaSet":  "replicasets",
		"DaemonSet":   "daemonsets",
		"Job":         "jobs",
		"CronJob":     "cronjobs",
		"Pod":         "pods",
	}
	for kind, wantResource := range projected {
		resource, ok := dynamicinformer.ProjectedKindResource(kind)
		if !ok {
			t.Errorf("ProjectedKindResource(%q): expected projected", kind)
		}
		if resource != wantResource {
			t.Errorf("ProjectedKindResource(%q) = %q, want %q", kind, resource, wantResource)
		}
	}

	for _, kind := range []string{"Service", "ConfigMap", "NetworkPolicy", "Ox", ""} {
		if resource, ok := dynamicinformer.ProjectedKindResource(kind); ok || resource != "" {
			t.Errorf("ProjectedKindResource(%q) = (%q, %v), want (\"\", false)", kind, resource, ok)
		}
	}
}

func stripped(t *testing.T, obj map[string]interface{}) *unstructured.Unstructured {
	t.Helper()
	out, err := dynamicinformer.StripCacheFields(&unstructured.Unstructured{Object: obj})
	if err != nil {
		t.Fatalf("StripCacheFields: %v", err)
	}
	return out.(*unstructured.Unstructured)
}

func podTemplate() map[string]interface{} {
	return map[string]interface{}{
		"metadata": map[string]interface{}{"labels": map[string]interface{}{"app": "web"}},
		"spec": map[string]interface{}{
			"nodeSelector": map[string]interface{}{"disk": "ssd"},
			"affinity": map[string]interface{}{
				"nodeAffinity": map[string]interface{}{
					"requiredDuringSchedulingIgnoredDuringExecution": map[string]interface{}{},
				},
				"podAffinity": map[string]interface{}{
					"requiredDuringSchedulingIgnoredDuringExecution": []interface{}{},
				},
				"podAntiAffinity": map[string]interface{}{},
			},
			"containers": []interface{}{
				map[string]interface{}{
					"name":  "web",
					"image": "nginx:latest",
					"resources": map[string]interface{}{
						"requests": map[string]interface{}{"cpu": "100m"},
					},
				},
			},
		},
	}
}

func assertSlimPodTemplate(t *testing.T, u *unstructured.Unstructured, pathToTemplate ...string) {
	t.Helper()
	containersPath := append(append([]string{}, pathToTemplate...), "spec", "containers")
	containers, found, _ := unstructured.NestedSlice(u.Object, containersPath...)
	if !found || len(containers) != 1 {
		t.Fatalf("containers not found at %v", containersPath)
	}
	c := containers[0].(map[string]interface{})
	if c["name"] != "web" {
		t.Errorf("container name = %v, want web", c["name"])
	}
	if _, hasResources := c["resources"]; !hasResources {
		t.Error("container resources must be kept (the scheduler reads them)")
	}
	if _, hasImage := c["image"]; hasImage {
		t.Error("container image must be stripped from the slim cache")
	}
	selectorPath := append(append([]string{}, pathToTemplate...), "spec", "nodeSelector")
	if _, found, _ := unstructured.NestedMap(u.Object, selectorPath...); !found {
		t.Error("nodeSelector must be kept (the scheduler reads it)")
	}
	affinityPath := append(append([]string{}, pathToTemplate...), "spec", "affinity")
	affinity, found, _ := unstructured.NestedMap(u.Object, affinityPath...)
	if !found {
		t.Fatal("affinity must be kept (the scheduler reads it)")
	}
	for _, field := range []string{"nodeAffinity", "podAffinity", "podAntiAffinity"} {
		if _, ok := affinity[field]; !ok {
			t.Errorf("affinity.%s must be kept (the scheduler reads it)", field)
		}
	}
}

func TestStripCacheFields_JobProjection(t *testing.T) {
	u := stripped(t, map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   map[string]interface{}{"name": "job", "namespace": "default"},
		"spec": map[string]interface{}{
			"parallelism":  int64(3),
			"completions":  int64(6),
			"backoffLimit": int64(4),
			"template":     podTemplate(),
		},
		"status": map[string]interface{}{"active": int64(1)},
	})

	for field, want := range map[string]int64{"parallelism": 3, "completions": 6} {
		got, found, _ := unstructured.NestedInt64(u.Object, "spec", field)
		if !found || got != want {
			t.Errorf("spec.%s = %v (found=%v), want %d", field, got, found, want)
		}
	}
	if _, found, _ := unstructured.NestedInt64(u.Object, "spec", "backoffLimit"); found {
		t.Error("spec.backoffLimit should be stripped (not read by the scheduler)")
	}
	if _, hasStatus := u.Object["status"]; hasStatus {
		t.Error("status should be stripped")
	}
	assertSlimPodTemplate(t, u, "spec", "template")
}

func TestStripCacheFields_CronJobProjection(t *testing.T) {
	u := stripped(t, map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata":   map[string]interface{}{"name": "cj", "namespace": "default"},
		"spec": map[string]interface{}{
			"schedule":          "*/5 * * * *",
			"suspend":           true,
			"concurrencyPolicy": "Forbid",
			"jobTemplate": map[string]interface{}{
				"spec": map[string]interface{}{
					"parallelism":  int64(2),
					"completions":  int64(4),
					"backoffLimit": int64(1),
					"template":     podTemplate(),
				},
			},
		},
	})

	// Outer CronJob spec fields are kept as-is.
	if v, found, _ := unstructured.NestedString(u.Object, "spec", "schedule"); !found || v != "*/5 * * * *" {
		t.Errorf("spec.schedule = %q (found=%v), want kept", v, found)
	}
	if v, found, _ := unstructured.NestedBool(u.Object, "spec", "suspend"); !found || !v {
		t.Error("spec.suspend must be kept")
	}
	if v, found, _ := unstructured.NestedString(u.Object, "spec", "concurrencyPolicy"); !found || v != "Forbid" {
		t.Error("spec.concurrencyPolicy must be kept")
	}

	// The nested Job spec is slimmed, symmetric with the Job kind.
	for field, want := range map[string]int64{"parallelism": 2, "completions": 4} {
		got, found, _ := unstructured.NestedInt64(u.Object, "spec", "jobTemplate", "spec", field)
		if !found || got != want {
			t.Errorf("spec.jobTemplate.spec.%s = %v (found=%v), want %d", field, got, found, want)
		}
	}
	if _, found, _ := unstructured.NestedInt64(u.Object, "spec", "jobTemplate", "spec", "backoffLimit"); found {
		t.Error("spec.jobTemplate.spec.backoffLimit should be stripped")
	}
	assertSlimPodTemplate(t, u, "spec", "jobTemplate", "spec", "template")
}
