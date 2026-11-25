#!/usr/bin/env sh
# Turns on the repository's git hooks (.githooks): privacy scan before every
# commit and push, single-line commit messages. Only changes this repository's
# own git configuration (core.hooksPath); undo with:
#   git config --local --unset core.hooksPath
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
git config --local core.hooksPath .githooks
echo "git hooks enabled (core.hooksPath = .githooks)"
