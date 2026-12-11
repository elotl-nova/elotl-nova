#!/usr/bin/env bash
#
# Usage: raise_inotify_limits.sh
#
# Ensures the host's inotify limits are large enough to run the three kind
# clusters (cp, workload-1, workload-2) used by the e2e/tutorial/JIT suites.
#
# Kind node containers run as host root, so all clusters share the host-wide
# per-user inotify limits. When fs.inotify.max_user_instances is too low (the
# kernel default is 128, and newer GitHub runner images such as ubuntu-26.04
# no longer raise it), the first cluster comes up fine but kube-proxy in later
# clusters dies with "too many open files". Without ClusterIP routing, MetalLB's
# controller/speaker can't reach the API server and never become Ready.
# See https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files
#
# The sysctls are global and need root; we try `sudo -n` first and fall back to
# a privileged container (using the kind node image) for docker-group users.

set -euo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
# shellcheck source=k8s-versions.env
source "${REPO_ROOT}/k8s-versions.env"
node_image="kindest/node:${NOVA_E2E_K8S_VERSION:-${K8S_VERSION}}"

required_instances="${NOVA_INOTIFY_MAX_USER_INSTANCES:-1024}"
required_watches="${NOVA_INOTIFY_MAX_USER_WATCHES:-1048576}"

current_instances=$(cat /proc/sys/fs/inotify/max_user_instances 2>/dev/null || echo "")
current_watches=$(cat /proc/sys/fs/inotify/max_user_watches 2>/dev/null || echo "")

if [[ -z "$current_instances" || -z "$current_watches" ]]; then
    # Not Linux (e.g. Docker Desktop on macOS): limits live in the Docker VM.
    echo "--- inotify limits not readable on this host; skipping"
    exit 0
fi

echo "--- inotify limits: max_user_instances=${current_instances} max_user_watches=${current_watches}"

cmds=()
if [[ "$current_instances" -lt "$required_instances" ]]; then
    cmds+=("echo ${required_instances} > /proc/sys/fs/inotify/max_user_instances")
fi
if [[ "$current_watches" -lt "$required_watches" ]]; then
    cmds+=("echo ${required_watches} > /proc/sys/fs/inotify/max_user_watches")
fi

if [[ ${#cmds[@]} -eq 0 ]]; then
    exit 0
fi

script=$(IFS=';'; echo "${cmds[*]}")
echo "--- raising inotify limits to max_user_instances>=${required_instances} max_user_watches>=${required_watches}"
if sudo -n true 2>/dev/null; then
    sudo sh -c "$script"
else
    docker run --rm --privileged --entrypoint sh "$node_image" -c "$script" ||
        { echo "Error: cannot raise inotify limits (no passwordless sudo and privileged docker run failed)." >&2; exit 1; }
fi
echo "--- inotify limits now: max_user_instances=$(cat /proc/sys/fs/inotify/max_user_instances) max_user_watches=$(cat /proc/sys/fs/inotify/max_user_watches)"
