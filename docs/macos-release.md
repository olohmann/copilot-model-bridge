# Releasing the macOS app

The macOS app (**Copilot Model Bridge**) is signed, notarized, and published from your Mac, not from CI.
Each `v*` tag first runs `.github/workflows/release.yml`, which creates the GitHub release with the server
binaries, the Docker image, and the Helm chart. Then `macos/scripts/release.sh` builds the app and attaches
these assets to that release:

| Asset | Purpose |
| --- | --- |
| `CopilotModelBridge-<version>.zip` | Notarized, stapled app; the Sparkle update archive |
| `CopilotModelBridge-<version>-arm64.dmg` (+ `.sha256`) | Signed, notarized, stapled disk image; used by the Homebrew cask |
| `CopilotModelBridge-arm64.dmg` | The same DMG under a stable name, for `releases/latest/download/…` links |
| `appcast.xml` | Sparkle feed with the EdDSA signature, served from `releases/latest/download/appcast.xml` |

The app's `SUFeedURL` is `https://github.com/olohmann/copilot-model-bridge/releases/latest/download/appcast.xml`.
That URL always points at the **latest** release, so run `release.sh` for every stable tag. A stable tag
without the macOS assets breaks the feed until a release that has them becomes the latest again.

**Pre-releases** (`vX.Y.Z-beta.N`, any version with a `-`) never become the latest release: the workflow
publishes them as GitHub pre-releases, and `release.sh` uploads only the zip and the versioned DMG (with its
`.sha256`), without `appcast.xml` or a Homebrew cask update. Stable users are never offered them. Testers
install the DMG by hand; the next stable release reaches them through the normal feed, because its build
number is higher. Docker pre-release images get only their exact version tag, and Helm skips pre-release
charts unless `--devel` or `--version` is given.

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
2. Builds the app with `build-app.sh`, signed with Developer ID and the hardened runtime. The build number
   (`CFBundleVersion`, `sparkle:version`) is the commit count of `HEAD`. Override it with `--build N`, but it
   must always increase.
3. Notarizes and staples the app, then zips the stapled app as the Sparkle archive.
4. Builds the DMG with `package-dmg.sh`, then signs, notarizes, and staples it and checks it with `spctl`.
5. Writes `appcast.xml`: a new item for this version (EdDSA signature from `sign_update`, verified with
   `sign_update --verify`) followed by up to nine older items from the newest release that has an appcast.
   It validates the file with `xmllint`.
6. Uploads the assets with `gh release upload --clobber` and updates the Homebrew cask.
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
curl -sL https://github.com/olohmann/copilot-model-bridge/releases/latest/download/appcast.xml | xmllint --format -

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
(`gh release delete-asset vX.Y.Z <asset>`). The feed then breaks until the next release, so ship the fix
soon. Revert the cask commit in `olohmann/homebrew-tap` too.

## Notes

The app bundles only `copilot-model-bridge`. It authenticates with the user's GitHub CLI (`gh`) login, which the app
finds on the system and does not bundle; the Homebrew cask declares `depends_on formula: "gh"`.
