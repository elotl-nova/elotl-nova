#!/usr/bin/env bash
# Scan the repository's files for secrets with gitleaks, using the same pinned
# image as CI. Scans tracked files plus new untracked (non-ignored) files as they
# are in the working tree; gitignored files (local kubeconfigs, binaries) and
# git history are not scanned. Extra arguments are passed to `gitleaks dir`.
# Allowlists live in .gitleaks.toml.
set -euo pipefail

GITLEAKS_IMAGE="${GITLEAKS_IMAGE:-ghcr.io/gitleaks/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f}"

root="$(git rev-parse --show-toplevel)"
cd "$root"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# Copy the files to scan into a clean directory, skipping tracked files that
# have been deleted from the working tree.
git ls-files -z --cached --others --exclude-standard \
  | while IFS= read -r -d '' f; do
      if [ -e "$f" ]; then printf '%s\0' "$f"; fi
    done \
  | tar --null -T - -cf - \
  | tar -xf - -C "$tmp"

docker run --rm -v "$tmp:/scan:ro" "$GITLEAKS_IMAGE" \
  dir /scan --config /scan/.gitleaks.toml --redact --no-banner "$@"
