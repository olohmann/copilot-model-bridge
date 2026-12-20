#!/usr/bin/env bash
# Renders marketing screenshots of the real SwiftUI views with fictional
# sample data (no server, network or user data involved).
#
#   macos/scripts/render-screenshots.sh [outdir]   # default: docs/images
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
MACOS="$ROOT/macos"
OUT="${1:-$ROOT/docs/images}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
DD="$MACOS/build/dd"
APP="$DD/Build/Products/Debug/Copilot Model Bridge.app"

cd "$MACOS"
xcodegen generate --quiet
xcodebuild -project GHCP.xcodeproj -scheme GHCP -configuration Debug -derivedDataPath "$DD" -destination 'platform=macOS,arch=arm64' build -quiet

"$APP/Contents/MacOS/Copilot Model Bridge" --render-screenshots "$OUT"

expected=(popover icon)
for pane in requests models health; do expected+=("activity-$pane"); done
expected+=(models settings-integrations settings-agents)
missing=0
files=()
for name in "${expected[@]}"; do
  variants=("$name-light" "$name-dark")
  [ "$name" = icon ] && variants=(icon)
  for v in "${variants[@]}"; do
    f="$OUT/$v.png"
    files+=("$f")
    if [ ! -s "$f" ] || [ "$(head -c 8 "$f" | xxd -p)" != "89504e470d0a1a0a" ]; then
      echo "error: missing or invalid $f" >&2
      missing=1
    fi
  done
done
[ "$missing" = 0 ] || exit 1

if command -v pngcrush >/dev/null; then
  for f in "${files[@]}"; do pngcrush -q -ow "$f"; done
fi
echo "Screenshots in $OUT"
