#!/usr/bin/env sh
# Checks the message of every commit in a range against the commit message rule
# (scripts/commit-message-check.sh). Usage: scripts/check-commit-messages.sh <base> <head>
# An all-zero or empty base checks only the head commit.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
base=${1:-}
head=${2:-HEAD}
case "$base" in ""|0000000000000000000000000000000000000000) range=$head; list=$(git rev-list --no-merges -n 1 "$head") ;; *) list=$(git rev-list --no-merges "$base..$head") ;; esac
bad=0
for c in $list; do
  if ! git log -1 --format=%B "$c" | sh "$ROOT/scripts/commit-message-check.sh"; then
    echo "  commit: $(git log -1 --format='%h %s' "$c")" >&2
    bad=1
  fi
done
exit $bad
