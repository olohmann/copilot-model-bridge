#!/usr/bin/env bash
# Builds "Copilot Model Bridge.app" into macos/build/.
#
#   VERSION=1.1.0 macos/scripts/build-app.sh
#
# Signing: set DEVELOPER_ID (e.g. "Developer ID Application: Jane Doe (TEAMID)")
# to sign for distribution (TEAM_ID is derived from it); otherwise the app is
# signed ad hoc (without the hardened runtime, which would reject the ad-hoc
# Sparkle.framework).
set -euo pipefail

MAC="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="${VERSION:-0.0.0}"
VERSION="${VERSION#v}"
[[ "${VERSION}" =~ ^[0-9] ]] || VERSION="0.0.0"
BUILD_NUMBER="${BUILD_NUMBER:-1}"

VERSION="${VERSION}" "${MAC}/scripts/fetch-helpers.sh"

cd "${MAC}"
xcodegen generate --quiet

SIGN_ARGS=()
if [ -n "${DEVELOPER_ID:-}" ]; then
  # "Developer ID Application: Name (TEAMID)" carries the team ID.
  TEAM_ID="${TEAM_ID:-$(sed -n 's/.*(\([A-Z0-9]\{10\}\))$/\1/p' <<<"${DEVELOPER_ID}")}"
  : "${TEAM_ID:?TEAM_ID is required with DEVELOPER_ID}"
  SIGN_ARGS=(CODE_SIGN_IDENTITY="${DEVELOPER_ID}" DEVELOPMENT_TEAM="${TEAM_ID}")
  echo "==> Signing with ${DEVELOPER_ID}"
else
  # Hardened runtime's library validation rejects ad-hoc Sparkle.framework
  # (no Team ID), so ad-hoc builds run without it.
  SIGN_ARGS=(ENABLE_HARDENED_RUNTIME=NO)
  echo "==> No DEVELOPER_ID: ad-hoc signing (local use only)"
fi

xcodebuild -project GHCP.xcodeproj -scheme GHCP -configuration Release \
  -derivedDataPath build/dd -quiet \
  MARKETING_VERSION="${VERSION}" CURRENT_PROJECT_VERSION="${BUILD_NUMBER}" \
  ${SIGN_ARGS[@]+"${SIGN_ARGS[@]}"} \
  build

APP_NAME="Copilot Model Bridge.app"
APP="build/${APP_NAME}"
rm -rf "${APP}"
ditto "build/dd/Build/Products/Release/${APP_NAME}" "${APP}"

# Xcode's "Embed & Sign" only re-signs Sparkle.framework itself; its nested
# helpers keep Sparkle's ad-hoc signatures, which notarization rejects. Re-sign
# them inside-out (per Sparkle's docs, no --deep so Downloader.xpc keeps its
# entitlements), then the app. Contents/Helpers is not re-signed, so
# copilot-model-bridge keeps the identifier set in the build phase.
IDENTITY="${DEVELOPER_ID:--}"
if [ "${IDENTITY}" = "-" ]; then
  SIGN_OPTS=(--timestamp=none)
else
  SIGN_OPTS=(--options runtime --timestamp)
fi
sign() { codesign --force --sign "${IDENTITY}" "${SIGN_OPTS[@]}" "$@"; }
FW="${APP}/Contents/Frameworks/Sparkle.framework"
[ -d "${FW}" ] || { echo "error: ${FW} missing" >&2; exit 1; }
sign "${FW}/Versions/B/XPCServices/Installer.xpc"
sign --preserve-metadata=entitlements "${FW}/Versions/B/XPCServices/Downloader.xpc"
sign "${FW}/Versions/B/Autoupdate"
sign "${FW}/Versions/B/Updater.app"
sign "${FW}"
sign --entitlements "${MAC}/GHCP/GHCP.entitlements" "${APP}"

codesign --verify --deep --strict --verbose=1 "${APP}"
codesign --verify --strict "${APP}/Contents/Helpers/copilot-model-bridge"

INFO="${APP}/Contents/Info.plist"
for key in SUFeedURL SUPublicEDKey; do
  value="$(/usr/libexec/PlistBuddy -c "Print :${key}" "${INFO}" 2>/dev/null || true)"
  if [ -z "${value}" ] || [[ "${value}" == __* ]]; then
    echo "error: ${key} is not set in ${INFO}" >&2
    exit 1
  fi
done
echo "==> Built ${MAC}/${APP} (${VERSION})"
