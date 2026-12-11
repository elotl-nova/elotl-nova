#!/usr/bin/env bash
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


REPO_ROOT=$(git rev-parse --show-toplevel)

# Detect host architecture and set the target Docker platform accordingly.
_arch=$(uname -m)
case "$_arch" in
	x86_64)  DOCKER_PLATFORM="linux/amd64" ;;
	aarch64) DOCKER_PLATFORM="linux/arm64" ;;
	*)       DOCKER_PLATFORM="linux/$_arch" ;;
esac

docker_pull() {
	docker pull --platform "$DOCKER_PLATFORM" "$@"
}

testdata_dir="$REPO_ROOT/pkg/e2etest/nova/testdata"
images=$(
	grep -Rw "${testdata_dir}" -e 'image:' |
		awk '{print $3}' |
		sort -n |
		grep -v "image:" |
		grep -v "my-awesome-cron-image" |
		grep -v "alert-analyzer/image" |
		grep -v "cpu-analyzer/image" |
		uniq |
		xargs
)

echo "Trying to pre-load images: ${images}"

images_cp=()
images_wl1=()
images_wl2=()

for imageName in ${images}; do
	docker_pull "$imageName" &

	images_wl1+=("$imageName")

	if [[ "$imageName" == "yugabytedb/yugabyte:2.15.3.2-b1" ]]; then
		echo "skipping ${imageName} for kind-workload-2"
		continue
	fi

	if [[ "$imageName" == gcr.io/knative-releases/knative.dev/* ]]; then
		echo "skipping ${imageName} for kind-workload-2"
		continue
	fi

	images_wl2+=("$imageName")
done

# kuberay-operator runs on the control-plane cluster
docker_pull "quay.io/kuberay/operator:v1.5.1" &
images_cp+=("quay.io/kuberay/operator:v1.5.1")

# ray cluster pods are scheduled onto workload clusters by Nova
docker_pull "rayproject/ray:2.46.0" &
images_wl1+=("rayproject/ray:2.46.0")
images_wl2+=("rayproject/ray:2.46.0")

wait

load_docker_images() {
	local name="$1"
	shift
	"$(git rev-parse --show-toplevel)/try-nova-public-dir/scripts/kind_load_image.sh" "$name" "$@" &&
		printf "images loaded in %s\n" "$name" >/dev/stderr
}

load_docker_images 'cp' "${images_cp[@]}" &
load_docker_images 'workload-1' "${images_wl1[@]}" &
load_docker_images 'workload-2' "${images_wl2[@]}" &

wait
