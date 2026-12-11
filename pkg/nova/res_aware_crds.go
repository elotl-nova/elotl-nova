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
	_ "embed"
	"slices"
	"strings"
	"sync"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	kartav1alpha1 "github.com/run-ai/karta/pkg/api/runai/v1alpha1"
	kartaresource "github.com/run-ai/karta/pkg/resource"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// To perform resource-aware custom resource scheduling, Nova needs to obtain the pod spec and replica
// count for the pod(s) that the associated CRD defines, and to check the CR object status after launch.
// There is no standard across K8s CRDs for doing these tasks, giving rise to bespoke logic, as is the
// case in Nova handling of RayCluster/RayService/RayJob/NIMCache/NIMService.

// In this module, karta (https://github.com/run-ai/karta) is used to simplify these tasks.  For each
// CRD type of interest, a karta custom resource is defined to indicate the location of the fields
// containing pod spec, replica, and status information.  The CRDs this module currently handles are:
// DynamoGraphDeployment: used by the NVIDIA Dynamo serving system https://github.com/ai-dynamo/dynamo
// LeaderWorkerSet: used by the Kubernetes LeaderWorkerSet project https://lws.sigs.k8s.io/docs/overview/
// InferenceService: used by the KServe project https://github.com/kserve/kserve
// PyTorchJob: used by Kubeflow https://www.kubeflow.org/docs/components/trainer/legacy-v1/user-guides/pytorch/
// JobSet: used by K8s JobSet controller https://github.com/kubernetes-sigs/jobset
// Milvus: used by the Milvus project https://github.com/zilliztech/milvus-operator

//go:embed res_aware_crds_data/dynamo.yaml
var dynamoKartaYAML []byte

//go:embed res_aware_crds_data/lws.yaml
var lwsKartaYAML []byte

//go:embed res_aware_crds_data/kserve.yaml
var kserveKartaYAML []byte

//go:embed res_aware_crds_data/pytorch.yaml
var pytorchKartaYAML []byte

//go:embed res_aware_crds_data/jobset.yaml
var jobsetKartaYAML []byte

//go:embed res_aware_crds_data/milvus.yaml
var milvusKartaYAML []byte

var (
	dynamoOnce   sync.Once
	dynamoKarta  kartav1alpha1.Karta
	lwsOnce      sync.Once
	lwsKarta     kartav1alpha1.Karta
	kserveOnce   sync.Once
	kserveKarta  kartav1alpha1.Karta
	pytorchOnce  sync.Once
	pytorchKarta kartav1alpha1.Karta
	jobsetOnce   sync.Once
	jobsetKarta  kartav1alpha1.Karta
	milvusOnce   sync.Once
	milvusKarta  kartav1alpha1.Karta
)

func getDynamoKarta() *kartav1alpha1.Karta {
	dynamoOnce.Do(func() {
		_ = yaml.Unmarshal(dynamoKartaYAML, &dynamoKarta)
	})
	return &dynamoKarta
}

func getLWSKarta() *kartav1alpha1.Karta {
	lwsOnce.Do(func() {
		_ = yaml.Unmarshal(lwsKartaYAML, &lwsKarta)
	})
	return &lwsKarta
}

func getKServeKarta() *kartav1alpha1.Karta {
	kserveOnce.Do(func() {
		_ = yaml.Unmarshal(kserveKartaYAML, &kserveKarta)
	})
	return &kserveKarta
}

func getPytorchKarta() *kartav1alpha1.Karta {
	pytorchOnce.Do(func() {
		_ = yaml.Unmarshal(pytorchKartaYAML, &pytorchKarta)
	})
	return &pytorchKarta
}

func getJobsetKarta() *kartav1alpha1.Karta {
	jobsetOnce.Do(func() {
		_ = yaml.Unmarshal(jobsetKartaYAML, &jobsetKarta)
	})
	return &jobsetKarta
}

func getMilvusKarta() *kartav1alpha1.Karta {
	milvusOnce.Do(func() {
		_ = yaml.Unmarshal(milvusKartaYAML, &milvusKarta)
	})
	return &milvusKarta
}

func getPodSpecFromFragmented(frag kartaresource.FragmentedPodSpec) corev1.PodSpec {
	ps := corev1.PodSpec{
		SchedulerName:     frag.SchedulerName,
		PriorityClassName: frag.PriorityClassName,
		ResourceClaims:    frag.ResourceClaims,
	}

	if frag.NodeAffinity != nil || frag.PodAffinity != nil {
		ps.Affinity = &corev1.Affinity{
			NodeAffinity: frag.NodeAffinity,
			PodAffinity:  frag.PodAffinity,
		}
	}

	switch {
	case len(frag.Containers) > 0:
		ps.Containers = frag.Containers
	case frag.Container != nil:
		ps.Containers = []corev1.Container{*frag.Container}
	default:
		ps.Containers = []corev1.Container{}
	}

	if frag.Resources != nil {
		if len(ps.Containers) == 0 {
			container := corev1.Container{}
			ps.Containers = append(ps.Containers, container)
		}
		ps.Containers[0].Resources = *frag.Resources
		if gpus, ok := ps.Containers[0].Resources.Limits["gpu"]; ok {
			ps.Containers[0].Resources.Limits[elotlk8s.NvidiaGPULabel] = gpus
		}
	}
	if len(frag.Image) > 0 {
		if len(ps.Containers) == 0 {
			container := corev1.Container{}
			ps.Containers = append(ps.Containers, container)
		}
		ps.Containers[0].Image = frag.Image
	}

	return ps
}

func GetDGDPodRequests(ctx context.Context, u *unstructured.Unstructured) ([]*PodRequest, error) {
	podRequests := make([]*PodRequest, 0)

	karta := getDynamoKarta()
	factory := kartaresource.NewComponentFactoryFromObject(karta, u)
	children, err := factory.GetChildComponents()
	if err != nil {
		return podRequests, err
	}

	for _, child := range children {
		// Returns map[instanceID → FragmentedPodSpec]; the instanceIDs are
		// service names: "Frontend", "PrefillWorker", "DecodeWorker", etc.
		fragSpecs, err := child.GetFragmentedPodSpec(ctx)
		if err != nil {
			return podRequests, err
		}

		// Returns map[instanceID → Scale].  The Dynamo replicasPath computes
		// effective pod count: (.replicas // 1) * (.multinode.nodeCount // 1)
		scales, err := child.GetScale(ctx)
		if err != nil {
			return podRequests, err
		}

		for instanceID, frag := range fragSpecs {
			// Set replicas to number of pods this service instance will run
			replicas := int32(1)
			if scale, ok := scales[instanceID]; ok && scale.Replicas != nil {
				replicas = int32(*scale.Replicas)
			}
			if replicas <= 0 {
				continue
			}

			podSpec := getPodSpecFromFragmented(frag)
			podRequest := PodRequest{PodSpec: &podSpec, Replicas: replicas,
				Name: componentPodRequestName(DynamoGraphDeploymentKind, u.GetName(), instanceID, u.GetNamespace())}
			klog.V(4).Infof("instanceID=%s, replicas=%d, fragPodSpec=%+v, podRequest=%+v",
				instanceID, replicas, frag, podRequest)

			podRequests = append(podRequests, &podRequest)
		}
	}

	slices.SortFunc(
		podRequests,
		func(a, b *PodRequest) int {
			return strings.Compare(a.Name, b.Name)
		},
	)
	return podRequests, nil
}

func getReplicasViaKarta(ctx context.Context, component *kartaresource.Component, defaultReplicas int32) (int32, error) {
	replicas := defaultReplicas

	scales, err := component.GetScale(ctx)
	if err != nil {
		return replicas, err
	}

	if scalesItem, ok := scales[""]; ok {
		if scalesItem.Replicas != nil {
			replicas = int32(*scalesItem.Replicas)
		} else if scalesItem.MinReplicas != nil {
			replicas = int32(*scalesItem.MinReplicas)
		}
	}
	return replicas, nil
}

func getComponentPodRequestFromTemplateSpec(
	ctx context.Context,
	u *unstructured.Unstructured,
	factory *kartaresource.ComponentFactory,
	componentName, workloadKind string,
) (*PodRequest, error) {
	component, err := factory.GetComponent(componentName)
	if err != nil {
		return nil, err
	}

	replicas, err := getReplicasViaKarta(ctx, component, int32(1))
	if err != nil {
		return nil, err
	}
	if replicas <= 0 {
		return nil, nil
	}

	templateSpecs, err := component.GetPodTemplateSpec(ctx)
	if err != nil {
		return nil, err
	}
	if templateSpec, ok := templateSpecs[""]; ok {
		podRequest := PodRequest{PodSpec: &templateSpec.Spec, Replicas: replicas, Labels: templateSpec.Labels,
			Name: workloadKind + "-" + componentName + ":" + u.GetName() + ":" + u.GetNamespace()}
		klog.V(4).Infof("componentName=%s, replicas=%d, templateSpec=%+v, podRequest=%+v",
			componentName, replicas, templateSpec, podRequest)
		return &podRequest, nil
	}
	return nil, nil
}

func GetLWSPodRequests(ctx context.Context, u *unstructured.Unstructured) ([]*PodRequest, error) {
	podRequests := make([]*PodRequest, 0)

	karta := getLWSKarta()
	factory := kartaresource.NewComponentFactoryFromObject(karta, u)

	for _, componentName := range []string{"leader", "worker"} {
		podRequest, err := getComponentPodRequestFromTemplateSpec(
			ctx, u, factory, componentName, LeaderWorkerSetKind)
		if err != nil {
			return nil, err
		}
		if podRequest != nil {
			podRequests = append(podRequests, podRequest)
		}
	}

	return podRequests, nil
}

func kartaNotFoundError(err error) bool {
	return strings.Contains(err.Error(), "not found")
}

func getKServePredictorPodRequests(
	ctx context.Context, u *unstructured.Unstructured, factory *kartaresource.ComponentFactory,
) (*PodRequest, error) {
	componentName := "predictor"

	predictorComponent, err := factory.GetComponent(componentName)
	if err != nil {
		return nil, err
	}
	replicas, err := getReplicasViaKarta(ctx, predictorComponent, int32(1))
	if err != nil || replicas <= 0 {
		return nil, err
	}

	fragSpecs, err := predictorComponent.GetFragmentedPodSpec(ctx)
	if err != nil {
		return nil, err
	}
	if frag, ok := fragSpecs[""]; ok {
		podSpec := getPodSpecFromFragmented(frag)
		podRequest := PodRequest{PodSpec: &podSpec, Replicas: replicas,
			Name: KServeInferenceServiceKind + "-" + componentName + ":" + u.GetName() + ":" + u.GetNamespace()}
		klog.V(4).Infof("componentName=%s, replicas=%d, fragPodSpec=%+v, podRequest=%+v",
			componentName, replicas, frag, podRequest)
		return &podRequest, nil
	}
	return nil, nil
}

func getKServeTransformerPodRequest(
	ctx context.Context, u *unstructured.Unstructured, factory *kartaresource.ComponentFactory,
) (*PodRequest, error) {
	componentName := "transformer"

	transformerComponent, err := factory.GetComponent(componentName)
	if err != nil {
		if kartaNotFoundError(err) {
			return nil, nil // transformer is optional
		}
		return nil, err
	}
	replicas, err := getReplicasViaKarta(ctx, transformerComponent, int32(1))
	if err != nil || replicas <= 0 {
		return nil, err
	}

	podSpecs, err := transformerComponent.GetPodSpec(ctx)
	if err != nil {
		return nil, err
	}
	klog.V(4).Infof("replicas = %d, podSpecs = %v", replicas, podSpecs)
	if podSpec, ok := podSpecs[""]; ok && len(podSpec.Containers) > 0 {
		podRequest := PodRequest{PodSpec: &podSpec, Replicas: replicas,
			Name: KServeInferenceServiceKind + "-" + componentName + ":" + u.GetName() + ":" + u.GetNamespace()}
		klog.V(4).Infof("componentName=%s, replicas=%d, podSpec=%+v, podRequest=%+v",
			componentName, replicas, podSpec, podRequest)
		return &podRequest, nil
	}
	return nil, nil
}

func GetKServePodRequests(ctx context.Context, u *unstructured.Unstructured) ([]*PodRequest, error) {
	podRequests := make([]*PodRequest, 0)

	karta := getKServeKarta()
	factory := kartaresource.NewComponentFactoryFromObject(karta, u)

	predictorPodRequest, err := getKServePredictorPodRequests(ctx, u, factory)
	if err != nil || predictorPodRequest == nil { // transformer depends on there being a predictor
		return podRequests, err
	}
	podRequests = append(podRequests, predictorPodRequest)

	transformerPodRequest, err := getKServeTransformerPodRequest(ctx, u, factory)
	if err != nil || transformerPodRequest == nil { // transformer is optional
		return podRequests, err
	}
	podRequests = append(podRequests, transformerPodRequest)

	return podRequests, nil
}

func GetPyTorchJobPodRequests(ctx context.Context, u *unstructured.Unstructured) ([]*PodRequest, error) {
	podRequests := make([]*PodRequest, 0)

	karta := getPytorchKarta()
	factory := kartaresource.NewComponentFactoryFromObject(karta, u)

	for _, componentName := range []string{"master", "worker"} {
		podRequest, err := getComponentPodRequestFromTemplateSpec(
			ctx, u, factory, componentName, PyTorchJobKind)
		if err != nil {
			return nil, err
		}
		if podRequest != nil {
			podRequests = append(podRequests, podRequest)
		}
	}

	return podRequests, nil
}

func GetJobSetPodRequests(ctx context.Context, u *unstructured.Unstructured) ([]*PodRequest, error) {
	podRequests := make([]*PodRequest, 0)

	karta := getJobsetKarta()
	factory := kartaresource.NewComponentFactoryFromObject(karta, u)
	children, err := factory.GetChildComponents()
	if err != nil {
		return podRequests, err
	}

	for _, child := range children {
		// Returns map[instanceID → PodTemplateSpec]; the instanceIDs are
		// service names: "Frontend", "PrefillWorker", "DecodeWorker", etc.
		podTemplateSpecs, err := child.GetPodTemplateSpec(ctx)
		if err != nil {
			return podRequests, err
		}

		// Returns map[instanceID → Scale].
		scales, err := child.GetScale(ctx)
		if err != nil {
			return podRequests, err
		}

		for instanceID, podTemplateSpec := range podTemplateSpecs {
			// Set replicas to number of pods this service instance will run
			replicas := int32(1)
			if scale, ok := scales[instanceID]; ok && scale.Replicas != nil {
				replicas = int32(*scale.Replicas)
			}
			if replicas <= 0 {
				continue
			}

			podRequest := PodRequest{PodSpec: &podTemplateSpec.Spec, Replicas: replicas, Labels: podTemplateSpec.Labels,
				Name: componentPodRequestName(JobSetKind, u.GetName(), instanceID, u.GetNamespace())}
			klog.V(4).Infof("instanceID=%s, replicas=%d, podTemplateSpec=%+v, podRequest=%+v",
				instanceID, replicas, podTemplateSpec, podRequest)

			podRequests = append(podRequests, &podRequest)
		}
	}

	slices.SortFunc(
		podRequests,
		func(a, b *PodRequest) int {
			return strings.Compare(a.Name, b.Name)
		},
	)
	return podRequests, nil
}

func GetMilvusPodRequests(ctx context.Context, u *unstructured.Unstructured) ([]*PodRequest, error) {
	podRequests := make([]*PodRequest, 0)

	karta := getMilvusKarta()
	factory := kartaresource.NewComponentFactoryFromObject(karta, u)
	children, err := factory.GetChildComponents()
	if err != nil {
		return podRequests, err
	}

	for _, child := range children {
		scales, err := child.GetScale(ctx)
		if err != nil {
			return podRequests, err
		}
		replicas := int32(0)
		if scalesItem, ok := scales[""]; ok {
			if scalesItem.Replicas != nil {
				replicas = int32(*scalesItem.Replicas)
			}
		}
		if replicas <= 0 {
			continue
		}

		// Returns map[instanceID → FragmentedPodSpec]; the instanceIDs are
		// service names: "Frontend", "PrefillWorker", "DecodeWorker", etc.
		fragSpecs, err := child.GetFragmentedPodSpec(ctx)
		if err != nil {
			return podRequests, err
		}

		for _, frag := range fragSpecs {
			podSpec := getPodSpecFromFragmented(frag)
			podRequest := PodRequest{PodSpec: &podSpec, Replicas: replicas,
				Name: componentPodRequestName(MilvusKind, u.GetName(), child.Name(), u.GetNamespace())}
			klog.V(4).Infof("child.Name=%s, replicas=%d, fragPodSpec=%+v, podRequest=%+v",
				child.Name(), replicas, frag, podRequest)

			podRequests = append(podRequests, &podRequest)
		}
	}

	slices.SortFunc(
		podRequests,
		func(a, b *PodRequest) int {
			return strings.Compare(a.Name, b.Name)
		},
	)
	return podRequests, nil
}
