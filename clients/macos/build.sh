#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
INSTALL_APP="${INSTALL_APP:-0}"
for arg in "$@"; do
  case "$arg" in
    --install)
      INSTALL_APP=1
      ;;
    *)
      echo "ERROR: Unknown argument: $arg" >&2
      exit 1
      ;;
  esac
done
BUILD_DIR="$SCRIPT_DIR/.build"
DIST_DIR="$SCRIPT_DIR/dist"
APP_DIR="$DIST_DIR/T3Lite.app"
WEB_OUT="$BUILD_DIR/web-dist"
HELPER_BIN="$BUILD_DIR/t3lite-mac-helper"
SWIFT_BIN="$BUILD_DIR/T3Lite"
ICONSET_DIR="$BUILD_DIR/AppIcon.iconset"
ICNS_PATH="$BUILD_DIR/AppIcon.icns"

NODE_BIN_DIR="${NODE_BIN_DIR:-}"
if [[ -n "$NODE_BIN_DIR" && -d "$NODE_BIN_DIR" ]]; then
  export PATH="$NODE_BIN_DIR:$PATH"
elif ! command -v node >/dev/null 2>&1; then
  for candidate in "$HOME"/.local/share/fnm/node-versions/*/installation/bin; do
    if [[ -x "$candidate/node" ]]; then
      export PATH="$candidate:$PATH"
      break
    fi
  done
fi
export PATH="$REPO_ROOT/clients/web/node_modules/.bin:$REPO_ROOT/node_modules/.bin:$PATH"
export npm_config_manage_package_manager_versions=false

GO_BIN="${GO_BIN:-$(command -v go || true)}"
if [[ -z "$GO_BIN" || ! -x "$GO_BIN" ]]; then
  for candidate in "$HOME"/go/pkg/mod/golang.org/toolchain@*/bin/go; do
    if [[ -x "$candidate" ]]; then
      GO_BIN="$candidate"
      break
    fi
  done
fi
if [[ -z "$GO_BIN" || ! -x "$GO_BIN" ]]; then
  echo "ERROR: Could not locate Go binary (set GO_BIN=/path/to/go)." >&2
  exit 1
fi

mkdir -p "$BUILD_DIR" "$DIST_DIR"

echo "==> [1/5] Building Go Tailcat helper"
(
  cd "$SCRIPT_DIR/helper"
  GOTOOLCHAIN="${GOTOOLCHAIN:-auto}" CGO_ENABLED=0 "$GO_BIN" build -trimpath -ldflags="-s -w" -o "$HELPER_BIN" .
)

echo "==> [2/5] Building standalone clients/web bundle (no tailcat.wasm)"
rm -rf "$WEB_OUT"
(
  cd "$REPO_ROOT/clients/web"
  env \
    -u VITE_RTC_ASSETS \
    VITE_HOSTED_APP_CHANNEL=latest \
    T3CODE_WEB_SOURCEMAP=0 \
    vp build --outDir "$WEB_OUT" --emptyOutDir
)
if [[ ! -f "$WEB_OUT/index.html" ]]; then
  echo "ERROR: Missing $WEB_OUT/index.html" >&2
  exit 1
fi
# Ensure no tailcat.wasm sneaks into the native macOS bundle.
find "$WEB_OUT" -iname "*tailcat*.wasm" -delete

echo "==> [3/5] Generating AppIcon.icns"
SRC_ICON="$REPO_ROOT/clients/web/public/icon-512x512.png"
rm -rf "$ICONSET_DIR" "$ICNS_PATH"
mkdir -p "$ICONSET_DIR"
for size in 16 32 128 256 512; do
  sips -z "$size" "$size" "$SRC_ICON" --out "$ICONSET_DIR/icon_${size}x${size}.png" >/dev/null
  double=$((size * 2))
  if [[ "$double" -le 512 ]]; then
    sips -z "$double" "$double" "$SRC_ICON" --out "$ICONSET_DIR/icon_${size}x${size}@2x.png" >/dev/null
  fi
done
iconutil -c icns "$ICONSET_DIR" -o "$ICNS_PATH"

echo "==> [4/5] Compiling Swift WKWebView shell"
/usr/bin/swiftc -O \
  -framework Cocoa \
  -framework WebKit \
  -o "$SWIFT_BIN" \
  "$SCRIPT_DIR/Sources/T3LiteMac/main.swift"

echo "==> [5/5] Assembling and signing T3Lite.app"
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
cp "$SWIFT_BIN" "$APP_DIR/Contents/MacOS/T3Lite"
cp "$HELPER_BIN" "$APP_DIR/Contents/MacOS/t3lite-mac-helper"
chmod +x "$APP_DIR/Contents/MacOS/T3Lite" "$APP_DIR/Contents/MacOS/t3lite-mac-helper"
cp "$SCRIPT_DIR/Info.plist" "$APP_DIR/Contents/Info.plist"
cp "$ICNS_PATH" "$APP_DIR/Contents/Resources/AppIcon.icns"
cp -R "$WEB_OUT" "$APP_DIR/Contents/Resources/web"

if [[ -n "${CODESIGN_IDENTITY:-}" ]]; then
  SIGN_IDENTITY="$CODESIGN_IDENTITY"
else
  SIGN_IDENTITY="$(
    security find-identity -v -p codesigning 2>/dev/null \
      | awk '/"Developer ID Application:/ { print $2; exit }' || true
  )"
  if [[ -z "$SIGN_IDENTITY" ]]; then
    SIGN_IDENTITY="-"
  fi
fi

xattr -cr "$APP_DIR"

sign_target() {
  local target="$1"
  if [[ "$SIGN_IDENTITY" == "-" ]]; then
    codesign --force --sign - "$target"
  else
    if ! codesign --force --options runtime --timestamp --sign "$SIGN_IDENTITY" "$target"; then
      echo "WARN: Timestamped signing failed for $target; retrying with --timestamp=none" >&2
      codesign --force --options runtime --timestamp=none --sign "$SIGN_IDENTITY" "$target"
    fi
  fi
}

echo "==> Signing with identity: $SIGN_IDENTITY"
sign_target "$APP_DIR/Contents/MacOS/t3lite-mac-helper"
sign_target "$APP_DIR"
codesign --verify --deep --strict --verbose=2 "$APP_DIR"

if [[ "$INSTALL_APP" == "1" ]]; then
  echo "==> Installing to /Applications/T3Lite.app"
  osascript -e 'tell application "T3Lite" to quit' 2>/dev/null || true
  rm -rf /Applications/T3Lite.app
  ditto "$APP_DIR" /Applications/T3Lite.app
  xattr -dr com.apple.quarantine /Applications/T3Lite.app 2>/dev/null || true
  LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
  "$LSREGISTER" -u "$APP_DIR" 2>/dev/null || true
  rm -rf "$APP_DIR"
  "$LSREGISTER" -f /Applications/T3Lite.app
  codesign --verify --deep --strict --verbose=2 /Applications/T3Lite.app
  echo "==> Done: /Applications/T3Lite.app"
  du -sh /Applications/T3Lite.app /Applications/T3Lite.app/Contents/MacOS/T3Lite /Applications/T3Lite.app/Contents/MacOS/t3lite-mac-helper /Applications/T3Lite.app/Contents/Resources/web
else
  echo "==> Done: $APP_DIR"
  du -sh "$APP_DIR" "$APP_DIR/Contents/MacOS/T3Lite" "$APP_DIR/Contents/MacOS/t3lite-mac-helper" "$APP_DIR/Contents/Resources/web"
fi
