#!/usr/bin/env bash
# Compile the static TimeStamp Go binary on the host and stage a runtime image context.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
IMAGE="$(cd "$(dirname "${BASH_SOURCE[0]}")/../image" && pwd)"
OUT="$ROOT/packages/start9/.pack"

GOARCH_ARG="${1:-}"
if [[ -z "$GOARCH_ARG" ]]; then
  case "$(uname -m)" in
    x86_64|amd64) GOARCH_ARG="amd64" ;;
    aarch64|arm64) GOARCH_ARG="arm64" ;;
    *) echo "Unsupported host arch: $(uname -m)" >&2; exit 1 ;;
  esac
fi

if [[ -n "${VERSION:-}" ]]; then
  BIN_VERSION="$VERSION"
else
  VER="$(sed -n "s/^ *version: '\([0-9.]*\):[0-9]*'.*/\1/p" "$ROOT/packages/start9/startos/versions/current.ts" | head -1)"
  BIN_VERSION="v${VER:-0.1.0}"
fi

rm -rf "$OUT"
mkdir -p "$OUT"

echo ">> go build linux/${GOARCH_ARG} (${BIN_VERSION})"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH_ARG" \
  go build -trimpath -ldflags "-s -w -X main.version=${BIN_VERSION}" \
  -o "$OUT/timestamp" ./cmd/timestamp)

cp "$IMAGE/entrypoint.sh" "$OUT/entrypoint.sh"
cp "$IMAGE/Dockerfile.runtime" "$OUT/Dockerfile"
chmod 755 "$OUT/timestamp" "$OUT/entrypoint.sh"
echo ">> wrote $OUT"
