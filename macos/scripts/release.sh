#!/usr/bin/env bash
# Build, notarize, and publish the Copilot Model Bridge macOS app for a release.
#
# Usage: macos/scripts/release.sh <version> [options]
#
#   --dry-run      Build, sign, and package everything, and sign the appcast with
#                  a throwaway Sparkle key. No notarization, uploads, or tap push.
#   --build N      Bundle build number (default: derived from the version).
#
# Run it after release.yml has published the GitHub release for tag v<version>.
# It attaches the DMG, the Sparkle update archive, and appcast.xml to that release,
# updates the Homebrew cask in olohmann/homebrew-tap (stable releases only), and
# redeploys the website, which serves the newest appcast as the update feed.
#
# Environment (see docs/macos-release.md):
#   DEVELOPER_ID                            signing identity (default: Oliver Lohmann's Developer ID)
#   NOTARY_PROFILE                          notarytool keychain profile (default: notarytool)
#   ASC_KEY_PATH, ASC_KEY_ID, ASC_ISSUER_ID App Store Connect API key (overrides the profile)
#   SPARKLE_ACCOUNT                         keychain account of the Sparkle key (default: copilot-model-bridge)
#   SITE_REPO                               repository whose Pages serve the feed (default: olohmann/copilot-model-bridge)
set -euo pipefail

readonly APP_NAME="Copilot Model Bridge"
readonly ARCHIVE_BASE="CopilotModelBridge"
readonly RELEASE_REPO="olohmann/copilot-model-bridge"
readonly SPARKLE_ACCOUNT="${SPARKLE_ACCOUNT:-copilot-model-bridge}"
readonly SITE_REPO="${SITE_REPO:-$RELEASE_REPO}"
readonly FEED_URL="https://copilot-model-bridge.lohmann.io/appcast.xml"
DEVELOPER_ID="${DEVELOPER_ID:-Developer ID Application: Oliver Lohmann (QCRM9T8GD4)}"
NOTARY_PROFILE="${NOTARY_PROFILE:-notarytool}"

mac_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="$(cd "$mac_root/.." && pwd)"
cd "$repo_root"

usage() {
    sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//'
    exit "${1:-0}"
}

step_no=0
step() {
    step_no=$((step_no + 1))
    printf '\n\033[1m[%d/7] %s\033[0m\n' "$step_no" "$*" >&2
}
log() { printf '==> %s\n' "$*" >&2; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

dry_run=0
build_number=""
positional=()
while (($#)); do
    case "$1" in
        --dry-run) dry_run=1 ;;
        --build)
            (($# >= 2)) || die "--build needs a value"
            build_number="$2"
            shift
            ;;
        -h | --help) usage 0 ;;
        -*) die "unknown option: $1" ;;
        *) positional+=("$1") ;;
    esac
    shift
done
((${#positional[@]} == 1)) || usage 1
version="${positional[0]#v}"

tag="v$version"
# Pre-releases (X.Y.Z-beta.N, X.Y.Z-rc.N) are published on the feed's beta
# channel, which only users who include betas receive, and leave the cask alone.
prerelease=0
[[ "$version" == *-* ]] && prerelease=1
build_dir="$mac_root/build"
work_dir="$build_dir/.release-work-$version"
app="$build_dir/$APP_NAME.app"
zip="$build_dir/$ARCHIVE_BASE-$version.zip"
dmg="$build_dir/$ARCHIVE_BASE-$version-arm64.dmg"
dmg_alias="$build_dir/$ARCHIVE_BASE-arm64.dmg"
appcast="$build_dir/appcast.xml"
cask_out="$build_dir/copilot-model-bridge.rb"
release_url="https://github.com/$RELEASE_REPO/releases/tag/$tag"
download_base="https://github.com/$RELEASE_REPO/releases/download/$tag"
sparkle_bin="$build_dir/dd/SourcePackages/artifacts/sparkle/Sparkle/bin"
sign_update="$sparkle_bin/sign_update"

# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() { rm -rf "$work_dir"; }
trap cleanup EXIT

need() {
    local tool
    for tool in "$@"; do
        command -v "$tool" >/dev/null || die "required tool not found: $tool"
    done
}

plist_value() { /usr/libexec/PlistBuddy -c "Print :$2" "$1" 2>/dev/null || true; }

# Sparkle orders updates by CFBundleVersion, so it must grow with the version,
# independent of the repository: MAJOR*10^7 + MINOR*10^5 + PATCH*10^3 + stage,
# where stage is N for beta.N, 500+N for rc.N and 999 for the release itself.
# 2.0.0-beta.4 is 20000004 and 2.0.0 is 20000999 (1.x used commit counts < 100).
version_build_number() {
    local re='^([0-9]+)\.([0-9]+)\.([0-9]+)(-(beta|rc)\.([0-9]+))?$'
    [[ "$1" =~ $re ]] || return 1
    local major=$((10#${BASH_REMATCH[1]})) minor=$((10#${BASH_REMATCH[2]})) patch=$((10#${BASH_REMATCH[3]}))
    local stage=999
    if [[ -n "${BASH_REMATCH[4]}" ]]; then
        stage=$((10#${BASH_REMATCH[6]}))
        ((stage >= 1 && stage < 500)) || return 1
        [[ "${BASH_REMATCH[5]}" == rc ]] && stage=$((500 + stage))
    fi
    ((minor < 100 && patch < 100)) || return 1
    echo $((major * 10000000 + minor * 100000 + patch * 1000 + stage))
}

# Prints a fresh Ed25519 private key (base64 seed) and its public key, one per line.
ed25519_keygen() {
    local source="$work_dir/ed25519.swift"
    cat >"$source" <<'SWIFT'
import CryptoKit
let key = Curve25519.Signing.PrivateKey()
print(key.rawRepresentation.base64EncodedString())
print(key.publicKey.rawRepresentation.base64EncodedString())
SWIFT
    swift "$source"
}

# Sparkle's tools ship as a SwiftPM binary artifact; resolve packages if a build hasn't yet.
ensure_sparkle_tools() {
    [[ -x "$sign_update" && -x "$sparkle_bin/generate_keys" ]] && return
    log "Resolving Swift packages for the Sparkle tools"
    (cd "$mac_root" && xcodegen generate --quiet &&
        xcodebuild -resolvePackageDependencies -project GHCP.xcodeproj -scheme GHCP \
            -derivedDataPath build/dd -quiet >&2)
    [[ -x "$sign_update" ]] || die "Sparkle sign_update not found in $sparkle_bin"
}

# --------------------------------------------------------------------------
step "Preconditions"

[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "not a semantic version: $version"
((dry_run)) && log "DRY RUN: throwaway Sparkle key; no notarization, uploads, or tap push"
((prerelease)) && log "PRE-RELEASE: published on the feed's beta channel; no Homebrew cask update"

need git ditto hdiutil codesign shasum plutil xmllint xcodegen xcodebuild ruby awk
((dry_run)) && need swift
if ((!dry_run)); then
    need gh
    xcrun --find notarytool >/dev/null 2>&1 || die "xcrun notarytool not found (install Xcode)"
    xcrun --find stapler >/dev/null 2>&1 || die "xcrun stapler not found (install Xcode)"
fi

dirty="$(git status --porcelain | grep -v '^?? macos/build/' || true)"
if [[ -n "$dirty" ]]; then
    ((dry_run)) || die "working tree is not clean; commit or stash first"
    warn "working tree is not clean (ignored for --dry-run)"
fi

head_sha="$(git rev-parse HEAD)"
if ((!dry_run)); then
    gh auth status >/dev/null 2>&1 || die "gh is not authenticated (gh auth login)"
    # Annotated tags list the tag object and the peeled commit (^{}); prefer the commit.
    remote_tag="$(git ls-remote origin "refs/tags/$tag" "refs/tags/$tag^{}" |
        awk -v ref="refs/tags/$tag" '{ sha[$2] = $1 } END { print (ref "^{}" in sha) ? sha[ref "^{}"] : sha[ref] }')"
    [[ -n "$remote_tag" ]] || die "tag $tag is not on origin; push it and wait for release.yml"
    [[ "$remote_tag" == "$head_sha" ]] || die "tag $tag on origin is $remote_tag, not HEAD ($head_sha); check out $tag"
    gh release view "$tag" --repo "$RELEASE_REPO" --json tagName >/dev/null 2>&1 ||
        die "GitHub release $tag does not exist yet; wait for release.yml to finish"
else
    if git rev-parse -q --verify "refs/tags/$tag" >/dev/null &&
        [[ "$(git rev-list -n 1 "$tag")" != "$head_sha" ]]; then
        warn "tag $tag exists but does not point at HEAD"
    fi
fi

[[ -n "$build_number" ]] || build_number="$(version_build_number "$version")" ||
    die "no build number for $version (use X.Y.Z, X.Y.Z-beta.N or X.Y.Z-rc.N, or pass --build N)"
[[ "$build_number" =~ ^[0-9]+$ ]] || die "build number must be an integer: $build_number"

rm -rf "$work_dir"
mkdir -p "$work_dir"
chmod 700 "$work_dir"

if [[ "$(security find-identity -v -p codesigning)" == *"\"$DEVELOPER_ID\""* ]]; then
    sign_identity="$DEVELOPER_ID"
else
    ((dry_run)) || die "signing identity not found in keychain: $DEVELOPER_ID"
    sign_identity=""
    warn "signing identity not found ($DEVELOPER_ID); dry run signs ad hoc"
fi

ensure_sparkle_tools
source_public_key="$(plist_value "$mac_root/GHCP/Info.plist" SUPublicEDKey)"
notary_args=()
if ((dry_run)); then
    keypair="$(ed25519_keygen)" || die "could not create a throwaway Ed25519 key"
    sparkle_key_file="$work_dir/sparkle-throwaway.key"
    (umask 077 && printf '%s\n' "${keypair%%$'\n'*}" >"$sparkle_key_file")
    signing_public_key="${keypair##*$'\n'}"
    sparkle_key_args=(--ed-key-file "$sparkle_key_file")
    log "Generated throwaway Sparkle key (public: $signing_public_key)"
else
    if [[ -n "${ASC_KEY_PATH:-}" && -n "${ASC_KEY_ID:-}" && -n "${ASC_ISSUER_ID:-}" ]]; then
        [[ -r "$ASC_KEY_PATH" ]] || die "ASC_KEY_PATH is not readable: $ASC_KEY_PATH"
        notary_args=(--key "$ASC_KEY_PATH" --key-id "$ASC_KEY_ID" --issuer "$ASC_ISSUER_ID")
        log "Notarizing with App Store Connect API key $ASC_KEY_ID"
    else
        notary_args=(--keychain-profile "$NOTARY_PROFILE")
        log "Notarizing with keychain profile '$NOTARY_PROFILE'"
    fi
    xcrun notarytool history "${notary_args[@]}" >/dev/null ||
        die "notarytool credentials do not work (see docs/macos-release.md)"
    signing_public_key="$("$sparkle_bin/generate_keys" --account "$SPARKLE_ACCOUNT" -p 2>/dev/null | tail -n 1)" ||
        die "no Sparkle key in keychain account '$SPARKLE_ACCOUNT' (see docs/macos-release.md)"
    [[ -n "$signing_public_key" ]] || die "could not read the Sparkle public key"
    [[ "$signing_public_key" == "$source_public_key" ]] ||
        die "Sparkle key '$SPARKLE_ACCOUNT' ($signing_public_key) does not match SUPublicEDKey ($source_public_key)"
    sparkle_key_args=(--account "$SPARKLE_ACCOUNT")
    log "Sparkle key from keychain account '$SPARKLE_ACCOUNT' matches SUPublicEDKey"
fi

notarize() {
    local file=$1
    if ((dry_run)); then
        log "[dry-run] skip: xcrun notarytool submit $(basename "$file") --wait"
        return
    fi
    local result rc=0 id status
    result="$work_dir/notary-$(basename "$file").json"
    log "Submitting $(basename "$file") for notarization (this can take a few minutes)"
    xcrun notarytool submit "$file" "${notary_args[@]}" --wait --timeout 30m --output-format json >"$result" || rc=$?
    id="$(plutil -extract id raw -o - "$result" 2>/dev/null || true)"
    status="$(plutil -extract status raw -o - "$result" 2>/dev/null || true)"
    log "Notarization ${id:-?}: ${status:-unknown}"
    if [[ "$status" != Accepted ]]; then
        cat "$result" >&2 || true
        [[ -n "$id" ]] && { xcrun notarytool log "$id" "${notary_args[@]}" >&2 || true; }
        die "notarization failed for $(basename "$file") (status: ${status:-unknown}, exit $rc)"
    fi
}

staple() {
    if ((dry_run)); then
        log "[dry-run] skip: xcrun stapler staple $(basename "$1")"
        return
    fi
    xcrun stapler staple -q "$1"
    xcrun stapler validate -q "$1"
    log "Stapled $(basename "$1")"
}

log "Version $version (build $build_number), tag $tag, HEAD ${head_sha:0:12}"
log "Signing identity: ${sign_identity:-ad hoc}"

# --------------------------------------------------------------------------
step "Build"

rm -f "$zip" "$dmg" "$dmg.sha256" "$dmg_alias" "$appcast" "$cask_out"
DEVELOPER_ID="$sign_identity" VERSION="$version" BUILD_NUMBER="$build_number" \
    "$mac_root/scripts/build-app.sh" >&2
[[ -d "$app" ]] || die "build did not produce $app"

info="$app/Contents/Info.plist"
[[ "$(plist_value "$info" CFBundleShortVersionString)" == "$version" ]] ||
    die "app CFBundleShortVersionString is not $version"
bundle_version="$(plist_value "$info" CFBundleVersion)"
[[ "$bundle_version" == "$build_number" ]] || die "app CFBundleVersion ($bundle_version) is not $build_number"
min_os="$(plist_value "$info" LSMinimumSystemVersion)"
min_os="${min_os:-27.0}"
[[ "$(plist_value "$info" SUFeedURL)" == "$FEED_URL" ]] || die "app SUFeedURL is not $FEED_URL"
app_public_key="$(plist_value "$info" SUPublicEDKey)"
[[ "$app_public_key" == "$source_public_key" ]] || die "app SUPublicEDKey differs from macos/GHCP/Info.plist"
if [[ "$app_public_key" != "$signing_public_key" ]]; then
    ((dry_run)) || die "app SUPublicEDKey does not match the Sparkle signing key; updates would be rejected"
    log "App SUPublicEDKey differs from the throwaway key (expected in a dry run)"
fi
if [[ -n "$sign_identity" ]]; then
    team_id="$(sed -n 's/.*(\([A-Z0-9]\{10\}\))$/\1/p' <<<"$sign_identity")"
    signature_info=$'\n'"$(codesign -dvv "$app" 2>&1)"$'\n'
    [[ "$signature_info" == *$'\n'"TeamIdentifier=$team_id"$'\n'* ]] || die "app is not signed by team $team_id"
    [[ "$signature_info" == *"(runtime)"* ]] || die "app is not signed with the hardened runtime"
fi
log "Built $app (build $bundle_version)"

# --------------------------------------------------------------------------
step "Notarize app and create the update archive"

notarize_zip="$work_dir/$ARCHIVE_BASE-$version-notarize.zip"
ditto -c -k --sequesterRsrc --keepParent "$app" "$notarize_zip"
notarize "$notarize_zip"
staple "$app"
if ((!dry_run)); then
    spctl --assess --type execute -vv "$app" || die "Gatekeeper rejected $app"
fi
ditto -c -k --sequesterRsrc --keepParent "$app" "$zip"
log "Update archive: $zip"

# --------------------------------------------------------------------------
step "Disk image"

if ((dry_run)); then
    DEVELOPER_ID="$sign_identity" VERSION="$version" NOTARY_PROFILE="" ASC_KEY_PATH="" \
        "$mac_root/scripts/package-dmg.sh" >&2
    [[ -n "$sign_identity" ]] || codesign --force --sign - "$dmg"
    log "[dry-run] skip: notarize and staple $(basename "$dmg")"
else
    DEVELOPER_ID="$sign_identity" VERSION="$version" NOTARY_PROFILE="$NOTARY_PROFILE" \
        SKIP_APP_NOTARIZATION=1 REQUIRE_NOTARIZATION=1 \
        "$mac_root/scripts/package-dmg.sh" >&2
    xcrun stapler validate -q "$dmg" || die "$dmg has no stapled ticket"
fi
[[ -f "$dmg" && -f "$dmg.sha256" ]] || die "package-dmg.sh did not produce $dmg"
codesign --verify --strict "$dmg"
cp "$dmg" "$dmg_alias"
log "Disk image: $dmg (alias $(basename "$dmg_alias"))"

# --------------------------------------------------------------------------
step "Sparkle appcast"

zip_length="$(stat -f %z "$zip")"
signature="$("$sign_update" -p "${sparkle_key_args[@]}" "$zip")" || die "sign_update failed"
[[ -n "$signature" ]] || die "sign_update returned no signature"
"$sign_update" --verify "${sparkle_key_args[@]}" "$zip" "$signature" >/dev/null 2>&1 ||
    die "EdDSA signature of $(basename "$zip") does not verify"
log "EdDSA signature verified ($zip_length bytes)"

# Carry over earlier items from the newest release (pre-releases included) that
# has an appcast: each release's appcast holds the whole feed.
previous_items=""
if command -v gh >/dev/null && gh auth status >/dev/null 2>&1; then
    previous_dir="$work_dir/previous"
    for release_tag in $(gh release list --repo "$RELEASE_REPO" --limit 30 --exclude-drafts \
        --json tagName --jq '.[].tagName' 2>/dev/null); do
        rm -rf "$previous_dir"
        if gh release download "$release_tag" --repo "$RELEASE_REPO" --pattern appcast.xml \
            --dir "$previous_dir" >/dev/null 2>&1; then
            xmllint --noout "$previous_dir/appcast.xml" 2>/dev/null || {
                warn "appcast.xml of $release_tag is not well-formed; not merging it"
                break
            }
            previous_items="$(awk -v skip="<sparkle:shortVersionString>$version</sparkle:shortVersionString>" '
                /<item>/ { buf = ""; inside = 1 }
                # Keep each item up to its closing tag; anything after it is not part of the item.
                inside { line = $0; if ((e = index(line, "</item>")) > 0) line = substr(line, 1, e + 6); buf = buf line "\n" }
                /<\/item>/ && inside { inside = 0; if (index(buf, skip) == 0 && n < 9) { printf "%s", buf; n++ } }
            ' "$previous_dir/appcast.xml")"
            log "Carried over $(grep -c '<item>' <<<"$previous_items" || true) item(s) from $release_tag"
            break
        fi
    done
    [[ -n "$previous_items" ]] || log "No earlier appcast items to carry over"
else
    warn "gh is not authenticated; not merging earlier appcast items"
fi

pub_date="$(LC_ALL=C date -u '+%a, %d %b %Y %H:%M:%S +0000')"
channel_element=""
((prerelease)) && channel_element=$'\n            <sparkle:channel>beta</sparkle:channel>'
{
    cat <<EOF
<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" xmlns:dc="http://purl.org/dc/elements/1.1/">
    <channel>
        <title>$APP_NAME</title>
        <link>https://github.com/$RELEASE_REPO</link>
        <description>Updates for $APP_NAME</description>
        <language>en</language>
        <item>
            <title>Version $version</title>
            <pubDate>$pub_date</pubDate>
            <sparkle:version>$bundle_version</sparkle:version>
            <sparkle:shortVersionString>$version</sparkle:shortVersionString>$channel_element
            <sparkle:minimumSystemVersion>$min_os</sparkle:minimumSystemVersion>
            <sparkle:releaseNotesLink>$release_url</sparkle:releaseNotesLink>
            <enclosure url="$download_base/$(basename "$zip")" length="$zip_length" type="application/octet-stream" sparkle:edSignature="$signature"/>
        </item>
EOF
    [[ -n "$previous_items" ]] && printf '%s\n' "$previous_items"
    cat <<EOF
    </channel>
</rss>
EOF
} >"$appcast"
xmllint --noout "$appcast" || die "generated appcast is not well-formed XML"
log "Appcast: $appcast"

# --------------------------------------------------------------------------
step "Publish"

zip_sha="$(shasum -a 256 "$zip" | awk '{ print $1 }')"
dmg_sha="$(awk '{ print $1; exit }' "$dmg.sha256")"
"$mac_root/scripts/update-cask.sh" "$version" "$dmg_sha" --render "$cask_out"

assets=("$zip" "$dmg" "$dmg.sha256" "$dmg_alias" "$appcast")
# The unversioned DMG serves releases/latest/download links, which pre-releases never are.
((prerelease)) && assets=("$zip" "$dmg" "$dmg.sha256" "$appcast")
if ((dry_run)); then
    log "[dry-run] skip: gh release upload $tag $(for a in "${assets[@]}"; do printf '%s ' "$(basename "$a")"; done)--clobber"
    log "[dry-run] skip: gh workflow run pages.yml --repo $SITE_REPO (publishes the feed)"
    if ((prerelease)); then
        log "[dry-run] skip: Homebrew cask (pre-release)"
    elif command -v gh >/dev/null && gh auth status >/dev/null 2>&1; then
        "$mac_root/scripts/update-cask.sh" "$version" "$dmg_sha" --dry-run ||
            warn "could not preview the tap change"
    else
        log "[dry-run] skip: macos/scripts/update-cask.sh $version $dmg_sha"
    fi
else
    gh release upload "$tag" "${assets[@]}" --repo "$RELEASE_REPO" --clobber
    log "Uploaded $((${#assets[@]})) assets to $tag"
    gh workflow run pages.yml --repo "$SITE_REPO" --ref main ||
        die "could not start the website deploy in $SITE_REPO; run its Website workflow to publish the feed"
    log "Website deploy started in $SITE_REPO; it publishes this appcast at $FEED_URL"
    if ((prerelease)); then
        log "Pre-release: Homebrew cask left unchanged"
    else
        "$mac_root/scripts/update-cask.sh" "$version" "$dmg_sha"
    fi
fi

# --------------------------------------------------------------------------
step "Summary"

cat >&2 <<EOF
$APP_NAME $version (build $bundle_version)$( ((dry_run)) && printf ' [dry run]')

App:       $app
Zip:       $zip
           sha256 $zip_sha
DMG:       $dmg
           sha256 $dmg_sha
DMG alias: $dmg_alias
Appcast:   $appcast
Cask:      $cask_out

Release:   $release_url
EOF
if ((prerelease)); then
    echo "Download:  https://github.com/$RELEASE_REPO/releases/download/$tag/$(basename "$dmg") (pre-release: beta channel)" >&2
else
    echo "Download:  https://github.com/$RELEASE_REPO/releases/latest/download/$(basename "$dmg_alias")" >&2
fi
echo "Feed:      $FEED_URL" >&2
