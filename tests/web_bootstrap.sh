#!/usr/bin/env bash
# Exercise first boot with a disposable Docker volume.
set -euo pipefail
container=$1
origin=$2
cookies=$3
remember=${4:-0}
for attempt in {1..60}; do
  if curl -fsS "$origin/login" >/dev/null 2>&1; then break; fi
  sleep 1
done
password="$(docker logs "$container" 2>&1 | sed -n 's/.*Initial AussieTV administrator: admin | temporary password: //p')"
test -n "$password"
test "$(curl -sS -o /dev/null -w '%{http_code}' -c "$cookies" -H "Origin: $origin" --data-urlencode "remember=$remember" --data-urlencode name=admin --data-urlencode "password=$password" "$origin/login")" = 303
test "$(curl -sS -o /dev/null -w '%{http_code}' -b "$cookies" "$origin/api/channels")" = 401
test "$(curl -sS -o /dev/null -w '%{http_code}' -b "$cookies" -H "Origin: $origin" --data-urlencode action=password --data-urlencode "current=$password" --data-urlencode password=ci-replaced-password-123456 "$origin/accounts")" = 303
