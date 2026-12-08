# Code signing + notarization

Operator runbook for the macOS Tauri client. The release workflow
(`.github/workflows/release-desktop.yml`) ALWAYS builds + uploads a
DMG; if the Apple secrets below are present it takes the SIGNED +
notarized path, otherwise it ships an unsigned ad-hoc-signed DMG that
users can open via right-click → Open (Gatekeeper warns once).

## DMG build path (works in CI + locally, signed or unsigned)

Tauri 2.10.x's built-in DMG bundler invokes `bundle_dmg.sh` which
runs an AppleScript step to position icons inside the DMG window. On
macOS Sequoia and on `macos-latest` GitHub runners that AppleScript
times out with `-1712` (Automation→Finder permission denied).

Workaround: `clients/desktop/scripts/build-dmg.sh` runs
`tauri build --bundles app,dmg` (tolerating the AppleScript failure —
it still seeds `bundle_dmg.sh` + `icon.icns` into the bundle dir),
then re-invokes `bundle_dmg.sh --sandbox-safe` directly. The
`--sandbox-safe` flag skips the icon-positioning AppleScript; Finder
arranges both icons (hopssh.app + Applications symlink) on its own
default grid which is perfectly legible for drag-to-install.

Run with `npm run build:dmg` from `clients/desktop/`. Output:
- `bundle/dmg/hopssh_<version>_aarch64.dmg` — version-stamped
- `bundle/dmg/hopssh-macos-aarch64.dmg` — stable name; the
  `/download/desktop/{asset}` server endpoint redirects to this on
  the latest release tag.

---

## What you need

1. **Apple Developer Program account** — $99/year. Apply at
   <https://developer.apple.com/programs/>. New-org review can take
   1–4 weeks; budget accordingly. Personal accounts (Individual
   tier) work but the cert says your name not "hopssh", which looks
   amateur in the Gatekeeper dialog.
2. **Developer ID Application certificate** — issued by Apple after
   the account is approved. Generate from
   <https://developer.apple.com/account/resources/certificates>.
   This is the **distribution** cert, not the Mac App Store one;
   we bypass the App Store entirely.
3. **App-specific password for `notarytool`** — generate at
   <https://account.apple.com/account/manage> → "App-Specific
   Passwords". Used so we don't store your real Apple-ID password.
The app's updates are signed with a different key, which the owner makes
with `scripts/release-keys.sh` (see "The app's updates" below).

---

## Adding the secrets to GitHub Actions

Repository → Settings → Secrets and variables → Actions → New repository
secret. Add EACH of these (case-sensitive name):

| Secret name | Value |
|---|---|
| `APPLE_DEVELOPER_ID_CERT_P12` | base64-encoded `.p12` of the cert: `base64 -i certificate.p12 \| pbcopy` then paste |
| `APPLE_DEVELOPER_ID_CERT_PASS` | password used when exporting the `.p12` |
| `APPLE_NOTARY_APPLE_ID` | the Apple ID email |
| `APPLE_NOTARY_TEAM_ID` | 10-char Team ID from the developer portal |
| `APPLE_NOTARY_APP_PASSWORD` | the app-specific password for notarytool |

Once all 5 are present, the next pushed `v*` tag triggers the full
sign + notarize + DMG + upload-to-release pipeline.

---

## The app's updates

Not with Tauri's signer and not with these secrets:
[`docs/wiki/decisions/update-signing.md`](../../docs/wiki/decisions/update-signing.md).
In short: `scripts/release-keys.sh` makes the desktop key (minisign,
Ed25519), puts its private half in the secrets of the environment
`release-signing` (`HOPSSH_DESKTOP_KEY`, `HOPSSH_DESKTOP_KEY_PASSWORD`) and
its public half in `src-tauri/updater.pub`, which `build.rs` compiles into
the app. The job `sign-desktop` of `release-desktop.yml` signs each update
file; the app asks the control plane it is enrolled with
(`/desktop/update`) and installs only what the key signed for the version
it was offered. Without `updater.pub` the app is built with in-app updates
off, and a release without the key gets no desktop files.

---

## Smoke verification (post-first-signed-release)

After the workflow completes for the first signed tag:

1. Download the DMG from the GitHub release.
2. Open it on a fresh Mac that doesn't trust your Developer ID yet.
3. Drag to Applications, double-click. Gatekeeper should NOT show
   "unidentified developer" — only the standard "downloaded from
   internet" warning, which goes away after first launch.
4. `codesign --verify --deep --strict --verbose=2 /Applications/hopssh.app`
5. `spctl --assess --verbose=4 /Applications/hopssh.app`
6. `xcrun stapler validate /Applications/hopssh.app`
7. All three commands should exit 0 with no errors.

---

## When the cert is missing

The `release-desktop.yml` workflow's `preflight` job detects missing
secrets and emits a CI warning instead of failing. So:

- **No Apple Developer account yet**: CI runs preflight, prints "skipping signed-build job", exits green. The `release.yml` workflow continues to ship the cross-platform CLI binaries unaffected.
- **Apple account in review**: same — preflight skips silently.
- **Approved + cert obtained but not yet uploaded as secrets**: same as above.
- **All secrets present**: full sign + notarize + DMG happens.

This means committing the workflow scaffold today is safe even though
no signing happens yet. The moment the secrets land, the next tag
triggers a full signed release.
