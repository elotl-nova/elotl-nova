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

// Package v1alpha1 contains types describing the NVIDIA NIM Operator's NIMService
// custom resource. Nova does not own or reconcile NIMService; it parses this shape
// to estimate pod resource requests for NIM-based workload placement. The types in
// NIMService.go are generated from NVIDIA's published JSON schema (see the file's
// own header) and should not be hand-edited.
package v1alpha1
