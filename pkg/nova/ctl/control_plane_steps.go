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

package ctl

import (
	"context"
	"errors"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func DeleteCPClusterRoles(ctx context.Context, input *ProcessInput) error {
	var errs []error
	if err := input.ClusterClient.RbacV1().ClusterRoles().Delete(
		ctx,
		novaresources.NovaAgentInitName,
		metav1.DeleteOptions{},
	); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, err)
	}
	if err := input.ClusterClient.RbacV1().ClusterRoleBindings().Delete(
		ctx,
		novaresources.NovaAgentInitName,
		metav1.DeleteOptions{},
	); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func Uninstall(ctx context.Context, input *ProcessInput) error {
	return HelmUninstallScheduler(ctx, input.Namespace, input.kubeContext, "")
}

func DeleteSecret(ctx context.Context, input *ProcessInput) error {
	if err := input.ClusterClient.CoreV1().Secrets(input.Namespace).Delete(
		ctx,
		"elotl",
		metav1.DeleteOptions{},
	); err != nil && !apierrors.IsNotFound(err) {
		return err
	}

	return nil
}
