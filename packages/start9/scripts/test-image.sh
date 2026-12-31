#!/usr/bin/env bash
# Run the package's image the way StartOS does, on made-up data: first account,
# multi-address login/write, CSRF rejection, built-in themes, backup/restore with
# sync_epoch rotation, permissions, reclaim, and check.
# Usage: test-image.sh [image]
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
IMAGE="${1:-start9/timestamp/main:local}"
NAME="timestamp-image-test-$$"
VOL="$NAME"
TMP="$(mktemp -d)"
PASSWORD="a made-up test password"
NEW_PASSWORD="a rotated test password"
PORT=18765
docker() { "$HERE/docker.sh" "$@"; }
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true; docker volume rm "$VOL" >/dev/null 2>&1 || true; rm -rf "$TMP"' EXIT

ok() { echo "ok    $1"; }
fail() { echo "FAIL  $1" >&2; docker logs --tail 30 "$NAME" >&2 2>/dev/null || true; exit 1; }
is() { [[ "$2" == "$3" ]] && ok "$1" || fail "$1: got '$2', want '$3'"; }

# The addresses a box has at once: .local, a LAN IP with a port, StartTunnel or a domain, Tor.
MAIN="https://box.local:49443"
OTHERS=("https://192.168.1.50:49443" "https://10.59.0.2:49443" "https://archive.example.com" "http://abcdefexample.onion")
ALSO="$(IFS=,; echo "${OTHERS[*]}")"
ENV=(
  -e TIMESTAMP_PUBLIC_URL="$MAIN"
  -e TIMESTAMP_ALSO_URLS="$ALSO"
  -e TIMESTAMP_TIMEZONE=America/New_York
  -e TIMESTAMP_TRUST_PROXY=true
  -e TIMESTAMP_TRUSTED_PROXIES="127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7"
)

run() { docker run --rm -i -v "$VOL:/data" "${ENV[@]}" "$IMAGE" "$@"; }
shell() { docker run --rm -v "$VOL:/data" "${ENV[@]}" --entrypoint /bin/sh "$IMAGE" -c "$1"; }
start() {
  docker run -d --name "$NAME" -v "$VOL:/data" -p "127.0.0.1:$PORT:8765" "${ENV[@]}" "$IMAGE" serve >/dev/null
  for _ in $(seq 60); do curl -fsS "http://127.0.0.1:$PORT/api/v1/health" >/dev/null 2>&1 && return; sleep 0.5; done
  fail "the server started"
}
stop() { docker stop -t 20 "$NAME" >/dev/null; docker rm "$NAME" >/dev/null; }
call() {
  local at="$1" method="$2" path="$3"; shift 3
  curl -sS -X "$method" -H "Origin: $at" -w '\n%{http_code}' "$@" "http://127.0.0.1:$PORT/api/v1$path" > "$TMP/out"
  code="$(tail -1 "$TMP/out")"; body="$(sed '$d' "$TMP/out")"
}
login() {
  local at="$1" pw="${2:-$PASSWORD}" status
  status="$(curl -sS -o /dev/null -D "$TMP/head" -w '%{http_code}' -H "Origin: $at" -H 'Content-Type: application/json' \
    -d "{\"username\":\"sam\",\"password\":\"$pw\",\"remember_device\":false}" "http://127.0.0.1:$PORT/api/v1/auth/login")"
  # Cookies are marked Secure for https; pass them explicitly over localhost http.
  sed -n 's/^[Ss]et-[Cc]ookie: \([^;]*\).*/\1/p' "$TMP/head" | paste -sd';' | sed 's/^/Cookie: /' > "$TMP/cookies"
  AUTH=(-H "@$TMP/cookies")
  is "sign in at $at" "$status" 200
}

docker volume create "$VOL" >/dev/null
printf '%s\n' "$PASSWORD" | run bootstrap --username sam --display-name Sam --archive family --title "Family Archive" --password-stdin >/dev/null
ok "create the first account"

start
is "the web shell is served" "$(curl -fsS "http://127.0.0.1:$PORT/" | grep -c 'TimeStamp' | awk '{print ($1>0)?"yes":"no"}')" "yes"

n=0
for at in "$MAIN" "${OTHERS[@]}"; do
  login "$at"
  n=$((n + 1))
  call "$at" POST /archives/family/entries "${AUTH[@]}" -H 'Content-Type: application/json' \
    -d "{\"type\":\"text\",\"title\":\"entry $n\",\"body\":\"hello from $n\",\"visibility\":\"family\"}"
  is "save an entry at $at" "$code" 201
done

call "https://evil.example" POST /archives/family/entries "${AUTH[@]}" -H 'Content-Type: application/json' \
  -d '{"type":"text","title":"blocked","body":"no","visibility":"family"}'
is "another website can't save" "$code" 403

call "$MAIN" GET /me/themes "${AUTH[@]}"
is "built-in themes listed" "$code $(jq -r '[.builtins[].id] | sort | join(",")' <<< "$body")" "200 chamber,festival,heirloom,nightglass,plain"

entries() { call "$MAIN" GET "/archives/family/entries?limit=100" "${AUTH[@]}"; jq '.entries | length' <<< "$body"; }
before="$(entries)"
expected_count=$(( ${#OTHERS[@]} + 1 ))
is "entry count equals all addresses" "$before" "$expected_count"

call "$MAIN" GET "/archives/family/changes?start=now" "${AUTH[@]}"
is "changes cursor acquired" "$code" 200
cursor="$(jq -r .next_cursor <<< "$body")"
stop

# Simulate StartOS pre-backup (same commands as startos/backups.ts).
shell 'set -eu
out=$(/usr/local/bin/timestamp-run backup)
p=$(printf "%s\n" "$out" | sed -n "s/^backup written: //p" | tail -n 1)
test -n "$p"
printf "%s\n" "$p" > /data/server/backups/startos-latest.path'
ok "pre-backup snapshot written"
docker run --rm -v "$VOL:/data" --entrypoint /bin/sh "$IMAGE" -c 'tar -C /data/server -cf - .' > "$TMP/volume.tar"
ok "volume snapshot captured"

# Add an entry after the backup.
start
login "$MAIN"
call "$MAIN" POST /archives/family/entries "${AUTH[@]}" -H 'Content-Type: application/json' \
  -d '{"type":"text","title":"after the backup","body":"should vanish","visibility":"family"}'
is "post-backup entry created" "$code" 201
stop

# Wipe /data/server, restore volume snapshot, and run post-restore (same commands as startos/backups.ts).
docker run --rm -v "$VOL:/data" --entrypoint /bin/sh "$IMAGE" -c 'rm -rf /data/server && mkdir -p /data/server && chmod 700 /data/server'
docker run --rm -i -v "$VOL:/data" --entrypoint /bin/sh "$IMAGE" -c 'tar -C /data/server -xf -' < "$TMP/volume.tar"
shell 'set -eu
if [ -f /data/server/backups/startos-latest.path ]; then
  p=$(cat /data/server/backups/startos-latest.path)
  if [ -n "$p" ] && [ -f "$p" ]; then
    /usr/local/bin/timestamp-run restore "$p"
  fi
fi' >/dev/null
ok "post-restore completed"

start
login "$MAIN"
is "restore preserves entry count" "$(entries)" "$before"
call "$MAIN" GET "/archives/family/entries?limit=100" "${AUTH[@]}"
is "post-backup entry absent after restore" "$(jq '[.entries[] | select(.title == "after the backup")] | length' <<< "$body")" 0
call "$MAIN" GET "/archives/family/changes?limit=10&cursor=$cursor" "${AUTH[@]}"
is "devices are told to reload after restore" "$code" 410
stop

is "the data folder is private" "$(shell 'stat -c %a /data/server')" 700

printf '%s\n' "$NEW_PASSWORD" | run reclaim sam --password-stdin --enable >/dev/null
ok "reclaim account with new password"

start
status="$(curl -sS -o /dev/null -w '%{http_code}' -H "Origin: $MAIN" "${AUTH[@]}" "http://127.0.0.1:$PORT/api/v1/me/profile")"
is "reclaim signs the account out" "$status" 401
login "$MAIN" "$NEW_PASSWORD"
stop

run check >/dev/null && ok "the server's own check passes"
echo "all ok"
