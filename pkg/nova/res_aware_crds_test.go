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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/yaml"
)

//go:embed res_aware_crds_data/dynamo_agg_8b.yaml
var dgdcr []byte

//go:embed res_aware_crds_data/lws_sglang.yaml
var lwscr []byte

//go:embed res_aware_crds_data/lws_sglang0.yaml
var lwscr0 []byte

//go:embed res_aware_crds_data/kserve_qwen.yaml
var kservecr []byte

//go:embed res_aware_crds_data/kserve_trans.yaml
var kservecrtrans []byte

//go:embed res_aware_crds_data/pytorch_mnist.yaml
var pytorchmnist []byte

//go:embed res_aware_crds_data/jobset_train.yaml
var jobsettrain []byte

//go:embed res_aware_crds_data/jobset_multiple.yaml
var jobsetmultiple []byte

//go:embed res_aware_crds_data/milvus_example.yaml
var milvuscrprod []byte

func getUnstructuredFromYAML(yamlBytes []byte) (*unstructured.Unstructured, error) {
	var unstructuredObj map[string]interface{}
	err := yaml.Unmarshal(yamlBytes, &unstructuredObj)
	return &unstructured.Unstructured{Object: unstructuredObj}, err
}

func TestGetDGDPodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(dgdcr)
	assert.NoError(t, err)

	podRequests, err := GetDGDPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 2)

	assert.Equal(t, podRequests[0].Replicas, int32(1))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[1].Replicas, int32(1))
	assert.Equal(t, len(podRequests[1].PodSpec.Containers), 1)

	assert.ElementsMatch(
		t,
		podRequests,
		[]*PodRequest{
			{
				Name:     "DynamoGraphDeployment:vllm-agg/Frontend:",
				Replicas: 1,
				PodSpec: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Image:      "my-registry/dynamo-frontend:my-tag",
						Command:    []string{"/bin/sh", "-c"},
						Args:       []string{"python3 -m dynamo.frontend --http-port 8000"},
						WorkingDir: "/workspace/examples/backends/vllm",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("1"),
								corev1.ResourceMemory: resource.MustParse("1Gi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("128"),
								corev1.ResourceMemory: resource.MustParse("100Gi"),
							},
						},
					}},
				},
			},
			{
				Name:     "DynamoGraphDeployment:vllm-agg/VllmDecodeWorker:",
				Replicas: 1,
				PodSpec: &corev1.PodSpec{
					Containers: []corev1.Container{{
						Image:      "my-registry/vllm-runtime:my-tag",
						Command:    []string{"/bin/sh", "-c"},
						Args:       []string{"python3 -m dynamo.vllm --model nvidia/Llama-3.1-8B-Instruct-FP8 --no-enable-prefix-caching 2>&1 | tee /tmp/vllm.log"},
						WorkingDir: "/workspace/examples/backends/vllm",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("1"),
								corev1.ResourceMemory: resource.MustParse("1Gi"),
								"gpu":                 resource.MustParse("1"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("128"),
								corev1.ResourceMemory: resource.MustParse("100Gi"),
								"gpu":                 resource.MustParse("1"),
								"nvidia.com/gpu":      resource.MustParse("1"),
							},
						},
						StartupProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								HTTPGet: &corev1.HTTPGetAction{
									Path: "/health",
									Port: intstr.FromInt32(9090),
								},
							},
							PeriodSeconds:    10,
							FailureThreshold: 60,
						},
					}},
				},
			},
		})
}

func TestGetLWSPodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(lwscr)
	assert.NoError(t, err)

	podRequests, err := GetLWSPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 2)

	assert.Equal(t, podRequests[0].Replicas, int32(2))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[1].Replicas, int32(4))
	assert.Equal(t, len(podRequests[1].PodSpec.Containers), 1)

	assert.ElementsMatch(
		t,
		podRequests,
		[]*PodRequest{
			{
				Name:     "LeaderWorkerSet-leader:sglang:",
				Labels:   map[string]string{"role": "leader"},
				Replicas: 2,
				PodSpec: &corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: "dshm",
						VolumeSource: corev1.VolumeSource{
							EmptyDir: &corev1.EmptyDirVolumeSource{
								Medium: corev1.StorageMediumMemory,
							},
						},
					}},
					Containers: []corev1.Container{{
						Name:  "sglang-leader",
						Image: "lmsysorg/sglang:latest",
						Command: []string{
							"python3",
							"-m", "sglang.launch_server",
							"--model-path", "meta-llama/Meta-Llama-3.1-8B-Instruct",
							"--tp", "2",
							"--dist-init-addr", "$(LWS_LEADER_ADDRESS):20000",
							"--nnodes", "$(LWS_GROUP_SIZE)",
							"--node-rank", "$(LWS_WORKER_INDEX)",
							"--trust-remote-code",
							"--host", "0.0.0.0",
							"--port", "40000",
						},
						Ports: []corev1.ContainerPort{{
							ContainerPort: 40000,
						}},
						Env: []corev1.EnvVar{{
							Name:  "HF_TOKEN",
							Value: "$HF_TOKEN",
						}},
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								"nvidia.com/gpu": resource.MustParse("1"),
							},
						},
						VolumeMounts: []corev1.VolumeMount{{
							Name:      "dshm",
							MountPath: "/dev/shm",
						}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{
									Port: intstr.FromInt(40000),
								},
							},
							InitialDelaySeconds: 15,
							PeriodSeconds:       10,
						},
					}},
				},
			},
			{
				Name:     "LeaderWorkerSet-worker:sglang:",
				Replicas: 4,
				PodSpec: &corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: "dshm",
						VolumeSource: corev1.VolumeSource{
							EmptyDir: &corev1.EmptyDirVolumeSource{
								Medium: corev1.StorageMediumMemory,
							},
						},
					}},
					Containers: []corev1.Container{{
						Name:  "sglang-worker",
						Image: "lmsysorg/sglang:latest",
						Command: []string{
							"python3",
							"-m", "sglang.launch_server",
							"--model-path", "meta-llama/Meta-Llama-3.1-8B-Instruct",
							"--tp", "2",
							"--dist-init-addr", "$(LWS_LEADER_ADDRESS):20000",
							"--nnodes", "$(LWS_GROUP_SIZE)",
							"--node-rank", "$(LWS_WORKER_INDEX)",
							"--trust-remote-code",
						},
						Env: []corev1.EnvVar{{
							Name:  "HF_TOKEN",
							Value: "$HF_TOKEN",
						}},
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								"nvidia.com/gpu": resource.MustParse("1"),
							},
						},
						VolumeMounts: []corev1.VolumeMount{{
							Name:      "dshm",
							MountPath: "/dev/shm",
						}},
					}},
				},
			},
		})
}

func TestGetLWSPodRequests0Workers(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(lwscr0)
	assert.NoError(t, err)

	podRequests, err := GetLWSPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 1)

	assert.Equal(t, podRequests[0].Replicas, int32(2))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)

	assert.ElementsMatch(
		t,
		podRequests,
		[]*PodRequest{
			{
				Name:     "LeaderWorkerSet-leader:sglang:",
				Labels:   map[string]string{"role": "leader"},
				Replicas: 2,
				PodSpec: &corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: "dshm",
						VolumeSource: corev1.VolumeSource{
							EmptyDir: &corev1.EmptyDirVolumeSource{
								Medium: corev1.StorageMediumMemory,
							},
						},
					}},
					Containers: []corev1.Container{{
						Name:  "sglang-leader",
						Image: "lmsysorg/sglang:latest",
						Command: []string{
							"python3",
							"-m", "sglang.launch_server",
							"--model-path", "meta-llama/Meta-Llama-3.1-8B-Instruct",
							"--tp", "2",
							"--dist-init-addr", "$(LWS_LEADER_ADDRESS):20000",
							"--nnodes", "$(LWS_GROUP_SIZE)",
							"--node-rank", "$(LWS_WORKER_INDEX)",
							"--trust-remote-code",
							"--host", "0.0.0.0",
							"--port", "40000",
						},
						Ports: []corev1.ContainerPort{{
							ContainerPort: 40000,
						}},
						Env: []corev1.EnvVar{{
							Name:  "HF_TOKEN",
							Value: "$HF_TOKEN",
						}},
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								"nvidia.com/gpu": resource.MustParse("1"),
							},
						},
						VolumeMounts: []corev1.VolumeMount{{
							Name:      "dshm",
							MountPath: "/dev/shm",
						}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								TCPSocket: &corev1.TCPSocketAction{
									Port: intstr.FromInt(40000),
								},
							},
							InitialDelaySeconds: 15,
							PeriodSeconds:       10,
						},
					}},
				},
			},
		})
}

func TestGetKServePodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(kservecr)
	assert.NoError(t, err)

	podRequests, err := GetKServePodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 1)

	assert.Equal(t, podRequests[0].Replicas, int32(1))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)

	assert.ElementsMatch(
		t,
		podRequests,
		[]*PodRequest{
			{
				Name:     "InferenceService-predictor:qwen-llm:kserve-test",
				Replicas: 1,
				PodSpec: &corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Args: []string{"--model_name=qwen"},
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("2"),
									corev1.ResourceMemory: resource.MustParse("6Gi"),
									"nvidia.com/gpu":      resource.MustParse("1"),
								},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("1"),
									corev1.ResourceMemory: resource.MustParse("4Gi"),
									"nvidia.com/gpu":      resource.MustParse("1"),
								},
							},
						},
					},
				},
			},
		})
}

func TestGetKServeTransPodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(kservecrtrans)
	assert.NoError(t, err)

	podRequests, err := GetKServePodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 2)

	assert.Equal(t, podRequests[0].Name, "InferenceService-predictor:sklearn-iris-transformer:kserve-test")
	assert.Equal(t, podRequests[0].Replicas, int32(1))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)

	assert.Equal(t, podRequests[1].Name, "InferenceService-transformer:sklearn-iris-transformer:kserve-test")
	assert.Equal(t, podRequests[1].Replicas, int32(1))
	assert.Equal(t, len(podRequests[1].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[1], &PodRequest{
		Name:     "InferenceService-transformer:sklearn-iris-transformer:kserve-test",
		Replicas: 1,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "transformer-container",
					Image: "kserve/image-transformer:latest",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("100m"),
							corev1.ResourceMemory: resource.MustParse("512Mi"),
						},
					},
				},
			},
		},
	})
}

func TestGetPyTorchJobMnistPodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(pytorchmnist)
	assert.NoError(t, err)

	podRequests, err := GetPyTorchJobPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 2)

	assert.Equal(t, podRequests[0].Name, "PyTorchJob-master:pytorch-dist-mnist-gloo:")
	assert.Equal(t, podRequests[0].Replicas, int32(1))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[0], &PodRequest{
		Name:     "PyTorchJob-master:pytorch-dist-mnist-gloo:",
		Replicas: 1,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:            "pytorch",
					Image:           "kubeflow/pytorch-dist-mnist:v1-8e41c03",
					ImagePullPolicy: "IfNotPresent",
					Args:            []string{"--epochs=2", "--backend=gloo"},
				},
			},
		},
	})

	assert.Equal(t, podRequests[1].Name, "PyTorchJob-worker:pytorch-dist-mnist-gloo:")
	assert.Equal(t, podRequests[1].Replicas, int32(2))
	assert.Equal(t, len(podRequests[1].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[1], &PodRequest{
		Name:     "PyTorchJob-worker:pytorch-dist-mnist-gloo:",
		Replicas: 2,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:            "pytorch",
					Image:           "kubeflow/pytorch-dist-mnist:v1-8e41c03",
					ImagePullPolicy: "IfNotPresent",
					Args:            []string{"--epochs=2", "--backend=gloo"},
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("2"),
							corev1.ResourceMemory: resource.MustParse("2Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
					},
				},
			},
		},
	})
}

func TestGetJobSetTrainPodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(jobsettrain)
	assert.NoError(t, err)

	podRequests, err := GetJobSetPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 1)

	assert.Equal(t, podRequests[0].Name, "JobSet:pytorch/workers:")
	assert.Equal(t, podRequests[0].Replicas, int32(4))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[0], &PodRequest{
		Name:     "JobSet:pytorch/workers:",
		Replicas: 4,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "pytorch",
					Image: "gcr.io/k8s-staging-jobset/pytorch-resnet:latest",
					Command: []string{
						"bash",
						"-xc",
						"torchrun --nproc_per_node=1 --master_addr=$MASTER_ADDR --master_port=$MASTER_PORT resnet.py --backend=gloo\n",
					},
					Env: []corev1.EnvVar{
						{Name: "MASTER_ADDR", Value: "pytorch-workers-0-0.pytorch"},
						{Name: "MASTER_PORT", Value: "3389"},
					},
					Ports: []corev1.ContainerPort{
						{ContainerPort: 3389},
					},
				},
			},
		},
	})
}

func TestGetJobSetMultiplePodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(jobsetmultiple)
	assert.NoError(t, err)

	podRequests, err := GetJobSetPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 2)

	assert.Equal(t, podRequests[1].Name, "JobSet:sleep-job-set/workers:")
	assert.Equal(t, podRequests[1].Replicas, int32(1))
	assert.Equal(t, len(podRequests[1].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[1], &PodRequest{
		Name:     "JobSet:sleep-job-set/workers:",
		Replicas: 1,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "sleep",
					Image: "busybox",
					Command: []string{
						"sleep",
					},
					Args: []string{
						"100s",
					},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("200Mi"),
						},
					},
				},
			},
		},
	})

	assert.Equal(t, podRequests[0].Name, "JobSet:sleep-job-set/driver:")
	assert.Equal(t, podRequests[0].Replicas, int32(1))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[0], &PodRequest{
		Name:     "JobSet:sleep-job-set/driver:",
		Replicas: 1,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name:  "sleep",
					Image: "busybox",
					Command: []string{
						"sleep",
					},
					Args: []string{
						"100s",
					},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("2"),
							corev1.ResourceMemory: resource.MustParse("200Mi"),
						},
					},
				},
			},
		},
	})
}

func TestGetMilvusProdPodRequests(t *testing.T) {
	unstructObj, err := getUnstructuredFromYAML(milvuscrprod)
	assert.NoError(t, err)

	podRequests, err := GetMilvusPodRequests(context.Background(), unstructObj)
	assert.NoError(t, err)
	assert.Equal(t, len(podRequests), 2)

	assert.Equal(t, podRequests[0].Name, "Milvus:my-milvus-cluster/datanode:")
	assert.Equal(t, podRequests[0].Replicas, int32(2))
	assert.Equal(t, len(podRequests[0].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[0], &PodRequest{
		Name:     "Milvus:my-milvus-cluster/datanode:",
		Replicas: 2,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("4Gi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("2"),
							corev1.ResourceMemory: resource.MustParse("8Gi"),
						},
					},
				},
			},
		},
	})

	assert.Equal(t, podRequests[1].Name, "Milvus:my-milvus-cluster/querynode:")
	assert.Equal(t, podRequests[1].Replicas, int32(3))
	assert.Equal(t, len(podRequests[1].PodSpec.Containers), 1)
	assert.Equal(t, podRequests[1], &PodRequest{
		Name:     "Milvus:my-milvus-cluster/querynode:",
		Replicas: 3,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("2"),
							corev1.ResourceMemory: resource.MustParse("8Gi"),
						},
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("4"),
							corev1.ResourceMemory: resource.MustParse("16Gi"),
						},
					},
				},
			},
		},
	})
}

// TestComponentPodRequestNamesUniqueAcrossObjects checks that objects of the same kind in the same namespace with
// components of the same name (Dynamo services, JobSet replicated jobs, Milvus components) get distinct pod request
// names, so their replicas are not merged when placed together.
func TestComponentPodRequestNamesUniqueAcrossObjects(t *testing.T) {
	for _, tc := range []struct {
		kind      string
		yaml      []byte
		getter    func(context.Context, *unstructured.Unstructured) ([]*PodRequest, error)
		component string
	}{
		{DynamoGraphDeploymentKind, dgdcr, GetDGDPodRequests, "Frontend"},
		{JobSetKind, jobsettrain, GetJobSetPodRequests, "workers"},
		{MilvusKind, milvuscrprod, GetMilvusPodRequests, "datanode"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			names := make(map[string]string)
			for _, objName := range []string{"obj-a", "obj-b"} {
				obj, err := getUnstructuredFromYAML(tc.yaml)
				require.NoError(t, err)
				obj.SetName(objName)
				obj.SetNamespace("team-a")
				podRequests, err := tc.getter(context.Background(), obj)
				require.NoError(t, err)
				require.NotEmpty(t, podRequests)
				for _, podRequest := range podRequests {
					assert.NotContains(t, names, podRequest.Name, "pod request name of %s shared with %s",
						objName, names[podRequest.Name])
					names[podRequest.Name] = objName
				}
			}
			assert.Contains(t, names, tc.kind+":obj-a/"+tc.component+":team-a")
			assert.Contains(t, names, tc.kind+":obj-b/"+tc.component+":team-a")
		})
	}
}
