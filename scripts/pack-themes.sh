#!/usr/bin/env bash
set -euo pipefail

OUT_DIR="${1:-./dist/themes}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
THEMES_DIR="${REPO_ROOT}/themes"

mkdir -p "${OUT_DIR}"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

MANIFEST_TMP="$(mktemp)"
trap 'rm -f "${MANIFEST_TMP}"' EXIT

for dir in "${THEMES_DIR}"/*/; do
  [ -d "${dir}" ] || continue
  [ -f "${dir}theme.json" ] || continue

  # Read fields cleanly using python3 to preserve spaces in name/description.
  meta="$(python3 -c '
import json, sys
with open(sys.argv[1], "r", encoding="utf-8") as f:
    m = json.load(f)
print(json.dumps({
    "id": str(m.get("id", "")).strip(),
    "name": str(m.get("name", "")).strip(),
    "version": str(m.get("version", "")).strip(),
    "description": str(m.get("description", "")).strip(),
}))
' "${dir}theme.json")"

  id="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["id"])' "${meta}")"
  version="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["version"])' "${meta}")"
  if [ -z "${id}" ] || [ -z "${version}" ]; then
    echo "error: ${dir}theme.json missing id or version" >&2
    exit 1
  fi

  zip_name="timestamp-theme-${id}-${version}.zip"
  zip_path="${OUT_DIR}/${zip_name}"
  rm -f "${zip_path}"

  # Zip from inside the theme folder so theme.json sits at the archive root,
  # matching validateThemeZipPackage in internal/api/handlers_themes.go.
  (
    cd "${dir}"
    find . -type f ! -path '*/.*' ! -name '.*' -print | sort | zip -q -@ "${zip_path}"
  )

  sha="$(sha256sum "${zip_path}" | awk '{print $1}')"
  bundled="false"
  case "${id}" in
    nightglass|festival|chamber|heirloom) bundled="true" ;;
  esac

  python3 -c '
import json, sys
m = json.loads(sys.argv[1])
m["bundled"] = (sys.argv[2] == "true")
m["file"] = sys.argv[3]
m["sha256"] = sys.argv[4]
print(json.dumps(m))
' "${meta}" "${bundled}" "${zip_name}" "${sha}" >> "${MANIFEST_TMP}"

  echo "packed ${zip_name} (sha256: ${sha:0:12}...)"
done

python3 -c '
import json, sys
items = []
with open(sys.argv[1], "r", encoding="utf-8") as f:
    for line in f:
        line = line.strip()
        if line:
            items.append(json.loads(line))
items.sort(key=lambda x: x["id"])
with open(sys.argv[2], "w", encoding="utf-8") as f:
    json.dump({"themes": items}, f, indent=2)
    f.write("\n")
' "${MANIFEST_TMP}" "${OUT_DIR}/themes-manifest.json"

echo "wrote ${OUT_DIR}/themes-manifest.json"
