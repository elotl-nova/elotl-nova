#!/usr/bin/env bash
# Scan a container image for known vulnerabilities with Grype: OS packages, Go
# binaries and Python packages.
#
# Usage: scripts/scan-image.sh IMAGE [SARIF_FILE]
#
# Lists vulnerabilities that have a fix, and prints how many don't. Exits
# with 10 if a fixable one is high or critical, and with another non-zero code if
# the scan failed or can't be trusted because the image's OS wasn't recognized.
# The third-party tools bundled in nova-scheduler (BUNDLED_TOOLS below) are listed
# but don't fail the scan: their fixes depend on upstream releases.
#
# IMAGE is anything Grype accepts; prefix it with "registry:" to scan a published
# image rather than a local one. Needs grype and jq.
set -euo pipefail

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
  echo "usage: $0 IMAGE [SARIF_FILE]" >&2
  exit 2
fi
image="$1"
sarif="${2:-}"
GRYPE="${GRYPE:-grype}"

# The OS of the final stage in the Dockerfiles. A scanner that mistakes it for
# another distribution can report a clean image, so a mismatch is an error.
EXPECTED_DISTRO="${EXPECTED_DISTRO:-alpine}"

# Where Dockerfile.nova-scheduler installs kubectl, eksctl, aws-iam-authenticator,
# the gcloud CLI and the Azure CLI. OS packages always count, wherever they are.
BUNDLED_TOOLS='^(/usr/local/bin/|/home/atlas/google-cloud-sdk/|/usr/lib/python3[^/]*/site-packages/)'

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

args=("$image" --only-fixed -o table -o "json=$tmp/scan.json")
if [ -n "$sarif" ]; then
  args+=(-o "sarif=$sarif")
fi

echo "Scanning $image"
"$GRYPE" "${args[@]}"

distro="$(jq -r '.distro.name // "unknown"' "$tmp/scan.json")"
version="$(jq -r '.distro.version // "unknown"' "$tmp/scan.json")"
if [ "$distro" != "$EXPECTED_DISTRO" ]; then
  echo "error: $image was scanned as '$distro $version', expected '$EXPECTED_DISTRO'; its OS package results can't be trusted" >&2
  exit 1
fi

# Prints "<blocking> <in bundled tools>", counting high and critical only.
counts="$(jq -r --arg tools "$BUNDLED_TOOLS" '
  [.matches[]
   | select(.vulnerability.severity == "High" or .vulnerability.severity == "Critical")
   | .artifact.type != "apk" and (.artifact.locations | length > 0 and all(.path | test($tools)))]
  | "\(map(select(not)) | length) \(map(select(.)) | length)"' "$tmp/scan.json")"
read -r blocking bundled <<<"$counts"

echo "OS: $distro $version"
jq -r '"Fixable: \(.matches | length), no fix yet: \(.ignoredMatches // [] | length)"' "$tmp/scan.json"
echo "Fixable high or critical: $blocking, plus $bundled in bundled tools (reported only)"
if [ "$blocking" -gt 0 ]; then
  echo "error: $image has $blocking fixable high or critical vulnerabilities outside the bundled tools" >&2
  exit 10
fi
