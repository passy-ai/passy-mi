#!/bin/bash
# Build the disk image: one window, the app, and a way to put it in Applications.
#
# The image is made from a staging folder rather than from build/ so the volume holds only
# what someone needs: the app and a symlink to /Applications, which Finder draws as the
# folder to drag onto.
set -euo pipefail

cd "$(dirname "$0")/.."
ROOT="$PWD"
APP="$ROOT/build/Passy Mi.app"
OUT="${OUT:-$ROOT/build/PassyMi.dmg}"
VOLUME="Passy Mi"

if [ ! -d "$APP" ]; then
  echo "build/Passy Mi.app is missing; run Scripts/build.sh first" >&2
  exit 1
fi

STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

ditto "$APP" "$STAGE/Passy Mi.app"
ln -s /Applications "$STAGE/Applications"

echo "==> writing $OUT"
rm -f "$OUT"
hdiutil create \
  -volname "$VOLUME" \
  -srcfolder "$STAGE" \
  -fs HFS+ \
  -format UDZO \
  -ov \
  "$OUT" >/dev/null

echo "==> $(du -h "$OUT" | cut -f1)  $OUT"
shasum -a 256 "$OUT" | cut -d' ' -f1
