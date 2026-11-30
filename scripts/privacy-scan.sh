#!/usr/bin/env sh
# Runs the publication gate: project privacy rules + Gitleaks (redacted).
# Usage: scripts/privacy-scan.sh [--staged | --pushed <commit>]
# It scans the repository it is run from, which may be a linked worktree, and
# takes its tools (Gitleaks and its configuration) from this checkout.
# Optional: LSR_PRIVATE_PATTERNS_FILE=<file outside the repo> with one
# regular expression per line for owner-specific private values.
set -eu
CALLER=$(pwd)
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
exec ./scripts/go.sh run ./cmd/lsr-privacyscan --repo "$CALLER" --tools "$ROOT" "$@"
