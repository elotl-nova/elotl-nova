#!/bin/sh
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


set -e

readonly imagetag="$1"; shift
readonly app="$1"; shift
# The image name comes from the Makefile (NOVA_IMAGE_REGISTRY), as make image-nova-$app builds it.
repoVar="NOVA_$(echo "$app" | tr '[:lower:]' '[:upper:]')_REPO"
imageRepo="$(make -s --no-print-directory -C "$(git rev-parse --show-toplevel)" "print-$repoVar")"
readonly imageName="$imageRepo:$imagetag"

env NOVA_VERSION=$imagetag make "image-nova-$app"
for target in $@
do
    "$(git rev-parse --show-toplevel)/try-nova-public-dir/scripts/kind_load_image.sh" "$target" "$imageName" && echo "$imageName loaded in $target" > /dev/stderr
done
