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

package kubernetes

import (
	"encoding/hex"
	"hash/fnv"

	"github.com/davecgh/go-spew/spew"
)

var computeHashPrinter = spew.ConfigState{
	Indent:         " ",
	SortKeys:       true,
	DisableMethods: true,
	SpewKeys:       true,
}

func ComputeHash(object interface{}) string {
	hasher := fnv.New128a()
	_, err := computeHashPrinter.Fprintf(hasher, "%#v", object)
	// This should never happen in practice
	if err != nil {
		panic(err)
	}
	output := []byte{}
	return hex.EncodeToString(hasher.Sum(output))
}

func ComputeHashFromString(s string) string {
	hasher := fnv.New128a()
	_, err := computeHashPrinter.Fprintf(hasher, "%s", s)
	// This should never happen in practice
	if err != nil {
		panic(err)
	}
	output := []byte{}
	return hex.EncodeToString(hasher.Sum(output))
}

func ComputeShortHashFromString(s string) string {
	// Original result is 32 bytes long, we return an 8 bytes string.
	return ComputeHashFromString(s)[24:]
}
