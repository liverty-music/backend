#!/usr/bin/env bash
# Fails when a manifest under k8s/ names an image without a digest. A tag such
# as `postgres:latest` or `postgres:18` runs whatever the registry or a node's
# cache holds under it; `latest` moved the Atlas dev databases to a PostgreSQL
# major production does not run. Renovate keeps the digests current (the
# kubernetes manager in renovate.json).
set -euo pipefail

cd "$(dirname "$0")/.."

# Every `image:` line, including those inside the patch strings of a
# kustomization.
images=$(grep -rnE '^[[:space:]]*(-[[:space:]]+)?image:[[:space:]]*[^[:space:]#]+' k8s --include='*.yaml' --include='*.yml')
unpinned=$(grep -vE '@sha256:[0-9a-f]{64}' <<<"$images" || true)

if [ -n "$unpinned" ]; then
  echo "FAIL: image without a digest (write it as name:tag@sha256:...):" >&2
  echo "$unpinned" >&2
  exit 1
fi

echo "OK: every image under k8s/ is pinned by digest."
