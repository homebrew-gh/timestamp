#!/usr/bin/env bash
# Verify that package.json and StartOS current.ts share one version and that its git tag is new,
# then print `version=` and `tag=` for the release workflow.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

pkg="$(sed -n 's/^  "version": "\(.*\)",/\1/p' packages/start9/package.json | head -1)"
startos="$(sed -n "s/^ *version: '\([0-9.]*\):[0-9]*'.*/\1/p" packages/start9/startos/versions/current.ts | head -1)"
echo "package.json $pkg, StartOS $startos" >&2

if [[ -z "$startos" || "$pkg" != "$startos" ]]; then
  echo "::error::Versions differ: packages/start9/package.json ($pkg) vs startos/versions/current.ts ($startos)." >&2
  exit 1
fi
if git rev-parse -q --verify "refs/tags/v$startos" >/dev/null; then
  echo "::error::Tag v$startos already exists. Raise the version first." >&2
  exit 1
fi
echo "version=$startos"
echo "tag=v$startos"
