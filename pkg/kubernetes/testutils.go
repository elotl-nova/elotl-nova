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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/util/yaml"
)

func resourceFromYaml(reader io.Reader, output interface{}) error {
	return yaml.NewYAMLOrJSONDecoder(reader, 4096).Decode(output)
}

func loadResourceFromYamlError(filename string, data interface{}) error {
	reader, err := os.Open(filepath.Clean(filename))
	if err != nil {
		return err
	}
	defer func() {
		err := reader.Close()
		if err != nil {
			fmt.Printf("Error closing reader: %v", err)
		}
	}()
	return resourceFromYaml(reader, data)
}

func LoadResourceFromYaml(t *testing.T, filepath string, data interface{}) {
	if err := loadResourceFromYamlError(filepath, data); err != nil {
		t.Fatalf("failed to load %s: %s", filepath, err)
	}
}
