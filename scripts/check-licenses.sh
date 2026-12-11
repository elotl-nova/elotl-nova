#!/usr/bin/env bash
# Check the licenses of Go dependencies compiled into Nova's binaries.
#
# 1. Fails if any dependency has a license that go-licenses classifies as
#    forbidden, restricted (e.g. GPL/LGPL) or unknown. Reciprocal licenses
#    (e.g. MPL-2.0) are allowed.
# 2. Fails if NOTICE is out of sync: every dependency module that ships a
#    NOTICE file must be listed under a "--- <module> ---" heading in NOTICE
#    (several modules may share one heading, separated by commas), and every
#    module listed there must still be such a dependency.
#
# Usage: ./scripts/check-licenses.sh   (or: make check-licenses)
set -euo pipefail

GO_LICENSES_VERSION="${GO_LICENSES_VERSION:-v2.0.1}"
PACKAGES="./cmd/nova/scheduler ./cmd/nova/agent ./cmd/nova/cli ./cmd/host-execute"

cd "$(git rev-parse --show-toplevel)"

# pkg/nova/ctl embeds the Helm chart bundles; without them the packages don't load
# and go-licenses can silently skip them.
for bundle in pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz; do
	if [ ! -f "$bundle" ]; then
		echo "FAIL: $bundle is missing; run 'make check-licenses', which builds it first." >&2
		exit 1
	fi
done

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "--- checking dependency license types (go-licenses ${GO_LICENSES_VERSION})"
# go-licenses prints a warning for every non-Go file (assembly, C) it sees; keep
# its output only if the check fails.
# shellcheck disable=SC2086
if ! go run "github.com/google/go-licenses/v2@${GO_LICENSES_VERSION}" check $PACKAGES \
	--disallowed_types=forbidden,restricted,unknown >"$tmp/go-licenses.log" 2>&1; then
	grep -v 'contains non-Go code' "$tmp/go-licenses.log" >&2 || true
	echo "FAIL: a dependency has a forbidden, restricted or unknown license (see above)." >&2
	exit 1
fi
echo "OK: all dependency licenses are allowed."

echo "--- checking NOTICE covers dependencies that ship a NOTICE file"
# shellcheck disable=SC2086
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' $PACKAGES |
	sort -u >"$tmp/modules"

: >"$tmp/need"
while read -r mod dir; do
	if [ -z "$dir" ]; then continue; fi
	for f in "$dir/NOTICE" "$dir/NOTICE.txt" "$dir/NOTICE.md"; do
		if [ -f "$f" ]; then
			echo "$mod" >>"$tmp/need"
			break
		fi
	done
done <"$tmp/modules"
sort -u -o "$tmp/need" "$tmp/need"

sed -n 's/^--- \(.*\) ---$/\1/p' NOTICE | tr ',' '\n' | sed 's/^ *//;s/ *$//' | sort -u >"$tmp/listed"

missing="$(comm -23 "$tmp/need" "$tmp/listed")"
stale="$(comm -13 "$tmp/need" "$tmp/listed")"
if [ -n "$missing" ] || [ -n "$stale" ]; then
	if [ -n "$missing" ]; then
		echo "FAIL: these dependencies ship a NOTICE file that is not reproduced in NOTICE:" >&2
		echo "$missing" | sed 's/^/  /' >&2
		echo "Add a '--- <module> ---' section with the module's NOTICE text." >&2
	fi
	if [ -n "$stale" ]; then
		echo "FAIL: NOTICE lists modules that are no longer dependencies with a NOTICE file:" >&2
		echo "$stale" | sed 's/^/  /' >&2
		echo "Remove their sections from NOTICE." >&2
	fi
	exit 1
fi
echo "OK: NOTICE lists all $(wc -l <"$tmp/need" | tr -d ' ') dependencies that ship a NOTICE file."
