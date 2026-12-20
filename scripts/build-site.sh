#!/usr/bin/env bash
# Stages the landing page for GitHub Pages and validates it.
set -euo pipefail

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

[[ $# -eq 1 ]] || die "usage: scripts/build-site.sh <empty-output-directory>"
command -v python3 >/dev/null 2>&1 || die "python3 is required"

output="$1"
mkdir -p "$output"
[[ -z "$(find "$output" -mindepth 1 -print -quit)" ]] || die "output directory must be empty: $output"

cp "$REPO_ROOT/site/index.html" "$REPO_ROOT/site/styles.css" "$REPO_ROOT/site/robots.txt" \
    "$REPO_ROOT/site/sitemap.xml" "$REPO_ROOT/site/CNAME" "$output/"
mkdir "$output/images"
for image in icon popover-light popover-dark \
    activity-requests-light activity-requests-dark \
    activity-models-light activity-models-dark \
    settings-integrations-light settings-integrations-dark; do
    source_image="$REPO_ROOT/docs/images/$image.png"
    [[ -f "$source_image" ]] || die "missing screenshot: docs/images/$image.png"
    cp "$source_image" "$output/images/"
done

python3 "$REPO_ROOT/scripts/check_site.py" "$output"
printf '✓ Website staged in %s\n' "$output"
