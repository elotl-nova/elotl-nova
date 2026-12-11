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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	restclient "k8s.io/client-go/rest"
)

type PreFlightCheckErrs struct {
	errs       []error
	addCRDHint bool
}

const crdHint = `
Please install Nova's CRDs:
    Cluster, SchedulePolicy, ScheduleGroup, "RecoveryPlan, RecoveryRun and
    ReceivedAlert
Follow instructions at:

	https://docs.elotl.co/nova/installation_novactl#install-nova-control-plane
`

func (p *PreFlightCheckErrs) Error() string {
	if len(p.errs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("PreFlight checks failed: ")
	for i, err := range p.errs {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(err.Error())
	}
	if p.addCRDHint {
		b.WriteString(crdHint)
	}
	return b.String()
}

func (p *PreFlightCheckErrs) addErrRBAC(err error, namespace, name string) {
	if err != nil {
		p.errs = append(
			p.errs,
			fmt.Errorf(
				"cannot find required object in the Nova Control Plane: %s/%s %w",
				namespace,
				name,
				err,
			),
		)
	}
}

func (p *PreFlightCheckErrs) addErrCRD(_ []byte, err error) {
	if err != nil {
		p.errs = append(
			p.errs,
			fmt.Errorf(
				"required CRD not installed in the Nova Control Plane: %w",
				err,
			),
		)
		p.addCRDHint = true
	}
}

func (p *PreFlightCheckErrs) NoErrors() bool {
	return len(p.errs) == 0
}

func ControlPlanePreFlightCheck(
	ctx context.Context,
	c client.Client,
	discoveryRESTClient restclient.Interface,
	ns string,
	roleName string,
	cancel context.CancelFunc,
) bool {
	requiredObjs := []client.Object{
		&corev1.ServiceAccount{
			TypeMeta: v1.TypeMeta{
				APIVersion: "/v1",
				Kind:       "ServiceAccount",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.ClusterInitServiceAccountName,
			},
		},
		&rbacv1.ClusterRole{
			TypeMeta: v1.TypeMeta{
				APIVersion: "rbac.authorization.k8s.io/v1",
				Kind:       "ClusterRole",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.NovaAgentInitName,
			},
		},
		&rbacv1.ClusterRole{
			TypeMeta: v1.TypeMeta{
				APIVersion: "rbac.authorization.k8s.io/v1",
				Kind:       "ClusterRole",
			},
			ObjectMeta: v1.ObjectMeta{Name: roleName},
		},
		&rbacv1.Role{
			TypeMeta: v1.TypeMeta{
				APIVersion: "rbac.authorization.k8s.io/v1",
				Kind:       "Role",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.NovaAgentInitName,
			},
		},
		&rbacv1.ClusterRoleBinding{
			TypeMeta: v1.TypeMeta{
				APIVersion: "rbac.authorization.k8s.io/v1",
				Kind:       "ClusterRoleBinding",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.ClusterInitClusterRoleBindingName,
			},
		},
		&rbacv1.RoleBinding{
			TypeMeta: v1.TypeMeta{
				APIVersion: "rbac.authorization.k8s.io/v1",
				Kind:       "RoleBinding",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.ClusterInitRoleBindingName,
			},
		},
		&corev1.Secret{
			TypeMeta: v1.TypeMeta{
				APIVersion: "/v1",
				Kind:       "Secret",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.ClusterInitKubeconfigSecretName,
			},
		},
		&corev1.Secret{
			TypeMeta: v1.TypeMeta{
				APIVersion: "/v1",
				Kind:       "Secret",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.ClusterInitServiceAccountSecretName,
			},
		},
		&admissionregistrationv1.ValidatingWebhookConfiguration{
			TypeMeta: v1.TypeMeta{
				APIVersion: "admissionregistration.k8s.io/v1",
				Kind:       "ValidatingWebhookConfiguration",
			},
			ObjectMeta: v1.ObjectMeta{
				Name: novaresources.ValidatingWebhookConfigName,
			},
		},
	}
	preFlightCheckErrs := &PreFlightCheckErrs{
		errs: make([]error, 0),
	}

	for _, obj := range requiredObjs {
		err := c.Get(ctx, types.NamespacedName{
			Namespace: ns,
			Name:      obj.GetName(),
		}, obj)
		preFlightCheckErrs.addErrRBAC(err, ns, obj.GetName())
	}

	crdPaths := []string{
		"/apis/cluster.elotl.co/v1alpha1/clusters",
		"/apis/policy.elotl.co/v1alpha1/schedulegroups",
		"/apis/policy.elotl.co/v1alpha1/schedulepolicies",
		"/apis/recovery.elotl.co/v1alpha1/recoveryplans",
		"/apis/recovery.elotl.co/v1alpha1/recoveryruns",
		"/apis/recovery.elotl.co/v1alpha1/receivedalerts",
	}
	for _, path := range crdPaths {
		preFlightCheckErrs.addErrCRD(
			discoveryRESTClient.Get().AbsPath(path).DoRaw(ctx),
		)
	}

	if preFlightCheckErrs.NoErrors() {
		klog.Info(
			"Preflight check succeeded: Nova Control Plane is configured and ready.",
		)
		cancel()
		<-ctx.Done()
		return false
	} else {
		klog.Info(preFlightCheckErrs)
		return true
	}
}

func CreateOrUpdateControlPlaneReadyEvent(
	ctx context.Context,
	clusterClient client.Client,
	ns, reason string,
) error {
	name := "NovaControlPlaneReady"
	event := &corev1.Event{
		ObjectMeta: v1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				"nova.elotl.co/ready-event": "yes",
			},
		},
		InvolvedObject: corev1.ObjectReference{
			Kind:      "Deployment",
			Namespace: ns,
			Name:      "nova-scheduler",
		},
		FirstTimestamp:      v1.Now(),
		Reason:              reason,
		Message:             "Nova Control Plane is installed and ready",
		Type:                corev1.EventTypeNormal,
		ReportingController: "nova-scheduler",
	}
	freshEvent := &corev1.Event{}
	if apierrors.IsNotFound(clusterClient.Get(ctx,
		types.NamespacedName{Name: name, Namespace: ns},
		freshEvent)) {
		return clusterClient.Create(ctx, event)
	} else {
		return clusterClient.Update(ctx, event)
	}
}
