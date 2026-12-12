#!/usr/bin/env bash
set -euo pipefail

# Native macOS build & packaging script for EnvDock.
# Produces EnvDock.app, EnvDock-v<version>-darwin-<arch>.zip, and optional .dmg.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

OUTPUT_DIR="${PROJECT_ROOT}/dist"
ARCH="$(uname -m)"
if [[ "$ARCH" == "x86_64" ]]; then
  ARCH="amd64"
elif [[ "$ARCH" == "arm64" ]]; then
  ARCH="arm64"
fi
VERSION="0.5.0"
MAKE_DMG="false"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --output|-o) OUTPUT_DIR="$2"; shift 2 ;;
    --arch|-a) ARCH="$2"; shift 2 ;;
    --version|-v) VERSION="${2#v}"; shift 2 ;;
    --dmg) MAKE_DMG="true"; shift ;;
    *) echo "Unknown argument: $1" >&2; exit 2 ;;
  esac
done

mkdir -p "$OUTPUT_DIR"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/envdock-macos-build.XXXXXX")"
trap 'rm -rf "$WORK_DIR"' EXIT

GIT_COMMIT="$(git -C "$PROJECT_ROOT" rev-parse --short HEAD 2>/dev/null || true)"
BUILD_TIME="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
LDFLAGS="-s -w -X envdock/internal/workbench.AppVersion=${VERSION} -X envdock/internal/workbench.GitCommit=${GIT_COMMIT} -X envdock/internal/workbench.BuildTime=${BUILD_TIME}"

APP_DIR="${WORK_DIR}/EnvDock.app"
mkdir -p "${APP_DIR}/Contents/MacOS" "${APP_DIR}/Contents/Resources"

build_arch() {
  local target_arch="$1"
  local out_bin="$2"
  (
    cd "$PROJECT_ROOT"
    GOOS=darwin GOARCH="$target_arch" CGO_ENABLED=0 GOWORK=off \
      go build -mod=readonly -buildvcs=false -ldflags "$LDFLAGS" -o "$out_bin" .
  )
}

if [[ "$ARCH" == "universal" ]]; then
  build_arch arm64 "${WORK_DIR}/EnvDock-arm64"
  build_arch amd64 "${WORK_DIR}/EnvDock-amd64"
  lipo -create -output "${APP_DIR}/Contents/MacOS/EnvDock" \
    "${WORK_DIR}/EnvDock-arm64" "${WORK_DIR}/EnvDock-amd64"
else
  build_arch "$ARCH" "${APP_DIR}/Contents/MacOS/EnvDock"
fi
chmod 0755 "${APP_DIR}/Contents/MacOS/EnvDock"

python3 "${SCRIPT_DIR}/macos-icns.py" icns \
  "${PROJECT_ROOT}/internal/desktop/envdock.ico" \
  "${APP_DIR}/Contents/Resources/EnvDock.icns"

cat > "${APP_DIR}/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>zh_CN</string>
  <key>CFBundleDisplayName</key>
  <string>EnvDock</string>
  <key>CFBundleExecutable</key>
  <string>EnvDock</string>
  <key>CFBundleIconFile</key>
  <string>EnvDock</string>
  <key>CFBundleIdentifier</key>
  <string>com.envdock.app</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>EnvDock</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>${VERSION}</string>
  <key>CFBundleVersion</key>
  <string>${VERSION}</string>
  <key>LSApplicationCategoryType</key>
  <string>public.app-category.developer-tools</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
  <key>NSPrincipalClass</key>
  <string>NSApplication</string>
  <key>NSSupportsAutomaticGraphicsSwitching</key>
  <true/>
</dict>
</plist>
EOF

if command -v codesign >/dev/null 2>&1; then
  codesign --force --deep --sign - "${APP_DIR}"
fi

ZIP_PATH="${OUTPUT_DIR}/EnvDock-v${VERSION}-darwin-${ARCH}.zip"
rm -f "$ZIP_PATH"
ditto -c -k --sequesterRsrc --keepParent "${APP_DIR}" "$ZIP_PATH"
echo "$ZIP_PATH"

if [[ "$MAKE_DMG" == "true" ]]; then
  DMG_STAGE="${WORK_DIR}/dmg"
  mkdir -p "$DMG_STAGE"
  cp -R "${APP_DIR}" "${DMG_STAGE}/EnvDock.app"
  ln -s /Applications "${DMG_STAGE}/Applications"
  DMG_PATH="${OUTPUT_DIR}/EnvDock-v${VERSION}-darwin-${ARCH}.dmg"
  rm -f "$DMG_PATH"
  hdiutil create -volname "EnvDock ${VERSION}" -srcfolder "$DMG_STAGE" -ov -format UDZO "$DMG_PATH" >/dev/null
  echo "$DMG_PATH"
fi
