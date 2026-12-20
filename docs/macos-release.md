# Releasing the macOS app

The macOS app (**Copilot Model Bridge**) is signed, notarized, and published from your Mac, not from CI.
Each `v*` tag first runs `.github/workflows/release.yml`, which creates the GitHub release with the server
binaries, the Docker image, and the Helm chart. Then `macos/scripts/release.sh` builds the app, attaches
these assets to that release, and redeploys the website, which publishes the update feed:

| Asset | Purpose |
| --- | --- |
| `CopilotModelBridge-<version>.zip` | Notarized, stapled app; the Sparkle update archive |
| `CopilotModelBridge-<version>-arm64.dmg` (+ `.sha256`) | Signed, notarized, stapled disk image; used by the Homebrew cask |
| `CopilotModelBridge-arm64.dmg` | The same DMG under a stable name, for `releases/latest/download/…` links (stable releases only) |
| `appcast.xml` | The whole Sparkle feed, with this version's item and EdDSA signature first |

## The update feed

The app's `SUFeedURL` is `https://copilot-model-bridge.lohmann.io/appcast.xml`, on the website rather than
on a GitHub release, so updates keep working across repository moves and while only pre-releases exist.
The Website workflow (`pages.yml`) publishes the `appcast.xml` of the newest release that has one
(`scripts/fetch-appcast.sh`); `release.sh` starts that workflow after uploading. Every appcast holds the
whole feed: the new item plus up to nine items carried over from the previous appcast.

**Pre-releases** (`vX.Y.Z-beta.N`, `vX.Y.Z-rc.N`) are GitHub pre-releases and never the latest release. Their
feed items carry `<sparkle:channel>beta</sparkle:channel>`. The app offers them only with **Settings →
Updates → Include beta versions**, which is on by default in beta builds and off in stable ones, so stable
users are never offered a beta and testers get each next beta, then the stable release. Pre-releases leave
the Homebrew cask alone. Docker pre-release images get only their exact version tag, and Helm skips
pre-release charts unless `--devel` or `--version` is given.

**Build numbers** (`CFBundleVersion`, `sparkle:version`), which Sparkle uses to order updates, come from the
version: `MAJOR·10⁷ + MINOR·10⁵ + PATCH·10³ + stage`, where stage is N for `beta.N`, 500+N for `rc.N` and
999 for the release (2.0.0-beta.4 is 20000004, 2.0.0 is 20000999). They grow with the version in any
repository; 1.x used commit counts (1.1.0 is build 35).

## One-time setup

The Sparkle tools come from the Sparkle package. They exist after one build (or after `release.sh` resolves
the packages):

```sh
macos/scripts/build-app.sh
SPARKLE_BIN=macos/build/dd/SourcePackages/artifacts/sparkle/Sparkle/bin
```

### 1. Developer ID certificate

Install the "Developer ID Application: Oliver Lohmann (QCRM9T8GD4)" certificate with its private key in the
login keychain (Xcode → Settings → Accounts → Manage Certificates). Then check it:

```sh
security find-identity -v -p codesigning | grep QCRM9T8GD4
```

To use a different identity, set `DEVELOPER_ID`.

### 2. Notarization credentials

Store a keychain profile named `notarytool`. It prompts for an app-specific password from
account.apple.com.

```sh
xcrun notarytool store-credentials notarytool --apple-id <apple-id> --team-id QCRM9T8GD4
xcrun notarytool history --keychain-profile notarytool   # check
```

Set `NOTARY_PROFILE` to use another profile name. Alternatively, export `ASC_KEY_PATH`, `ASC_KEY_ID`, and
`ASC_ISSUER_ID` for an App Store Connect API key; they take precedence over the profile.

### 3. Sparkle signing key

The private EdDSA key is stored in the login keychain under the account `copilot-model-bridge`. Its public
key is `SUPublicEDKey` in `macos/project.yml` (and therefore `macos/GHCP/Info.plist`):
`4lOZqcAvOC2x/8EjChwRaPGq8Zhoe59NGpy1knhUsU4=`.

```sh
"$SPARKLE_BIN/generate_keys" --account copilot-model-bridge -p   # prints the public key
```

`release.sh` refuses to publish if this key differs from `SUPublicEDKey`.

**Back up the private key.** Without it, no installed copy can ever auto-update again: Sparkle rejects
updates signed with any other key.

```sh
"$SPARKLE_BIN/generate_keys" --account copilot-model-bridge -x key.txt
# Store the contents of key.txt in your password manager, then:
rm key.txt
```

To restore the key on a new Mac, save it to `key.txt` and import it:

```sh
"$SPARKLE_BIN/generate_keys" --account copilot-model-bridge -f key.txt && rm key.txt
```

The keychain may ask you to allow `generate_keys` and `sign_update` to access the key. Choose
**Always Allow**.

### 4. GitHub CLI

`gh auth status` must show an account that can upload release assets to `olohmann/copilot-model-bridge`
and push to `olohmann/homebrew-tap`. Git commits in the tap use your configured `user.name` and
`user.email`.

## Cutting a release

1. Commit everything and push to `main`. `release.sh` requires a clean working tree.
2. Tag and push:

   ```sh
   git tag -a vX.Y.Z -m "vX.Y.Z"
   git push origin vX.Y.Z
   ```

3. Wait for the Release workflow to publish the GitHub release `vX.Y.Z`:
   `gh run watch "$(gh run list --workflow release.yml --limit 1 --json databaseId --jq '.[0].databaseId')"`.
4. With `vX.Y.Z` checked out (it must be `HEAD`), run:

   ```sh
   macos/scripts/release.sh X.Y.Z      # or: make mac-release VERSION=X.Y.Z
   ```

The script:

1. Checks the preconditions: clean tree, the tag on origin points at `HEAD`, the GitHub release exists,
   the signing identity, the notary credentials, `gh` login, and a Sparkle key that matches `SUPublicEDKey`.
2. Builds the app with `build-app.sh`, signed with Developer ID and the hardened runtime, with the build
   number derived from the version (see [The update feed](#the-update-feed)). Override it with `--build N`,
   but it must always increase.
3. Notarizes and staples the app, then zips the stapled app as the Sparkle archive.
4. Builds the DMG with `package-dmg.sh`, then signs, notarizes, and staples it and checks it with `spctl`.
5. Writes `appcast.xml`: a new item for this version (EdDSA signature from `sign_update`, verified with
   `sign_update --verify`; beta channel for pre-releases) followed by up to nine older items from the newest
   release that has an appcast. It validates the file with `xmllint`.
6. Uploads the assets with `gh release upload --clobber`, starts the Website workflow of `SITE_REPO`
   (default: this repository) to publish the feed, and, for stable releases, updates the Homebrew cask.
7. Prints a summary with the asset paths, checksums, and the feed URL.

All outputs are in `macos/build/`. If a run fails, fix the cause and run the same command again. Uploads use
`--clobber`, and a cask that is already up to date is left alone.

## Dry run

```sh
macos/scripts/release.sh X.Y.Z --dry-run    # or: make mac-release-dry VERSION=X.Y.Z
```

The dry run does everything except notarizing, uploading, and pushing to the tap. The tag and the release
do not need to exist, and a dirty tree only produces a warning. It signs with Developer ID if the identity
is in the keychain, otherwise ad hoc. It signs the appcast with a throwaway Sparkle key, so the
`SUPublicEDKey` match check is skipped. If `gh` is logged in, it also merges older appcast items and shows
the cask diff against a fresh clone of the tap.

## Homebrew tap

`macos/scripts/update-cask.sh <version> <dmg-sha256>` clones `olohmann/homebrew-tap`, writes
`Casks/copilot-model-bridge.rb` from `macos/packaging/copilot-model-bridge.rb`, checks it with `ruby -c`,
commits `copilot-model-bridge <version>`, and pushes. `release.sh` runs it for you.

- `--dry-run` shows the diff without committing.
- `--render FILE` only writes the cask to `FILE`.

The cask points at `CopilotModelBridge-<version>-arm64.dmg`, needs Apple silicon and macOS 27, quits the
app before uninstalling, and sets `auto_updates true` because Sparkle updates the app in place.

```sh
brew update && brew install --cask olohmann/tap/copilot-model-bridge
```

## Verifying a release

```sh
curl -sL https://copilot-model-bridge.lohmann.io/appcast.xml | xmllint --format -   # after the Website run

gh release download vX.Y.Z --pattern 'CopilotModelBridge-*-arm64.dmg'
xcrun stapler validate CopilotModelBridge-X.Y.Z-arm64.dmg
spctl -a -vv -t open --context context:primary-signature CopilotModelBridge-X.Y.Z-arm64.dmg
# after installing:
spctl -a -vv "/Applications/Copilot Model Bridge.app"   # expect: source=Notarized Developer ID
```

To test Sparkle, install the previous version and choose **Check for Updates…**.

## Rollback

Sparkle does not downgrade. To fix a bad app release, ship a new version with a higher build number. Never
reuse a version or build number. To pull a release before users update, delete its macOS assets
(`gh release delete-asset vX.Y.Z <asset>`, including `appcast.xml`) and rerun the Website workflow: the feed
falls back to the previous release's appcast. Revert the cask commit in `olohmann/homebrew-tap` too.

## Notes

The app bundles only `copilot-model-bridge`. It authenticates with the user's GitHub CLI (`gh`) login, which the app
finds on the system and does not bundle; the Homebrew cask declares `depends_on formula: "gh"`.
