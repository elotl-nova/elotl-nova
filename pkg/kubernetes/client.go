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
	"flag"
	"fmt"
	"strconv"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func createKubeCfg(kubeConfig string) (cfg *rest.Config, err error) {
	if kubeConfig != "" {
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeConfig)
		if err != nil {
			err = fmt.Errorf("unable to build k8s client from config file %s. Error: %v", kubeConfig, err)
			return
		}
	} else {
		cfg, err = rest.InClusterConfig()
		if err != nil {
			err = fmt.Errorf("unable to get incluster kubeconfig: %s", err)
			return
		}
	}
	return
}

func CreateKubeClient(kubeConfig string) (client *kubernetes.Clientset, err error) {
	cfg, err := createKubeCfg(kubeConfig)
	if err != nil {
		return
	}
	return kubernetes.NewForConfig(cfg)
}

func GetKubernetesServerVersion(client kubernetes.Interface) (string, error) {
	versionInfo, err := client.Discovery().ServerVersion()
	if err != nil {
		return "", err
	}

	kubernetesVersion := ""
	if len(versionInfo.Major) > 0 && len(versionInfo.Minor) > 0 {
		kubernetesVersion = fmt.Sprintf("%s.%s", versionInfo.Major, versionInfo.Minor)
	}
	kubernetesVersion = strings.ReplaceAll(kubernetesVersion, "+", "")
	return kubernetesVersion, nil
}

// DefaultKubeAPIQPS and DefaultKubeAPIBurst are the default rate limits applied
// to Kubernetes API clients when no explicit override is provided. They are
// tuned above the upstream controller-runtime defaults (20 QPS, 30 burst) to
// accommodate Nova's multi-cluster reconciliation load.
const (
	DefaultKubeAPIQPS   = 40
	DefaultKubeAPIBurst = 60
)

// ApplyQPSBurst sets the QPS and burst rate limits on a rest.Config. When qps
// is greater than zero both fields are set; otherwise the config is returned
// unchanged so callers can fall back to values already loaded from kubeconfig
// or controller-runtime defaults.
func ApplyQPSBurst(config *rest.Config, qps float32, burst int) {
	if qps > 0 {
		config.QPS = qps
		config.Burst = burst
	}
}

// Float32Value implements flag.Value for float32, since the standard flag
// package only provides Float64Var.
type Float32Value float32

func (f *Float32Value) Set(s string) error {
	v, err := strconv.ParseFloat(s, 32)
	if err != nil {
		return err
	}
	*f = Float32Value(v)
	return nil
}

func (f *Float32Value) String() string {
	return strconv.FormatFloat(float64(*f), 'g', -1, 32)
}

// Float32Var registers a float32 flag on the given FlagSet, setting
// the default before registration so flag.PrintDefaults reports it
// correctly.
func Float32Var(
	fs *flag.FlagSet, p *float32, name string,
	value float32, usage string,
) {
	*p = value
	fs.Var((*Float32Value)(p), name, usage)
}

// NewClientAndConfigWithRateLimits creates a controller-runtime client
// and rest.Config from the given kubeconfig path, applying the provided
// QPS and burst rate limits to the config before the client is created so
// that all clients derived from the config (including the returned
// client.Client) share the same rate limiter.
func NewClientAndConfigWithRateLimits(
	kubeConfig string, qps float32, burst int,
) (client.Client, *rest.Config, error) {
	config, err := clientcmd.BuildConfigFromFlags("", kubeConfig)
	if err != nil {
		return nil, nil, err
	}

	ApplyQPSBurst(config, qps, burst)

	k8sClient, err := client.New(config, client.Options{})
	if err != nil {
		return nil, nil, err
	}

	return k8sClient, config, err
}

// NewClientAndConfig creates a controller-runtime client and rest.Config
// from the given kubeconfig path, applying DefaultKubeAPIQPS and
// DefaultKubeAPIBurst.
func NewClientAndConfig(
	kubeConfig string,
) (client.Client, *rest.Config, error) {
	return NewClientAndConfigWithRateLimits(
		kubeConfig, DefaultKubeAPIQPS, DefaultKubeAPIBurst,
	)
}
