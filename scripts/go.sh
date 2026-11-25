#!/usr/bin/env sh
# Project-scoped Go wrapper. Keeps the Go toolchain download, module cache,
# build cache and temp files under <workspace>/.local/go and builds with
# -trimpath so binaries do not embed local absolute paths.
# Environment changes are process-scoped only.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
GOBASE="$ROOT/.local/go"
mkdir -p "$GOBASE/path" "$GOBASE/mod" "$GOBASE/cache" "$GOBASE/tmp"
export GOPATH="$GOBASE/path"
export GOMODCACHE="$GOBASE/mod"
export GOCACHE="$GOBASE/cache"
export GOTMPDIR="$GOBASE/tmp"
export GOFLAGS="-trimpath -mod=readonly"
export GOTOOLCHAIN="go1.27.4"
cd "$ROOT"
exec go "$@"
