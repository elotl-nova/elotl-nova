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


set -e

REPO_ROOT=$(git rev-parse --show-toplevel)
images=$("${REPO_ROOT}/systest/nova/list_test_images.sh" | xargs)

echo "trying to load images: ${images}"
imagesDir="/tmp/images-cache"

# Best effort, like pull_images_and_save.sh: an image that wasn't cached (or doesn't
# load) is skipped; the test clusters pull it themselves when a test needs it.
for imageName in ${images}
do
    imageTarName="$(echo "$imageName" | md5sum | awk '{print $1}').tar"
    if [ ! -f "${imagesDir}/${imageTarName}" ]; then
        echo "WARNING: $imageName is not in the cache; skipping it" >&2
        continue
    fi
    echo "loading $imageName from $imagesDir/$imageTarName"
    docker load -i "${imagesDir}/${imageTarName}" || echo "WARNING: could not load $imageName; skipping it" >&2
done
