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
	"strings"

	extensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func isElotlCrd(crd *extensions.CustomResourceDefinition) bool {
	return crd != nil && strings.HasSuffix(crd.Name, "elotl.co")
}

func getGVRsFromCrd(crd *extensions.CustomResourceDefinition, maxVersionCount int) map[schema.GroupVersionResource]struct{} {
	if crd == nil {
		return map[schema.GroupVersionResource]struct{}{}
	}
	capacity := len(crd.Spec.Versions)
	if maxVersionCount != AllCRDVersions && maxVersionCount < capacity {
		capacity = maxVersionCount
	}
	gvrs := make(map[schema.GroupVersionResource]struct{}, capacity)

	for ind, version := range crd.Spec.Versions {

		gvrs[schema.GroupVersionResource{
			Group:    crd.Spec.Group,
			Version:  version.Name,
			Resource: crd.Spec.Names.Plural,
		}] = struct{}{}
		if maxVersionCount != AllCRDVersions && ind == maxVersionCount-1 {
			break
		}
	}

	return gvrs
}

// getGVKsFromCrd returns the GroupVersionKind for every version served by crd.
// Unlike getGVRsFromCrd (used for the scheduler's GVR-keyed dynamic informers),
// this is keyed by Kind since the agent's per-GVK status controllers are
// registered by GroupVersionKind.
func getGVKsFromCrd(crd *extensions.CustomResourceDefinition) map[schema.GroupVersionKind]struct{} {
	if crd == nil {
		return map[schema.GroupVersionKind]struct{}{}
	}
	gvks := make(map[schema.GroupVersionKind]struct{}, len(crd.Spec.Versions))
	for _, version := range crd.Spec.Versions {
		if !version.Served {
			continue
		}
		gvks[schema.GroupVersionKind{
			Group:   crd.Spec.Group,
			Version: version.Name,
			Kind:    crd.Spec.Names.Kind,
		}] = struct{}{}
	}
	return gvks
}
