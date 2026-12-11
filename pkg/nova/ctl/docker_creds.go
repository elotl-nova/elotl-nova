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

// DockerUsername and DockerPassword are the registry credentials used to
// create the image pull secret. They are not stored in the source tree: they
// are injected at build time via
//
//	-ldflags "-X github.com/elotl-nova/elotl-nova/pkg/nova/ctl.DockerUsername=... -X github.com/elotl-nova/elotl-nova/pkg/nova/ctl.DockerPassword=..."
//
// (see NOVA_CTL_LDFLAGS in the Makefile). When unset, no pull secret is created.
var (
	DockerUsername string
	DockerPassword string
)

func GetDockerCredentials() (create bool, username, password string) {
	if DockerUsername == "" || DockerPassword == "" {
		return false, "", ""
	}
	return true, DockerUsername, DockerPassword
}
