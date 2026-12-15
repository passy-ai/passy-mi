#!/bin/bash
# Build PassyBar.app — a menubar-only bundle.
#
# No Xcode project: `swiftc` compiles straight into a .app. That keeps the repo
# free of project-file noise and makes the build reproducible from a shell.
set -euo pipefail

cd "$(dirname "$0")/.."
ROOT="$PWD"
# Go is not on the login PATH on this machine, so a build from a shell that is not a
# terminal could not see the toolchain the gateway needs.
export PATH="/opt/homebrew/bin:$PATH"
APP_NAME="Passy Mi"
BUILD_DIR="$ROOT/build"
APP="$BUILD_DIR/$APP_NAME.app"

echo "==> compiling"
rm -rf "$BUILD_DIR"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"

SWIFT_FILES=$(find "$ROOT/Sources" -name '*.swift' | sort)

# A local build is a development build; only `RELEASE=1` produces what ships. The flag
# decides things a person must not be able to switch on in a released app, so it is compiled
# in rather than read from a file: `Build.isDev` is then a constant the optimiser can fold,
# and the release binary does not contain the development surfaces at all.
#
# A plain string rather than an array: this is bash 3.2, where expanding an empty array under
# `set -u` is an unbound-variable error, and the release build is exactly the case that
# leaves it empty.
MODE_FLAGS=""
if [ "${RELEASE:-0}" = "1" ]; then
  echo "    release build: development surfaces compiled out"
else
  MODE_FLAGS="-D DEV_BUILD"
  echo "    development build: RELEASE=1 for the shipping one"
fi

# Unquoted on purpose: the release case must add no argument at all.
swiftc \
  -O \
  $MODE_FLAGS \
  -target arm64-apple-macos14.0 \
  -sdk "$(xcrun --show-sdk-path)" \
  -o "$APP/Contents/MacOS/$APP_NAME" \
  $SWIFT_FILES

echo "==> copying resources"
# Brand logos live as SVG and are loaded through NSImage's SVG rep, so they stay
# vector at every size. They are copied rather than compiled in so the artwork can
# be swapped without touching Swift.
if [ -d "$ROOT/Resources" ]; then
  rsync -a --copy-links "$ROOT/Resources/" "$APP/Contents/Resources/"
fi

echo "==> bundling the gateway helper"
# The gateway is a Go binary that used to be its own menu bar app. It ships inside this
# bundle and runs headless as a child process: one status item, one product.
#
# Its source lives in this repository at gateway/, so a clone plus a Go toolchain reproduces
# the shipped helper and a change to it is a change in this history.
GW_SRC="$ROOT/gateway"
GATEWAY_BIN="${GATEWAY_BIN:-}"
CORE_BIN="${CORE_BIN:-}"
if [ -z "$GATEWAY_BIN" ] && [ -d "$GW_SRC/cmd/passybar" ] && command -v go >/dev/null; then
  echo "    building from gateway/ (first build takes a minute: cgo, no cache)"
  mkdir -p "$ROOT/build"
  ( cd "$GW_SRC" && go build -trimpath -ldflags '-s -w -X main.version=0.1.0' \
      -o "$ROOT/build/passybar" ./cmd/passybar ) || echo "    gateway build failed" >&2
  ( cd "$GW_SRC" && go build -trimpath -ldflags '-s -w -X main.version=0.1.0' \
      -o "$ROOT/build/passyd" ./cmd/passyd ) || true
  [ -x "$ROOT/build/passybar" ] && GATEWAY_BIN="$ROOT/build/passybar"
  [ -x "$ROOT/build/passyd" ] && CORE_BIN="$ROOT/build/passyd"
fi
# No default path outside this repository: a machine without Go must name a helper
# explicitly (GATEWAY_BIN=...), because a silent fallback meant two builds of one gateway
# and no way to tell from the panel which was answering.
if [ -n "$GATEWAY_BIN" ] && [ -x "$GATEWAY_BIN" ]; then
  mkdir -p "$APP/Contents/Resources/gateway"
  cp "$GATEWAY_BIN" "$APP/Contents/Resources/gateway/passybar"
  chmod +x "$APP/Contents/Resources/gateway/passybar"
  codesign --force --sign - --timestamp=none "$APP/Contents/Resources/gateway/passybar" 2>/dev/null || true
  echo "    $(du -h "$APP/Contents/Resources/gateway/passybar" | cut -f1) from $GATEWAY_BIN"
else
  echo "    (no gateway helper: install Go, or pass GATEWAY_BIN=/path/to/passybar)"
fi

# The headless core ships beside the proxy: same bundle, different job. Optional, so an app
# build without it still produces a working panel.
if [ -n "$CORE_BIN" ] && [ -x "$CORE_BIN" ]; then
  cp "$CORE_BIN" "$APP/Contents/Resources/gateway/passyd"
  chmod +x "$APP/Contents/Resources/gateway/passyd"
  codesign --force --sign - --timestamp=none "$APP/Contents/Resources/gateway/passyd" 2>/dev/null || true
  echo "    $(du -h "$APP/Contents/Resources/gateway/passyd" | cut -f1) from $CORE_BIN"
fi

# The app's own icon: three ascending bars, black on white. It was never set, so Finder and the
# disk image drew the generic application icon.
cp Resources/AppIcon.icns "$APP/Contents/Resources/AppIcon.icns"

echo "==> writing Info.plist"
cat > "$APP/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleName</key>            <string>Passy Mi</string>
    <key>CFBundleDisplayName</key>     <string>Passy Mi</string>
    <key>CFBundleIconFile</key>        <string>AppIcon</string>
    <key>CFBundleExecutable</key>      <string>Passy Mi</string>
    <key>CFBundleIdentifier</key>      <string>ai.passy.bar</string>
    <key>CFBundlePackageType</key>     <string>APPL</string>
    <key>CFBundleShortVersionString</key> <string>0.0.2</string>
    <key>CFBundleVersion</key>         <string>2</string>
    <key>LSMinimumSystemVersion</key>  <string>14.0</string>
    <!-- LSUIElement is what makes this a menubar app: no Dock icon,
         no ⌘-Tab entry, no app menu. -->
    <key>LSUIElement</key>             <true/>
    <key>NSHighResolutionCapable</key> <true/>
    <key>NSSupportsAutomaticTermination</key> <false/>
    <!-- Localhost gateways are plain HTTP. ATS exempts loopback networking
         rather than forcing every self-hosted install behind TLS. -->
    <key>NSAppTransportSecurity</key>
    <dict>
        <key>NSAllowsLocalNetworking</key> <true/>
    </dict>
</dict>
</plist>
PLIST

# Stamp the build. The panel and a rebuild look identical, so "which copy am I looking at"
# has to be answerable from inside the app — a screenshot of a stale window is otherwise
# indistinguishable from a bug in the current one.
plutil -insert PassyBuild -string "$(date '+%Y-%m-%d %H:%M')" "$APP/Contents/Info.plist"

echo "==> signing (ad-hoc)"
codesign --force --sign - --timestamp=none "$APP" 2>/dev/null || \
  echo "    (ad-hoc signing unavailable; the app still runs unsigned)"

echo
echo "built: $APP"
echo "run:   open \"$APP\""
