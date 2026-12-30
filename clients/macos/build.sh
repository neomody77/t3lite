#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
INSTALL_APP="${INSTALL_APP:-0}"
SHELL_MODE=0
WEB_URL_ARG=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --install)
      INSTALL_APP=1
      shift
      ;;
    --tshell|--shell)
      SHELL_MODE=1
      shift
      ;;
    --web-url)
      if [[ $# -lt 2 || -z "${2:-}" ]]; then
        echo "ERROR: --web-url requires a value." >&2
        exit 1
      fi
      WEB_URL_ARG="$2"
      shift 2
      ;;
    --web-url=*)
      WEB_URL_ARG="${1#*=}"
      shift
      ;;
    *)
      echo "ERROR: Unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ "$SHELL_MODE" == "1" ]]; then
  APP_DISPLAY_NAME="TShell"
  APP_EXEC_NAME="TShell"
  APP_BUNDLE_ID="cc.shdev.tshell.mac"
  STARTUP_MODE="launcher"
else
  APP_DISPLAY_NAME="T3Lite"
  APP_EXEC_NAME="T3Lite"
  APP_BUNDLE_ID="cc.shdev.t3lite.mac"
  STARTUP_MODE="default-app"
fi

BUILD_DIR="$SCRIPT_DIR/.build"
DIST_DIR="$SCRIPT_DIR/dist"
APP_DIR="$DIST_DIR/${APP_EXEC_NAME}.app"
APP_BIN="$BUILD_DIR/${APP_EXEC_NAME}"
ICONSET_DIR="$BUILD_DIR/AppIcon.iconset"
ICNS_PATH="$BUILD_DIR/AppIcon.icns"

GO_BIN="${GO_BIN:-$(command -v go || true)}"
if [[ -z "$GO_BIN" || ! -x "$GO_BIN" ]]; then
  if [[ -x "/opt/homebrew/bin/go" ]]; then
    GO_BIN="/opt/homebrew/bin/go"
  fi
fi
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

read_env_local_web_url() {
  local file="$REPO_ROOT/.env.local"
  [[ -f "$file" ]] || return 0
  awk -F= '/^[[:space:]]*T3LITE_MACOS_WEB_URL[[:space:]]*=/{sub(/^[^=]*=/,""); gsub(/^[[:space:]"'"'"']+|[[:space:]"'"'"']+$/,""); print; exit}' "$file"
}

RESOLVED_WEB_URL="${WEB_URL_ARG:-${T3LITE_MACOS_WEB_URL:-}}"
if [[ -z "$RESOLVED_WEB_URL" ]]; then
  RESOLVED_WEB_URL="$(read_env_local_web_url || true)"
fi
if [[ -z "$RESOLVED_WEB_URL" ]]; then
  RESOLVED_WEB_URL="https://app.example.test"
fi
if [[ ! "$RESOLVED_WEB_URL" =~ ^https?://[^[:space:]/]+ ]]; then
  echo "ERROR: Invalid web URL: $RESOLVED_WEB_URL (expected http:// or https:// with host)." >&2
  exit 1
fi
RESOLVED_WEB_URL="${RESOLVED_WEB_URL%/}"

mkdir -p "$BUILD_DIR" "$DIST_DIR"

echo "==> [1/3] Building single-binary Go + Wails macOS app (${APP_DISPLAY_NAME})"
(
  cd "$SCRIPT_DIR"
  GOTOOLCHAIN="${GOTOOLCHAIN:-auto}" CGO_ENABLED=1 MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-14.0}" "$GO_BIN" build \
    -tags "production,devtools" \
    -trimpath \
    -ldflags="-s -w" \
    -o "$APP_BIN" .
)

echo "==> [2/3] Generating AppIcon.icns"
SRC_ICON="$REPO_ROOT/clients/web/public/icon-512x512.png"
ICON_INPUT="$SRC_ICON"
if [[ "$SHELL_MODE" == "1" ]]; then
  WORK_ICON="$BUILD_DIR/tshell-icon-512.png"
  sips -r 90 "$SRC_ICON" --out "$WORK_ICON" >/dev/null
  ICON_INPUT="$WORK_ICON"
fi
rm -rf "$ICONSET_DIR" "$ICNS_PATH"
mkdir -p "$ICONSET_DIR"
for size in 16 32 128 256 512; do
  sips -z "$size" "$size" "$ICON_INPUT" --out "$ICONSET_DIR/icon_${size}x${size}.png" >/dev/null
  double=$((size * 2))
  if [[ "$double" -le 512 ]]; then
    sips -z "$double" "$double" "$ICON_INPUT" --out "$ICONSET_DIR/icon_${size}x${size}@2x.png" >/dev/null
  fi
done
iconutil -c icns "$ICONSET_DIR" -o "$ICNS_PATH"

echo "==> [3/3] Assembling and signing ${APP_EXEC_NAME}.app"
rm -rf "$APP_DIR" "$BUILD_DIR/web-dist" "$BUILD_DIR/t3lite-mac-helper"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
cp "$APP_BIN" "$APP_DIR/Contents/MacOS/${APP_EXEC_NAME}"
chmod +x "$APP_DIR/Contents/MacOS/${APP_EXEC_NAME}"
cp "$SCRIPT_DIR/Info.plist" "$APP_DIR/Contents/Info.plist"
cp "$ICNS_PATH" "$APP_DIR/Contents/Resources/AppIcon.icns"

PLIST="$APP_DIR/Contents/Info.plist"
set_plist_string() {
  local key="$1"
  local value="$2"
  /usr/libexec/PlistBuddy -c "Delete :${key}" "$PLIST" >/dev/null 2>&1 || true
  /usr/libexec/PlistBuddy -c "Add :${key} string ${value}" "$PLIST"
}

set_plist_string "CFBundleDisplayName" "$APP_DISPLAY_NAME"
set_plist_string "CFBundleName" "$APP_DISPLAY_NAME"
set_plist_string "CFBundleExecutable" "$APP_EXEC_NAME"
set_plist_string "CFBundleIdentifier" "$APP_BUNDLE_ID"
set_plist_string "T3LiteWebURL" "$RESOLVED_WEB_URL"
set_plist_string "TShellStartupMode" "$STARTUP_MODE"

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
sign_target "$APP_DIR"
codesign --verify --deep --strict --verbose=2 "$APP_DIR"

INSTALL_TARGET="/Applications/${APP_EXEC_NAME}.app"
if [[ "$INSTALL_APP" == "1" ]]; then
  echo "==> Installing to ${INSTALL_TARGET}"
  osascript -e "tell application \"${APP_DISPLAY_NAME}\" to quit" 2>/dev/null || true
  rm -rf "$INSTALL_TARGET"
  ditto "$APP_DIR" "$INSTALL_TARGET"
  xattr -dr com.apple.quarantine "$INSTALL_TARGET" 2>/dev/null || true
  LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
  "$LSREGISTER" -u "$APP_DIR" 2>/dev/null || true
  rm -rf "$APP_DIR"
  "$LSREGISTER" -f "$INSTALL_TARGET"
  codesign --verify --deep --strict --verbose=2 "$INSTALL_TARGET"
  echo "==> Done: ${INSTALL_TARGET}"
  du -sh "$INSTALL_TARGET" "$INSTALL_TARGET/Contents/MacOS/${APP_EXEC_NAME}"
else
  echo "==> Done: $APP_DIR"
  du -sh "$APP_DIR" "$APP_DIR/Contents/MacOS/${APP_EXEC_NAME}"
fi
