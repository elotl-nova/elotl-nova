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

// Package bearerauth verifies Authorization: Bearer headers against an
// expected shared token. It is used by both the alert webhook
// (pkg/nova/webhook) and the nova-jit-helper (cmd/host-execute) so the two
// endpoints enforce the same check instead of drifting apart.
package bearerauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"
)

// Authorized reports whether authHeader carries a Bearer token matching
// expectedToken. The scheme name is matched case-insensitively per RFC
// 7235. An empty expectedToken fails closed.
func Authorized(authHeader, expectedToken string) bool {
	if expectedToken == "" {
		return false
	}
	scheme, token, _ := strings.Cut(authHeader, " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return false
	}
	// Compare digests, not the raw values: ConstantTimeCompare returns
	// early on length mismatch, which would leak the token length. Hashing
	// both sides first makes the comparison constant-time regardless of
	// input lengths.
	return subtle.ConstantTimeCompare(digest(token), digest(expectedToken)) == 1
}

func digest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
