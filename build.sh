#!/usr/bin/env sh
# Builds the demo site from the real dashboard files of the main branch.
#
#   sh build.sh <path to internal/control/web in a main checkout>
#
# The dashboard and dock are copied as they are. Only three things change, so the pages work from a
# sub-path such as /Luuna-Stream-Relay/ and talk to the simulation in assets/mock.js:
#   1. /assets/ paths become relative paths.
#   2. mock.js is loaded first, so it can answer the API calls.
#   3. the dock link shown on the Connections tab points at dock.html in this site.
# assets/mock.js is written by hand and is never overwritten.
set -eu
SRC=${1:?usage: sh build.sh <path to internal/control/web>}
[ -f "$SRC/index.html" ] && [ -d "$SRC/assets" ] || { echo "not the web folder: $SRC"; exit 1; }
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
cd "$HERE"
mkdir -p assets
for f in "$SRC"/assets/*; do cp "$f" "assets/$(basename "$f")"; done
sed -e 's#"/assets/#"assets/#g' \
    -e 's#<script src="assets/common.js"></script>#<script src="assets/mock.js"></script>\n<script src="assets/common.js"></script>#' \
    -e 's#<title>Luuna Stream Relay</title>#<title>Luuna Stream Relay Demo</title>#' \
    "$SRC/index.html" > index.html
sed -e 's#"/assets/#"assets/#g' \
    -e 's#href="/"#href="index.html"#' \
    -e 's#<script src="assets/common.js"></script>#<script src="assets/mock.js"></script>\n<script src="assets/common.js"></script>#' \
    "$SRC/dock.html" > dock.html
sed -i "s#location.origin + '/dock\#t='#location.href.replace(/[^/\#?]*\$/, '') + 'dock.html\#t='#" assets/tab-connections.js
grep -q "dock.html#t=" assets/tab-connections.js || { echo "dock link patch did not apply"; exit 1; }
grep -q 'assets/mock.js' index.html && grep -q 'assets/mock.js' dock.html || { echo "mock.js not wired in"; exit 1; }
echo "built from $(ls "$SRC"/assets | wc -l) asset files"
