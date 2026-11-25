#!/usr/bin/env sh
# Installs pinned development tools into <workspace>/.local/tools only.
# Verifies SHA-256 against values pinned in this script (not just the
# release's own checksum file). No global installation, no PATH changes.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
DEST="$ROOT/.local/tools/gitleaks"
VERSION=8.30.1
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) ASSET="gitleaks_${VERSION}_windows_x64.zip"; SHA=d29144deff3a68aa93ced33dddf84b7fdc26070add4aa0f4513094c8332afc4e ;;
  Linux) ASSET="gitleaks_${VERSION}_linux_x64.tar.gz"; SHA=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb ;;
  Darwin) ASSET="gitleaks_${VERSION}_darwin_arm64.tar.gz"; SHA=b40ab0ae55c505963e365f271a8d3846efbc170aa17f2607f13df610a9aeb6a5 ;;
  *) echo "unsupported platform"; exit 1 ;;
esac
mkdir -p "$DEST/download"
ARCHIVE="$DEST/download/$ASSET"
curl -fsSL -o "$ARCHIVE" "https://github.com/gitleaks/gitleaks/releases/download/v${VERSION}/${ASSET}"
GOT=$( (sha256sum "$ARCHIVE" 2>/dev/null || shasum -a 256 "$ARCHIVE") | cut -d' ' -f1)
if [ "$GOT" != "$SHA" ]; then
  echo "checksum mismatch for $ASSET; refusing to install"
  rm -f "$ARCHIVE"
  exit 1
fi
case "$ASSET" in
  *.zip) unzip -o -q "$ARCHIVE" gitleaks.exe -d "$DEST" ;;
  *) tar -xzf "$ARCHIVE" -C "$DEST" gitleaks ;;
esac
rm -rf "$DEST/download"
echo "gitleaks $VERSION installed under .local/tools/gitleaks"

# actionlint: lints the GitHub Actions workflows.
AL_DEST="$ROOT/.local/tools/actionlint"
AL_VERSION=1.7.12
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) AL_ASSET="actionlint_${AL_VERSION}_windows_amd64.zip"; AL_SHA=6e7241b51e6817ea6a047693d8e6fed13b31819c9a0dd6c5a726e1592d22f6e9 ;;
  Linux) AL_ASSET="actionlint_${AL_VERSION}_linux_amd64.tar.gz"; AL_SHA=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8 ;;
  *) echo "actionlint: unsupported platform, skipped"; exit 0 ;;
esac
mkdir -p "$AL_DEST/download"
AL_ARCHIVE="$AL_DEST/download/$AL_ASSET"
curl -fsSL -o "$AL_ARCHIVE" "https://github.com/rhysd/actionlint/releases/download/v${AL_VERSION}/${AL_ASSET}"
AL_GOT=$( (sha256sum "$AL_ARCHIVE" 2>/dev/null || shasum -a 256 "$AL_ARCHIVE") | cut -d' ' -f1)
if [ "$AL_GOT" != "$AL_SHA" ]; then
  echo "checksum mismatch for $AL_ASSET; refusing to install"
  rm -f "$AL_ARCHIVE"
  exit 1
fi
case "$AL_ASSET" in
  *.zip) unzip -o -q "$AL_ARCHIVE" actionlint.exe -d "$AL_DEST" ;;
  *) tar -xzf "$AL_ARCHIVE" -C "$AL_DEST" actionlint ;;
esac
rm -rf "$AL_DEST/download"
echo "actionlint $AL_VERSION installed under .local/tools/actionlint"

# shellcheck: checks the shell scripts inside the workflows (actionlint runs it
# when it is on PATH; GitHub's runners have it, so installing it here makes a
# local workflow lint show the same findings as CI).
SC_DEST="$ROOT/.local/tools/shellcheck"
SC_VERSION=0.11.0
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) SC_ASSET="shellcheck-v${SC_VERSION}.zip"; SC_SHA=8a4e35ab0b331c85d73567b12f2a444df187f483e5079ceffa6bda1faa2e740e ;;
  Linux) SC_ASSET="shellcheck-v${SC_VERSION}.linux.x86_64.tar.gz"; SC_SHA=b7af85e41cc99489dcc21d66c6d5f3685138f06d34651e6d34b42ec6d54fe6f6 ;;
  *) echo "shellcheck: unsupported platform, skipped"; exit 0 ;;
esac
mkdir -p "$SC_DEST/download"
SC_ARCHIVE="$SC_DEST/download/$SC_ASSET"
curl -fsSL -o "$SC_ARCHIVE" "https://github.com/koalaman/shellcheck/releases/download/v${SC_VERSION}/${SC_ASSET}"
SC_GOT=$( (sha256sum "$SC_ARCHIVE" 2>/dev/null || shasum -a 256 "$SC_ARCHIVE") | cut -d' ' -f1)
if [ "$SC_GOT" != "$SC_SHA" ]; then
  echo "checksum mismatch for $SC_ASSET; refusing to install"
  rm -f "$SC_ARCHIVE"
  exit 1
fi
case "$SC_ASSET" in
  *.zip) unzip -o -q "$SC_ARCHIVE" shellcheck.exe -d "$SC_DEST" ;;
  *) tar -xzf "$SC_ARCHIVE" -C "$SC_DEST" --strip-components=1 "shellcheck-v${SC_VERSION}/shellcheck" ;;
esac
rm -rf "$SC_DEST/download"
echo "shellcheck $SC_VERSION installed under .local/tools/shellcheck"
