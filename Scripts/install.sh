#!/bin/bash
# Install PassyBar.app where a login item can rely on it.
#
# A login item records an absolute path. A bundle that is rebuilt in place under build/ is
# deleted and recreated on every build, which is not a place macOS will keep launching from
# across a reboot; /Applications is. This copies the built bundle there, quits any running
# copy, and opens the installed one, so the app someone uses is the app the login item runs.
set -euo pipefail

cd "$(dirname "$0")/.."
ROOT="$PWD"
APP="$ROOT/build/Passy Mi.app"
TARGET="${TARGET:-/Applications/Passy Mi.app}"

if [ ! -d "$APP" ]; then
  echo "build/Passy Mi.app is missing; run Scripts/build.sh first" >&2
  exit 1
fi

echo "==> quitting the running copy"
# "Passy Mi", which is what the bundle is called and what its process is called. This said
# "PassyBar" — the product's old name — for long enough that it matched nothing: the install
# replaced the bundle on disk while the old process kept running, so the app someone was
# looking at was the previous build and every fix looked like it had not landed. macOS will
# not hand a rebuilt executable to a process that is already up, so the quit is what makes
# the install take effect rather than a step that tidies up after it.
osascript -e 'tell application "Passy Mi" to quit' >/dev/null 2>&1 || true
pkill -x "Passy Mi" >/dev/null 2>&1 || true
# The gateway is a child process and outlives its parent when killed, so it is stopped by
# name too: a stale one holds the port the installed app is about to take.
pgrep -f "gateway/passybar --headless" | xargs -r kill 2>/dev/null || true
# Waited for rather than assumed: a process that is still shutting down keeps the port and the
# old image, and "open" below then reaches an app that never quit.
for _ in $(seq 1 40); do
  pgrep -x "Passy Mi" >/dev/null 2>&1 || break
  sleep 0.25
done
pkill -9 -x "Passy Mi" >/dev/null 2>&1 || true

echo "==> installing to $TARGET"
rm -rf "$TARGET"
mkdir -p "$(dirname "$TARGET")"
rsync -a --copy-links "$APP/" "$TARGET/"

echo "==> opening $TARGET"
open "$TARGET"
