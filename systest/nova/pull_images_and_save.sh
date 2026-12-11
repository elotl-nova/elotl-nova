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
testdata_dir="$REPO_ROOT/pkg/e2etest/nova/testdata"
images=$(grep -Rw "${testdata_dir}" -e 'image:' | awk '{print $3}' |  sort -n | grep -v "image:" | grep -v "my-awesome-cron-image" | grep -v "alert-analyzer/image" | grep -v "cpu-analyzer/image" | uniq | xargs)

echo "trying to pull and save images: ${images}"
imagesDir="/tmp/images-cache"
mkdir -p $imagesDir

for imageName in ${images}
do
    docker pull --platform=linux/amd64 "$imageName"
    imageTarName="$(echo "$imageName" | md5sum | awk '{print $1}').tar"
    echo "saving $imageName to $imagesDir/$imageTarName"
    docker save  -o "${imagesDir}/${imageTarName}" "${imageName}"
done
