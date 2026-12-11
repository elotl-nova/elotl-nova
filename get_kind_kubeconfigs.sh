# Copyright The Nova Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0

mkdir -p /tmp/kind-kubeconfigs         
KUBECONFIG_FILES=""        

for c in $(kind get clusters); do
  file="/tmp/kind-kubeconfigs/${c}.yaml"
  kind get kubeconfig --name "$c" > "$file"
  KUBECONFIG_FILES="$KUBECONFIG_FILES:$file"
done

# Include your existing kubeconfig
export KUBECONFIG="${KUBECONFIG_FILES#:}:$HOME/.kube/config"

# Merge and flatten
kubectl config view --flatten > ~/.kube/config