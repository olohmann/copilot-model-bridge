#!/usr/bin/env bash
# Point the Homebrew cask at a released version of Copilot Model Bridge.
#
# Usage: macos/scripts/update-cask.sh <version> <dmg-sha256> [--dry-run] [--render FILE] [--tap OWNER/REPO]
#
# Default: clone the tap with gh, write Casks/copilot-model-bridge.rb from
# macos/packaging/copilot-model-bridge.rb, commit with your git identity, and push.
# --dry-run clones and shows the diff but does not commit or push.
# --render only writes the cask to FILE and touches nothing remote.
set -euo pipefail

mac_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
template="$mac_root/packaging/copilot-model-bridge.rb"
cask_path="Casks/copilot-model-bridge.rb"
tap_repo="${TAP_REPO:-olohmann/homebrew-tap}"

usage() {
    sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'
    exit "${1:-0}"
}

log() { printf '==> %s\n' "$*" >&2; }
die() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

dry_run=0
render=""
positional=()
while (($#)); do
    case "$1" in
        --dry-run) dry_run=1 ;;
        --render)
            (($# >= 2)) || die "--render needs a file"
            render="$2"
            shift
            ;;
        --tap)
            (($# >= 2)) || die "--tap needs OWNER/REPO"
            tap_repo="$2"
            shift
            ;;
        -h | --help) usage 0 ;;
        -*) die "unknown option: $1" ;;
        *) positional+=("$1") ;;
    esac
    shift
done
((${#positional[@]} == 2)) || usage 1

version="${positional[0]#v}"
sha="${positional[1]}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "not a semantic version: $version"
[[ "$sha" =~ ^[0-9a-f]{64}$ ]] || die "not a sha256 hex digest: $sha"
[[ -f "$template" ]] || die "missing cask template: $template"

# Writes the template to $1 with this version and checksum.
write_cask() {
    local file=$1
    mkdir -p "$(dirname "$file")"
    sed -E \
        -e "1,/^  version \"/ s/^  version \".*\"/  version \"$version\"/" \
        -e "1,/^  sha256 / s/^  sha256 .*/  sha256 \"$sha\"/" \
        "$template" >"$file"
    grep -q "^  version \"$version\"$" "$file" || die "could not set the version in $file"
    grep -q "^  sha256 \"$sha\"$" "$file" || die "could not set the sha256 in $file"
    ruby -c "$file" >/dev/null || die "cask is not valid Ruby: $file"
}

command -v ruby >/dev/null || die "ruby not found (needed for ruby -c)"

if [[ -n "$render" ]]; then
    write_cask "$render"
    log "Rendered cask for $version: $render"
    exit 0
fi

command -v gh >/dev/null || die "gh not found"
gh repo view "$tap_repo" --json name >/dev/null 2>&1 || die "tap repository $tap_repo is missing or not accessible"

work="$mac_root/build/.tap-$$"
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() { rm -rf "$work"; }
trap cleanup EXIT
rm -rf "$work"

log "Cloning $tap_repo"
gh repo clone "$tap_repo" "$work" -- --quiet --depth 1

write_cask "$work/$cask_path"
cd "$work"

if git ls-files --error-unmatch "$cask_path" >/dev/null 2>&1 && git diff --quiet -- "$cask_path"; then
    log "Cask already at $version; nothing to do"
    exit 0
fi

git add -- "$cask_path"
git --no-pager diff --cached --stat -- "$cask_path" >&2
git --no-pager diff --cached -- "$cask_path" >&2

if ((dry_run)); then
    log "[dry-run] skip: commit and push $cask_path to $tap_repo"
    exit 0
fi

[[ -n "$(git config user.email || true)" ]] || die "no git user.email configured; set your git identity first"

git commit --quiet -F - <<EOF
copilot-model-bridge $version

Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>
Copilot-Session: 5f14a574-9aae-40a9-b8bc-f7c282a8f0ae
EOF

# gh supplies credentials for clone; pass the same helper explicitly for push.
git_auth=(-c credential.helper= -c 'credential.helper=!gh auth git-credential')
branch="$(git rev-parse --abbrev-ref HEAD)"
for attempt in 1 2 3; do
    if git "${git_auth[@]}" push --quiet origin "HEAD:$branch"; then
        log "Pushed copilot-model-bridge $version to $tap_repo ($branch)"
        exit 0
    fi
    log "Push rejected (attempt $attempt); rebasing on origin/$branch"
    git "${git_auth[@]}" pull --quiet --rebase origin "$branch"
done
die "could not push to $tap_repo"
