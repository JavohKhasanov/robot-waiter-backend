#!/usr/bin/env bash
# Deploy or update: pull both repos, rebuild what changed, restart, prune.
# On the server, from robot-waiter-backend:  ./deploy/deploy.sh
set -euo pipefail

exec 9>/tmp/robot-waiter-deploy.lock
flock -w 600 9 || { echo "!! another deploy is running"; exit 1; }

ROOT="$(cd "$(dirname "$0")/../.." && pwd)" # parent of both repos
cd "$ROOT/robot-waiter-backend"
[ -f .env ] || { echo "!! no .env: cp deploy/env.prod.example .env and fill it in"; exit 1; }

for repo in robot-waiter-backend robot-waiter-frontend; do
  [ -d "$ROOT/$repo/.git" ] || { echo "!! clone $repo next to robot-waiter-backend first"; exit 1; }
  echo "==> git pull $repo"
  git -C "$ROOT/$repo" pull --ff-only
done

PROFILES=()
docker compose -f compose.prod.yaml ps --services 2>/dev/null | grep -qx sim && PROFILES=(--profile sim)

echo "==> build and restart"
docker compose -f compose.prod.yaml "${PROFILES[@]}" up -d --build --remove-orphans
docker image prune -f >/dev/null

port=$(grep -E '^WEB_PORT=' .env | cut -d= -f2); bind=$(grep -E '^WEB_BIND=' .env | cut -d= -f2)
for _ in $(seq 1 30); do
  if curl -fsS "http://${bind:-172.17.0.1}:${port:-3030}/api/health" >/dev/null 2>&1; then
    echo "==> healthy: http://${bind:-172.17.0.1}:${port:-3030}"
    docker compose -f compose.prod.yaml ps
    exit 0
  fi
  sleep 2
done
echo "!! not healthy after 60 s: docker compose -f compose.prod.yaml logs server"
exit 1
