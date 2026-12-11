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
	"embed"
	"fmt"
	"io/fs"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

//go:embed crds/*.yaml
var crdYAMLs embed.FS

// ensureCRDs checks whether Nova's CRDs are present on the
// Nova API server and creates any that are missing.
func ensureCRDs(ctx context.Context, cpClient client.Client) error {
	if err := apiextensions.AddToScheme(cpClient.Scheme()); err != nil {
		return fmt.Errorf("adding apiextensions to scheme: %w", err)
	}

	crds, err := loadCRDs()
	if err != nil {
		return fmt.Errorf("loading CRD manifests: %w", err)
	}

	for _, crd := range crds {
		var existing apiextensions.CustomResourceDefinition
		err := cpClient.Get(ctx, client.ObjectKey{Name: crd.GetName()}, &existing)
		if err == nil {
			klog.V(2).Infof("CRD already present: %s", crd.GetName())
			continue
		}

		klog.Infof("CRD not found, creating: %s", crd.GetName())
		if err := cpClient.Create(ctx, crd); err != nil {
			return fmt.Errorf("creating CRD %s: %w", crd.GetName(), err)
		}
	}

	klog.Info("All Nova CRDs are present.")
	return nil
}

func loadCRDs() ([]*apiextensions.CustomResourceDefinition, error) {
	scheme := runtime.NewScheme()
	if err := apiextensions.AddToScheme(scheme); err != nil {
		return nil, err
	}
	codecs := serializer.NewCodecFactory(scheme)
	decoder := codecs.UniversalDeserializer()

	entries, err := fs.ReadDir(crdYAMLs, "crds")
	if err != nil {
		return nil, err
	}

	var crds []*apiextensions.CustomResourceDefinition
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, err := crdYAMLs.ReadFile("crds/" + entry.Name())
		if err != nil {
			return nil, err
		}
		obj, _, err := decoder.Decode(content, nil, nil)
		if err != nil {
			return nil, fmt.Errorf("decoding %s: %w", entry.Name(), err)
		}
		crds = append(crds, obj.(*apiextensions.CustomResourceDefinition))
	}
	return crds, nil
}
