#!/usr/bin/env bash
# Copies the Sparkle feed into a staged website: the appcast.xml of the newest
# release (pre-releases included) that has one. macos/scripts/release.sh uploads
# the whole feed with every release, so the newest appcast is the current feed.
set -euo pipefail

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

[[ $# -eq 2 ]] || die "usage: scripts/fetch-appcast.sh <owner/repo> <site-directory>"
repo="$1" site="$2"
[[ -d "$site" ]] || die "not a directory: $site"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

for tag in $(gh release list --repo "$repo" --limit 30 --exclude-drafts --json tagName --jq '.[].tagName'); do
    if gh release download "$tag" --repo "$repo" --pattern appcast.xml --dir "$work/$tag" >/dev/null 2>&1; then
        python3 - "$work/$tag/appcast.xml" <<'PY' || die "appcast.xml of $tag is not a valid feed"
import sys, xml.etree.ElementTree as ET
items = ET.parse(sys.argv[1]).getroot().findall("./channel/item")
assert items and all(i.find("enclosure") is not None for i in items)
PY
        cp "$work/$tag/appcast.xml" "$site/appcast.xml"
        printf '✓ Update feed from %s\n' "$tag"
        exit 0
    fi
done
# Without a feed the site still deploys; the app reports update errors until a
# release with an appcast exists.
echo "::warning::no release of $repo has an appcast.xml; the site has no update feed"
