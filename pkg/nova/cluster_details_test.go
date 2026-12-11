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
	"testing"

	"github.com/stretchr/testify/assert"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRun(t *testing.T) {
	nodes := apiv1.NodeList{
		Items: []apiv1.Node{
			{
				Spec: apiv1.NodeSpec{
					ProviderID: "aws:///us-east-1b/i-0b662ef9931388ba0",
				},
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"topology.kubernetes.io/region": "us-east-1",
					},
				},
			},
		},
	}

	noDetailsNodes := apiv1.NodeList{
		Items: []apiv1.Node{
			{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"topology.kubernetes.io/not.recognized": "us-east-1",
					},
				},
			},
		},
	}

	testCases := []struct {
		name                string
		client              *fake.Clientset
		expextedDetails     *ClusterDetails
		expectedError       bool
		expectedErrorString string
	}{
		{
			name:   "node exists, details returned",
			client: fake.NewClientset(&nodes),
			expextedDetails: &ClusterDetails{
				Provider:       "aws",
				Region:         "us-east-1",
				Zone:           "UNSET",
				AgentNamespace: "elotl",
			},
			expectedError:       false,
			expectedErrorString: "",
		},
		{
			name:   "node exists, but details not set, empty details returned",
			client: fake.NewClientset(&noDetailsNodes),
			expextedDetails: &ClusterDetails{
				Provider:       "UNSET",
				Region:         "UNSET",
				Zone:           "UNSET",
				AgentNamespace: "elotl",
			},
			expectedError:       false,
			expectedErrorString: "",
		},
		{
			name:   "no nodes error returned",
			client: fake.NewClientset(&apiv1.NodeList{}),
			expextedDetails: &ClusterDetails{
				Provider: "",
				Region:   "",
			},
			expectedError:       true,
			expectedErrorString: "failed no nodes returned",
		},
	}

	for _, testCase := range testCases {
		t.Run(t.Name(), func(t *testing.T) {

			details, err := GetClusterDetails(context.TODO(), testCase.client, "elotl", "")
			assert.Equal(t, testCase.expextedDetails, details)
			if testCase.expectedError {
				assert.Equal(t, testCase.expectedErrorString, fmt.Sprint(err))
			}
		})
	}
}
