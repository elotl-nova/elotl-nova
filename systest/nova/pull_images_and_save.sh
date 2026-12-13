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

echo "trying to pull and save images: ${images}"
imagesDir="/tmp/images-cache"
mkdir -p $imagesDir

# Best effort: an image that can't be pulled or saved is reported and skipped, so one
# image removed from its registry doesn't stop the others from being cached. The test
# clusters pull any missing image themselves when a test needs it.
failed=()
for imageName in ${images}
do
    imageTarName="$(echo "$imageName" | md5sum | awk '{print $1}').tar"
    if ! docker pull --platform=linux/amd64 "$imageName"; then
        echo "WARNING: could not pull $imageName; not caching it" >&2
        failed+=("$imageName")
        continue
    fi
    echo "saving $imageName to $imagesDir/$imageTarName"
    if ! docker save -o "${imagesDir}/${imageTarName}" "${imageName}"; then
        echo "WARNING: could not save $imageName; not caching it" >&2
        rm -f "${imagesDir}/${imageTarName}"
        failed+=("$imageName")
    fi
done

if [ "${#failed[@]}" -gt 0 ]; then
    echo "WARNING: ${#failed[@]} image(s) not cached: ${failed[*]}" >&2
fi
