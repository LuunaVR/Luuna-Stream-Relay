#!/usr/bin/env sh
# Project-scoped cleanup for Luuna Stream Relay.
#
#   scripts/cleanup.sh [--level stop|build|runtime|all] [--apply]
#
# Default is a DRY RUN that only lists what would happen. With --apply, the
# script asks you to type the project name before deleting anything.
#
# Levels (each includes the previous ones):
#   stop     stop this project's Docker Compose services (keeps data)
#   build    + remove build output and Go caches/toolchain under .local/
#   runtime  + remove local runtime state (smoke/dev configs, synthetic secrets,
#              logs, captures, analysis scratch, portable OBS and its config)
#   all      + remove all of .local/ and this project's Docker volumes and images
#
# It never touches source files, other Docker projects, shared caches,
# global configuration or OBS. It never runs docker prune.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
grep -q '^module github.com/LuunaVR/Luuna-Stream-Relay$' go.mod 2>/dev/null || { echo "refusing: not the project root"; exit 1; }

PROJECT=luuna-stream-relay
LEVEL=stop
APPLY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --level) LEVEL=${2:?}; shift 2 ;;
    --apply) APPLY=1; shift ;;
    *) echo "unknown argument: $1"; exit 2 ;;
  esac
done
case "$LEVEL" in stop|build|runtime|all) ;; *) echo "invalid level"; exit 2 ;; esac

rank() { case "$1" in stop) echo 1;; build) echo 2;; runtime) echo 3;; all) echo 4;; esac; }
R=$(rank "$LEVEL")

PLAN=""
add() { PLAN="$PLAN
  - $1"; }

HAVE_DOCKER=0
if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then HAVE_DOCKER=1; fi

if [ "$HAVE_DOCKER" = 1 ]; then
  add "docker compose -p $PROJECT stop"
  [ "$R" -ge 4 ] && add "docker compose -p $PROJECT down --volumes (this project's containers, network and named volumes only)"
  [ "$R" -ge 4 ] && add "docker image rm luuna-relay:dev (if present)"
else
  add "(Docker not available or not running: no Docker actions)"
fi
[ "$R" -ge 2 ] && for d in .local/bin .local/go .local/tools; do [ -e "$d" ] && add "remove $d"; done
[ "$R" -ge 3 ] && for d in .local/smoke .local/dev .local/logs .local/captures .local/splice .local/scratch .local/obs; do [ -e "$d" ] && add "remove $d"; done
[ "$R" -ge 4 ] && [ -e .local ] && add "remove .local (everything remaining)"

echo "Cleanup level: $LEVEL"
echo "Planned actions:$PLAN"
if [ "$APPLY" != 1 ]; then
  echo
  echo "Dry run only. Re-run with --apply to perform these actions."
  exit 0
fi

printf "Type the project name (%s) to confirm: " "$PROJECT"
read -r answer
[ "$answer" = "$PROJECT" ] || { echo "not confirmed; nothing changed"; exit 1; }

if [ "$HAVE_DOCKER" = 1 ]; then
  docker compose -p "$PROJECT" stop || true
  if [ "$R" -ge 4 ]; then
    docker compose -p "$PROJECT" down --volumes || true
    docker image rm luuna-relay:dev 2>/dev/null || true
  fi
fi
# Go marks module cache files read-only; make them writable before removal.
remove() { [ -e "$1" ] && { chmod -R u+w "$1" 2>/dev/null || true; rm -rf -- "$1"; echo "removed $1"; } || true; }
if [ "$R" -ge 2 ]; then remove .local/bin; remove .local/go; remove .local/tools; fi
if [ "$R" -ge 3 ]; then for d in .local/smoke .local/dev .local/logs .local/captures .local/splice .local/scratch .local/obs; do remove "$d"; done; fi
if [ "$R" -ge 4 ]; then remove .local; fi
echo "done"
