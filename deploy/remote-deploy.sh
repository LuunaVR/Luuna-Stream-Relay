#!/usr/bin/env bash
# Runs ON THE SERVER (copied there by the deploy workflow, or by hand).
#
#   ./remote-deploy.sh ghcr.io/<owner>/luuna-stream-relay:v1.2.3
#
# Pulls the image, restarts the stack, waits for the relay's health check, and
# goes back to the previous image if the new one does not become healthy.
# Expects, in the directory this script lives in: compose.prod.yaml, Caddyfile,
# Dockerfile.caddy, config/ (relay.json and secrets/) and .env (see env.example). Never prints
# secrets.
set -euo pipefail
cd "$(dirname "$0")"
# The stack file is not named compose.yaml, so say so for every docker compose call below.
export COMPOSE_FILE=compose.prod.yaml

image="${1:?usage: remote-deploy.sh <image reference>}"
# Only a plain registry reference is accepted (no spaces, quotes or shell syntax).
if ! printf '%s' "$image" | grep -Eq '^ghcr\.io/[a-z0-9][a-z0-9._/-]*(:[A-Za-z0-9._-]+)?(@sha256:[0-9a-f]{64})?$'; then
  echo "refusing: '$image' is not a ghcr.io image reference" >&2
  exit 2
fi
[ -f config/relay.json ] || { echo "missing config/relay.json on the server (see docs/deployment.md)" >&2; exit 2; }
[ -f .env ] || { echo "missing .env (see env.example)" >&2; exit 2; }

previous=""
if grep -q '^LSR_IMAGE=' .env; then previous="$(grep '^LSR_IMAGE=' .env | head -n1 | cut -d= -f2-)"; fi

set_image() {
  if grep -q '^LSR_IMAGE=' .env; then
    sed -i "s|^LSR_IMAGE=.*|LSR_IMAGE=$1|" .env
  else
    printf 'LSR_IMAGE=%s\n' "$1" >> .env
  fi
}

wait_healthy() {
  local id status
  for _ in $(seq 1 40); do
    id="$(docker compose ps -q relay || true)"
    if [ -n "$id" ]; then
      status="$(docker inspect --format '{{.State.Health.Status}}' "$id" 2>/dev/null || echo none)"
      [ "$status" = healthy ] && return 0
    fi
    sleep 3
  done
  return 1
}

echo "deploying $image (previous: ${previous:-none})"
set_image "$image"
docker compose pull relay
docker compose build caddy
docker compose up -d --remove-orphans
if wait_healthy; then
  echo "relay is healthy on $image"
  docker image prune -f >/dev/null 2>&1 || true
  exit 0
fi

echo "the new image did not become healthy" >&2
docker compose logs --tail 40 relay >&2 || true
if [ -n "$previous" ] && [ "$previous" != "$image" ]; then
  echo "rolling back to $previous" >&2
  set_image "$previous"
  docker compose up -d --remove-orphans
  wait_healthy && echo "rolled back; relay is healthy on $previous" >&2 || echo "rollback did not become healthy either" >&2
fi
exit 1
