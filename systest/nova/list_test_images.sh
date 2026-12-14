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

# Prints the container images that the e2e test data refers to, one per line. Shared by
# pull_images_and_save.sh and load_cached_images.sh (the CI image cache) and
# preload_images.sh (preloading into Kind), so the three always agree.
#
# Left out:
# - names in the test data that aren't real images (my-awesome-cron-image, the
#   alert-analyzer and cpu-analyzer placeholders);
# - testdata/disaster-recovery/percona-minio: only TestPerconaDR uses it, and that test
#   is disabled. Its minio/minio image was removed from Docker Hub, so pulling it fails.
#   Remove the --exclude-dir when TestPerconaDR is re-enabled (with an image that exists).

REPO_ROOT=$(git rev-parse --show-toplevel)
testdata_dir="$REPO_ROOT/pkg/e2etest/nova/testdata"

grep -Rw --exclude-dir=percona-minio "${testdata_dir}" -e 'image:' |
	awk '{print $3}' |
	sort -n |
	grep -v "image:" |
	grep -v "my-awesome-cron-image" |
	grep -v "alert-analyzer/image" |
	grep -v "cpu-analyzer/image" |
	uniq
