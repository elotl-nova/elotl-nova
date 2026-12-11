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


# Bump the pinned Docker base images (tag + digest) in Dockerfile.nova-scheduler
# and Dockerfile.nova-agent, editing the files in place in this working tree.
#
# Renovate runs (via its Docker image) in local-platform mode -- read-only, no
# token, no branches/PRs -- to look up available updates according to
# renovate.json; this script then applies them. Review the result with
# `git diff` and commit as usual.
#
# Usage: scripts/bump-base-images.sh [--dry-run] [--patch-only]
#   --dry-run     print the proposed updates without editing any files
#   --patch-only  skip minor/major updates (e.g. golang 1.26.x -> 1.27.x);
#                 still takes patch bumps and refreshed digests
#
# Requires: docker, jq, perl.
# Set RENOVATE_IMAGE to override the Renovate image used
# (default: ghcr.io/renovatebot/renovate:latest).

set -o errexit
set -o nounset
set -o pipefail

DRY_RUN=false
PATCH_ONLY=false
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --patch-only) PATCH_ONLY=true ;;
    -h|--help) sed -n '3,19p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $arg" >&2; exit 1 ;;
  esac
done

RENOVATE_IMAGE=${RENOVATE_IMAGE:-ghcr.io/renovatebot/renovate:latest}

for tool in docker jq perl; do
  command -v "$tool" >/dev/null || { echo "missing required tool: $tool" >&2; exit 1; }
done

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "${REPO_ROOT}"

LOG=$(mktemp)
ERR=$(mktemp)
trap 'rm -f "$LOG" "$ERR"' EXIT

echo "looking up base image updates with ${RENOVATE_IMAGE} (local mode) ..."
if ! docker run --rm -v "${REPO_ROOT}:/usr/src/app:ro" -w /usr/src/app \
    --pull=always -e LOG_LEVEL=debug -e LOG_FORMAT=json \
    "${RENOVATE_IMAGE}" --platform=local >"$LOG" 2>"$ERR"; then
  echo "renovate failed:" >&2
  cat "$ERR" >&2
  jq -r 'select(.level >= 40) | .msg + " " + ((.err.message // "") | tostring)' "$LOG" >&2 || cat "$LOG" >&2
  exit 1
fi

# For each dependency, choose one update: the largest version bump Renovate
# offers (major > minor > patch), falling back to a digest refresh.
# Emits: <file> TAB <depName> TAB <updateType> TAB <old ref> TAB <new ref>
if [ "$PATCH_ONLY" = true ]; then
  ALLOWED='["patch","digest","pinDigest"]'
else
  ALLOWED='["major","minor","patch","digest","pinDigest"]'
fi
UPDATES=$(jq -r --argjson allowed "$ALLOWED" '
  select(.msg == "packageFiles with updates")
  | .config.dockerfile[]? as $pf
  | $pf.deps[]
  | select(.skipReason == null)
  | . as $dep
  | [.updates[]? | select(.updateType as $t | $allowed | index($t))]
  | sort_by(.updateType as $t | $allowed | index($t))
  | first // empty
  | [$pf.packageFile, $dep.depName, .updateType, $dep.replaceString,
     "\($dep.depName):\(.newValue)@\(.newDigest)"]
  | @tsv' "$LOG")

if [ -z "$UPDATES" ]; then
  echo "all base images are up to date."
  exit 0
fi

while IFS=$'\t' read -r file dep type old new; do
  printf '%-26s %-8s %s\n    -> %s\n' "$file" "$type" "$old" "$new"
  if [ "$DRY_RUN" = false ]; then
    OLD="$old" NEW="$new" perl -pi -e 's/\Q$ENV{OLD}\E/$ENV{NEW}/g' "$file"
  fi
done <<<"$UPDATES"

if [ "$DRY_RUN" = true ]; then
  echo "dry run: no files changed."
else
  echo
  git diff --stat -- Dockerfile.nova-scheduler Dockerfile.nova-agent
  if grep -q '^golang' <<<"$(cut -f2 <<<"$UPDATES")"; then
    echo "note: golang image changed; check it is compatible with the go/toolchain version in go.mod and Makefile GOTOOLCHAIN."
  fi
fi
