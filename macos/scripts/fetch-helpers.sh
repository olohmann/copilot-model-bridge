#!/usr/bin/env bash
# Builds the bundled helper for Copilot Model Bridge.app into macos/build/helpers:
#   copilot-model-bridge  the Go proxy (darwin/arm64)
# The server authenticates with the user's GitHub CLI (gh) login; gh is not bundled.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="${ROOT}/macos/build/helpers"
VERSION="${VERSION:-dev}"

mkdir -p "${OUT}"
rm -f "${OUT}/copilot"

echo "==> Building copilot-model-bridge ${VERSION} (darwin/arm64)"
(cd "${ROOT}" && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 \
  go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "${OUT}/copilot-model-bridge" ./cmd/server)
echo "==> Helper ready in ${OUT}"
