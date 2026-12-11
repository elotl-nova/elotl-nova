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
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
)

type ImagePullPolicy corev1.PullPolicy

var DefaultImagePullPolicy = ImagePullPolicy(corev1.PullAlways)

func (i *ImagePullPolicy) String() string {
	return string(*i)
}

func (i *ImagePullPolicy) Type() string {
	return "image-pull-policy"
}

func (i *ImagePullPolicy) AsPullPolicy() corev1.PullPolicy {
	return corev1.PullPolicy(*i)
}

var validValues = []string{
	string(corev1.PullAlways),
	string(corev1.PullNever),
	string(corev1.PullIfNotPresent),
}

func (i *ImagePullPolicy) Set(v string) error {
	if slices.Contains(validValues, v) {
		*i = ImagePullPolicy(v)
		return nil
	} else {
		return fmt.Errorf("invalid image pull policy: %s", v)
	}
}
