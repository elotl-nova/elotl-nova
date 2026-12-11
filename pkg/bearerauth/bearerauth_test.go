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

package bearerauth

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAuthorized(t *testing.T) {
	const token = "shared-token"
	tests := []struct {
		name     string
		header   string
		expected string
		want     bool
	}{
		{name: "valid token", header: "Bearer " + token, expected: token, want: true},
		{name: "lowercase scheme", header: "bearer " + token, expected: token, want: true},
		{name: "wrong token", header: "Bearer wrong", expected: token, want: false},
		{name: "no header", header: "", expected: token, want: false},
		{name: "no scheme", header: token, expected: token, want: false},
		{name: "empty token in header", header: "Bearer ", expected: token, want: false},
		{name: "different length token does not leak via length", header: "Bearer " + token + "x", expected: token, want: false},
		{name: "empty expected token fails closed", header: "Bearer " + token, expected: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Authorized(tt.header, tt.expected))
		})
	}
}
