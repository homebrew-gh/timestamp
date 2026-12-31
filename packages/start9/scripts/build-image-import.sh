#!/usr/bin/env bash
# Build a local runtime image from host-built artifacts.
# Avoids `docker buildx`, which start-cli uses for the manifest dockerBuild path.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../../.." && pwd)"
PACK="$ROOT/packages/start9/.pack"
IMAGE_TAG="${1:-start9/timestamp/main:local}"
GOARCH_ARG="${2:-}"

echo ">> building server artifact"
"$HERE/build-artifacts.sh" "$GOARCH_ARG"

run_docker() {
  "$HERE/docker.sh" "$@"
}

echo ">> docker build $IMAGE_TAG"
run_docker build --network=host -t "$IMAGE_TAG" "$PACK"
echo ">> built $IMAGE_TAG"
