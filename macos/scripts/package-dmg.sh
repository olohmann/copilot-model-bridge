#!/usr/bin/env bash
# Packages "macos/build/Copilot Model Bridge.app" into a DMG and, when credentials are set,
# signs, notarizes and staples the app and the DMG.
#
#   VERSION=1.1.0 macos/scripts/package-dmg.sh
#
# Signing:      DEVELOPER_ID="Developer ID Application: … (TEAMID)"
# Notarization: ASC_KEY_PATH (App Store Connect .p8), ASC_KEY_ID, ASC_ISSUER_ID,
#               or NOTARY_PROFILE (a `notarytool store-credentials` keychain profile)
# REQUIRE_NOTARIZATION=1 fails instead of producing an un-notarized DMG.
# SKIP_APP_NOTARIZATION=1 expects an app that is already notarized and stapled
# (release.sh does that first) and only notarizes the DMG.
set -euo pipefail

MAC="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="${VERSION:-0.0.0}"
VERSION="${VERSION#v}"
APP="${MAC}/build/Copilot Model Bridge.app"
DMG="${MAC}/build/CopilotModelBridge-${VERSION}-arm64.dmg"
WORK="${MAC}/build/.dmg-work-$$"
[ -d "${APP}" ] || { echo "missing ${APP}; run build-app.sh first" >&2; exit 1; }

NOTARY_ARGS=()
if [ -n "${ASC_KEY_PATH:-}" ] && [ -n "${ASC_KEY_ID:-}" ] && [ -n "${ASC_ISSUER_ID:-}" ]; then
  NOTARY_ARGS=(--key "${ASC_KEY_PATH}" --key-id "${ASC_KEY_ID}" --issuer "${ASC_ISSUER_ID}")
elif [ -n "${NOTARY_PROFILE:-}" ]; then
  NOTARY_ARGS=(--keychain-profile "${NOTARY_PROFILE}")
fi
NOTARIZE=false
if [ -n "${DEVELOPER_ID:-}" ] && [ ${#NOTARY_ARGS[@]} -gt 0 ]; then
  NOTARIZE=true
fi
if [ "${REQUIRE_NOTARIZATION:-0}" = "1" ] && ! ${NOTARIZE}; then
  echo "notarization required but DEVELOPER_ID or notary credentials are missing" >&2
  exit 1
fi

rm -rf "${WORK}"
mkdir -p "${WORK}"
trap 'rm -rf "${WORK}"' EXIT

# Submits $1 and fails unless Apple accepts it (printing the notary log).
notarize() {
  local file=$1 result="${WORK}/notary.json" id status rc=0
  echo "==> Notarizing $(basename "$file") (this can take a few minutes)"
  xcrun notarytool submit "$file" "${NOTARY_ARGS[@]}" --wait --timeout 30m --output-format json >"${result}" || rc=$?
  id="$(plutil -extract id raw -o - "${result}" 2>/dev/null || true)"
  status="$(plutil -extract status raw -o - "${result}" 2>/dev/null || true)"
  echo "==> Notarization ${id:-?}: ${status:-unknown}"
  if [ "${status}" != "Accepted" ]; then
    cat "${result}" >&2 || true
    [ -n "${id}" ] && xcrun notarytool log "${id}" "${NOTARY_ARGS[@]}" >&2 || true
    echo "notarization failed for $(basename "$file") (status: ${status:-unknown}, exit ${rc})" >&2
    exit 1
  fi
}

if ${NOTARIZE}; then
  if [ "${SKIP_APP_NOTARIZATION:-0}" = "1" ]; then
    xcrun stapler validate -q "${APP}" || { echo "SKIP_APP_NOTARIZATION=1 but ${APP} has no stapled ticket" >&2; exit 1; }
    echo "==> App already notarized and stapled"
  else
    ZIP="${WORK}/CopilotModelBridge.zip"
    ditto -c -k --sequesterRsrc --keepParent "${APP}" "${ZIP}"
    notarize "${ZIP}"
    xcrun stapler staple -q "${APP}"
  fi
fi

echo "==> Creating ${DMG}"
STAGE="${WORK}/stage"
mkdir -p "${STAGE}"
ditto "${APP}" "${STAGE}/Copilot Model Bridge.app"
ln -s /Applications "${STAGE}/Applications"
rm -f "${DMG}"
hdiutil create -volname "Copilot Model Bridge ${VERSION}" -srcfolder "${STAGE}" -ov -format UDZO "${DMG}" >/dev/null

if [ -n "${DEVELOPER_ID:-}" ]; then
  codesign --force --sign "${DEVELOPER_ID}" --timestamp "${DMG}"
  codesign --verify --strict "${DMG}"
fi
if ${NOTARIZE}; then
  notarize "${DMG}"
  xcrun stapler staple -q "${DMG}"
  xcrun stapler validate -q "${DMG}"
  spctl --assess --type open --context context:primary-signature -vv "${DMG}"
  spctl --assess --type execute -vv "${APP}"
else
  echo "==> Not notarized (signing or notary credentials missing)"
fi

(cd "$(dirname "${DMG}")" && shasum -a 256 "$(basename "${DMG}")" > "$(basename "${DMG}").sha256")
echo "==> ${DMG}"
