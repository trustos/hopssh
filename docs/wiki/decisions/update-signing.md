---
type: decision
title: Updates are signed, with one key for hop-agent and hop-server and one for the desktop app
status: accepted
last_compiled: 2026-12-13
sources:
  - internal/selfupdate/selfupdate.go
  - internal/selfupdate/desktop.go
  - internal/release/keys.go
  - internal/api/distribution.go
  - .github/workflows/release.yml
  - .github/workflows/release-desktop.yml
  - clients/desktop/src-tauri/tauri.conf.json
  - clients/desktop/src-tauri/src/lib.rs
---

# Updates are signed, with one key for hop-agent and hop-server and one for the desktop app

**TL;DR.** Every release signs its `SHA256SUMS` with a release key (minisign, Ed25519). `hop-agent update` and `hop-server update` install nothing that this key has not signed for that exact version. The public half is compiled into the binary. The desktop app's updater files are signed with a second key, whose public half is compiled into the app from `clients/desktop/src-tauri/updater.pub`. The app gets its updates through the control plane it is enrolled with, and installs only files signed for the version it was offered. The keys are made and held by the owner; CI signs in a job that has the key and cannot write the release.

**Built (2026-12-08):** both halves. The release key: the check in `internal/selfupdate`, the route on the control plane, the `sign` job and `scripts/release-keys.sh`. The desktop key: `/desktop/update` on the control plane, the jobs `sign-desktop` and `publish-desktop`, and the app's in-app install. The owner made the keys on 2026-12-09 with `scripts/release-keys.sh --replace` (release key `786F3336BF270377`, desktop key `EA658F5187F071EB`, as their `.pub` files name them), in place of the hand-made ones of 2026-12-08, which signed nothing; every release from then on is signed, and waits for an approval of `release-signing` in both runs, which `make release` gives from the owner's machine.

**First signed release: v0.11.36 (2026-12-09),** by `make release`: both runs were approved from the owner's machine, its `SHA256SUMS.minisig` verifies against `internal/selfupdate/keys/hopssh-release.pub`, and hopssh.com offers it to the desktop apps of all five platforms (log 2026-12-09).

## Context

Before this change:

- **`hop-agent update` / `hop-server update`** download the binary and `SHA256SUMS` from the control plane (GitHub when it has no copy) and compare the two. That only catches a broken download. Whoever can serve both, or upload to a GitHub release, can push a binary that runs as root on every device that updates. That includes a stolen control plane, a stolen token with `contents: write`, or a compromised step in a release job that uploads.
- **What signing changes:** the path from the release job to the device (control plane, GitHub's release files, the upload) can no longer choose what is installed. It does not make the build trustworthy: the key signs what the build jobs made (see Not covered).
- **The desktop app** has `tauri-plugin-updater` registered and never used. Its public key is a placeholder, its endpoint (`releases.hopssh.com`) does not resolve, and no release has a `.sig`. Install on a Mac runs `install-mac.sh` from the control plane in Terminal, as root. That script checks the DMG against a `.sha256` from the same place. Windows and Linux open `/download`.

## Decisions (the owner's, 2026-12-08)

1. **Yes:** the desktop updater gets its own signing key and is finished: CI signs, the app downloads through the control plane and refuses what is not signed.
2. **Yes:** a separate release key for hop-agent and hop-server, compiled in. `SHA256SUMS` is signed outside the job that uploads, with a key that is not the desktop key. This one matters most: the agent runs as root on servers.
3. **No, for now:** Windows Authenticode. **No, for now:** Linux package signing (GPG). **No, for now:** a license file.

## The release key (hop-agent, hop-server)

- **Format:** [minisign](https://jedisct1.github.io/minisign/), Ed25519. It is the format Tauri's updater uses, so one tool serves both keys, and anyone can check a download by hand: `minisign -Vm SHA256SUMS -P <public key>`.
- **What is signed:** `SHA256SUMS`, as `SHA256SUMS.minisig` in the same release. The trusted comment (signed too) is `hopssh <tag> SHA256SUMS`.
- **Checked by:** `internal/selfupdate`, before anything is replaced. The signature must verify with a compiled-in key, its trusted comment must name the version being installed, and the binary's hash must be the one the signed file lists for it. If any of this fails, nothing is replaced. A version that is not a release tag (`vX.Y.Z`, so a dev build) has no signature and is not installed.
- **Keys:** `internal/selfupdate/keys/*.pub`, embedded at build time. More than one may be there, so a key can be replaced: agents of release N trust the old and the new key, release N+1 is signed with the new one.
- **Fetched from:** the control plane (`/download/SHA256SUMS.minisig?version=`), and from GitHub when the control plane is older and has no such route. Where it comes from does not matter: the key decides.
- **No downgrade:** a control plane cannot offer an older release as a newer one. The signed comment ties the file to its tag, and the update a control plane offers only goes up. `hop-agent update --version` installs an older signed release when an operator asks for it.

## The desktop key

- **Format:** minisign as well. Tauri's `.sig` is the base64 of a `.minisig` file, and the key the plugin takes is the base64 of a `.pub` file. `build.rs` compiles in that of `src-tauri/updater.pub` (`tauri.conf.json` has an empty `pubkey`); without the file the app is built with in-app updates off.
- **What is signed:** each file the updater installs, as `<file>.sig` in the release. The trusted comment is `timestamp:<unix>\tfile:<file>\tversion:<X.Y.Z>`, and the app sets `requireSignedVersion`, so the version it is offered must be the version that was signed.
  - macOS: `hopssh-macos-aarch64.app.tar.gz`, made after the bundle is re-signed. The DMG stays for first installs.
  - Windows: `hopssh-windows-<arch>-setup.exe` and `hopssh-windows-<arch>.msi`.
  - Linux: `hopssh-linux-<arch>.AppImage`, `.deb` and `.rpm`.
- **Where updates come from:** the control plane: `GET /desktop/update?target=…&arch=…&bundle=…&current=…`, which the plugin fills in. The answer is 204 when there is nothing newer (or the control plane has no list from GitHub yet). Otherwise it is 200 with the version, a URL on the control plane (`/download/desktop/<file>?version=<tag>`, redirected to GitHub), and the content of `<file>.sig` from the same release. A release is offered only when it has both the file and its `.sig`. The control plane reads each `.sig` at most once a minute, so a release uploaded again is offered with its new signature; when a read fails, the signature read before is kept. A `.sig` it has never read, or that is not one line of base64 of a minisign signature, gets 502 (the plugin's base64 refuses line ends). A platform no release builds an update for gets 404. The app builds the address from the control plane it is enrolled with, as it does for the version check. Tests: `internal/api/desktop_update_test.go`.
- **The app's version** comes from the tag at build time (`clients/desktop/scripts/set-version.mjs`, in each build job). Until now it was 0.1.0 in every build, which would make every release look newer.
- **Install:** the plugin downloads the file, checks the signature and the version, and installs. On macOS it swaps the bundle (with an admin prompt only if the user cannot write `/Applications/hopssh.app`). On Windows it runs the installer, after the app stops its own agent. On Linux it replaces the AppImage, or installs the `.deb` / `.rpm` through `pkexec`. Then the app starts again.
- **When the app checks** (2026-12-13): ten seconds after launch, and while it keeps running every six hours of wall clock: a 15-minute tick that reads `Date.now()`, and a look when the window gains focus or becomes visible (a six-hour timer would not count the hours a Mac sleeps). A check may take 30 s. A failed one keeps the offer and its banner, and is retried about 15 minutes later. A banner the user dismissed stays down for that version until the app restarts; a newer version shows it again. Nothing installs by itself: the banner's Install and Settings are the only installs. Tests: `clients/desktop/tests/update-schedule.test.mjs`, and the tripwires in `src-tauri/src/lib.rs`.
- **The background service on macOS:** `install-mac.sh` also copied the new hop-agent to `/usr/local/bin`. After an update the app now does that itself, with one admin prompt, unless the service's agent is a newer release (the same rule as `install-mac.sh` and "Keep connected in the background").
- **Only signed, once the app has the key:** an app with the key compiled in, enrolled with an https control plane, never runs the installer script. When no signed update is offered, or the check fails (a control plane older than `/desktop/update`, an unreadable `.sig`), Settings says why and offers the download page; installing from there is the user's own step. Otherwise whoever can drop or spoil a release's `.sig` would get an unsigned file installed through `install-mac.sh`.
- **Not through the plugin:** an app without the key, and a control plane on plain http (the plugin wants https). There Install in Settings runs the control plane's installer as before (`install-mac.sh` on a Mac, `/download` elsewhere). Apps from before the signed updater keep using both, and both stay.

## Release jobs

- **hop-agent and hop-server (`release.yml`):** a `sign` job gets the built binaries, writes `SHA256SUMS` and signs it with minisign from Ubuntu's archive. It is the only job with the key (environment `release-signing`), and its token cannot write the release. The `release` job checks `SHA256SUMS` against the binaries and the signature against the keys in the repository, before it uploads anything. It uploads the binaries, then `SHA256SUMS.minisig`, then `SHA256SUMS` and `install.sh` last. `release-mark-latest.sh` requires the `.minisig`.
- **The desktop (`release-desktop.yml`):** the build jobs no longer upload; they hand their files on as artifacts. `sign-desktop` (environment `release-signing`, a token with no permissions, minisign from Ubuntu's archive) signs each file `/desktop/update` offers that a build made, and fails without the macOS one. `publish-desktop` checks every `.sig` against the desktop keys of `clients/desktop/src-tauri` (`updater.pub`, and `updater.previous.pub` while a key switch keeps it) with `scripts/verify-desktop-release` (the minisign code of `internal/selfupdate`), uploads the installers and updates, then the `.sig` files. A Windows or Linux build that failed (they are informational) means no update for that platform in that release. The secrets `TAURI_UPDATER_PRIVATE_KEY` / `TAURI_UPDATER_KEY_PASSWORD`, never set, are gone. Tests: `TestReleaseWorkflows_DesktopUpdatesSignedApart`, `TestReleaseWorkflows_DesktopBuildsHaveTheTagsVersion`.
- **No key, no release:** a sign job fails without its secret, and the release job refuses a signature that the keys in the repository do not accept. Without the desktop key a release has its Go files but no desktop files. `make release` reads both keys from origin/main's commit, not from the checkout, and stops before it tags a commit that has none.
- **Two approvals per release:** each workflow's sign job waits for approval of `release-signing` in its own run. `make release` gives both, from the owner's machine, only for the two release runs of a release tag, and only after CI passed on that tag's commit; it approves nothing else, not another environment and not another run. The tag is the one it makes on origin/main's commit, or an older release tag that is not finished yet, which it finishes first: the approval then goes to that tag's own two runs, on that tag's commit. A run someone cancelled is not restarted: GitHub's reruns are for jobs it cancelled before a runner took them, and never for a signing job. A tag nobody releases with `make release` waits and publishes nothing. The Docker image is the one thing that is pushed before the approval: the `docker` job of `release.yml` does not wait for `sign`. Without `make release`, the owner approves on GitHub ("Review deployments").
- **Write access:** only the job that uploads may write the release (`contents: write`), and the job that only runs `release-mark-latest.sh` (it edits the release); the workflow's default is read. The other jobs run npm, cargo, Go modules and third-party actions. `TestReleaseWorkflows_OnlyTheUploaderWrites` holds this for both workflows.

## The keys: who makes and holds them

- The owner makes both on their own machine with `scripts/release-keys.sh` (`minisign -G`, each with a password). minisign 2 makes post-quantum keys (SLH-DSA, `.minisig2`) unless told `-E`; the script passes `-E`, because Tauri's updater and the minisign in Ubuntu's archive (0.11, 0.12) know only Ed25519. The private halves go into the environment's secrets (`gh secret set … --env release-signing`) and into the owner's Bitwarden-compatible vault (Bitwarden, or a self-hosted Vaultwarden), as items "hopssh <name> signing key <ID>"; the passwords are generated, 40 letters and digits, never typed. They never go into the repository, a chat or a log. The public halves are committed.
- **A lost key:** installed devices get no more updates until they are reinstalled (desktop) or updated by hand with a binary copied over (agent). **A leaked key:** whoever also controls what a device downloads from (the control plane or a GitHub release) can push updates. Replace the key in the next release.
- **Who may use the keys** (set by `release-keys.sh`): the environment `release-signing` serves only tags `v*`, and only after the owner approves the run (`make release` does it for the two release runs of its tags, from the owner's machine, after CI passed on the tag's commit; "Review deployments" on GitHub does it otherwise; each release waits for it). A ruleset lets only admins create, move or delete a tag `v*`. Whoever controls the tagged commit controls the workflow that runs, gate and sign job included, so these two settings, not the job's code, are what keep the keys from a stolen token with `contents: write`. They do not help against a stolen admin token, which can approve too.
- **Recommended, not set:** branch protection on `main`. A commit pushed straight to `main` still needs an admin's tag and the owner's approval before it is signed.
- **Not in a store of our own** (the owner, 2026-12-08). Holding the keys on the cluster (Consul's key/value store, or Vault) and signing on its self-hosted runner was weighed and left:
  - Consul's KV store is not made for secrets; values are on the servers' disks unencrypted, readable with any token for the path. Vault or Nomad Variables would be the place; neither runs today.
  - The runner would have to serve this public repository (GitHub advises against self-hosted runners there: pull requests from forks can run on them), on the cluster that also runs hopssh.com.
  - A tag pushed to GitHub would still start the signing, of files GitHub built: a stolen admin account could still get a release signed. Only a leak of GitHub's secret store would be ruled out.
  - The strongest form is Vault's Transit engine holding an Ed25519 key that never leaves it, with a tool of ours building minisign signatures from its answers. Worth it only if Vault is ever run for other reasons.
  - Signing on the owner's machine, with no key in GitHub at all, was the other choice: it costs the owner's machine and about ten files at every release.

## Replacing a key after a signed release

`scripts/release-keys.sh --replace` refuses once a release is signed with the keys (a `SHA256SUMS.minisig`, or a desktop `.sig`). After that the replacement is done by hand, over two or more releases, because a device trusts only the keys it was released with.

- **Release key (hop-agent, hop-server).** A release is accepted with any key in `internal/selfupdate/keys/*.pub` (all are embedded, and the signature names its key), so both keys can be trusted at once:
  1. Make the new key as step 0 of the desktop key below says (vault item "hopssh hopssh-release signing key <new ID>"). Add its public key next to the old one in `keys/`, and release. This release is still signed with the old key, which the devices of the release before trust.
  2. Put the new secret key and its password in the environment `release-signing` (`gh secret set`) and in the vault.
  3. The next release is signed with the new key, which the devices of step 1 trust.
  4. In a later release, remove the old public key.
- **Desktop key.** The app trusts exactly one key: the one `clients/desktop/src-tauri/build.rs` compiles in from `updater.pub`, and `build.rs` reads no other file. The checks of a release accept a desktop update signed by `updater.pub`, or, while it is committed, by `clients/desktop/src-tauri/updater.previous.pub`, the key being replaced (`selfupdate.DesktopKeys`; `scripts/verify-desktop-release` and `make release` both use it). Without that file, nothing changes.
  0. **Make the new key** on the owner's machine, before release N, and keep it out of GitHub until step 2. Run `minisign -G -E` (`-E` makes an Ed25519 key; without it minisign 2 makes a post-quantum one, which the app and CI's minisign cannot check), with a 40-character password from `bw generate -uln --length 40`, as `scripts/release-keys.sh` does. Check the pair with `minisign -S` and `minisign -V` on a probe file. Keep the secret key and its password in the vault, as the item "hopssh hopssh-desktop signing key <new ID>". Its public half is committed in step 1.
  1. **Release N.** Commit the new public key as `clients/desktop/src-tauri/updater.pub`, and the old one, the key that signed release N-1, as `clients/desktop/src-tauri/updater.previous.pub`. The installers of N are built with the new key. Their updates are still signed with the old secret, which the apps of N-1 trust, and the check accepts them because `updater.previous.pub` is committed.
  2. **Switch the secret.** After release N's desktop run has passed, copy the secret key and its password from step 0 into the environment `release-signing` (`HOPSSH_DESKTOP_KEY` and `HOPSSH_DESKTOP_KEY_PASSWORD`, with `gh secret set … --env release-signing`). The vault item of step 0 stays. Do not run release N's signing job again after this: its signatures would be by the new key, which the apps of N-1 do not trust.
  3. **Remove `updater.previous.pub`** in a commit to main after release N is out and before release N+1. From then on a release is checked with the key the app is built with alone, so a release still signed with the old secret (step 2 forgotten) is refused, not shipped to the apps of N, which would refuse it.
  4. **Release N+1** is signed with the new secret, the key of `updater.pub`. The apps of N trust that key.
  - An app that skipped release N still trusts only the old key, so it cannot update to N+1 in place; it is reinstalled.

## Not covered

- **First installs** (`install.sh`, `install.ps1`, `install-mac.sh`, a DMG from the browser) trust where they download from over TLS: GitHub's latest release for the `install.sh` in the README, the control plane for the scripts it serves.
- **A compromised build:** a malicious dependency (npm, cargo, Go modules) or action in a build job makes a binary that is signed like any other. Signing protects the way to the device, not the build. The next layer would be reproducible builds or build provenance.
- **Freshness:** a control plane decides which newer release it offers. A stolen one can hold agents on an older signed release (newer than theirs) with a known fault; it could as well offer none.
- **Agents from before the first signed release (v0.11.35 and older)** install it without checking it. The check starts with the release after that.
- **The Docker image** is not signed.
- **Windows SmartScreen and Linux package managers** see unsigned files (decision 3).

## Decision basis

- **minisign and not GPG:** a minisign key is 32 bytes and the check is about 60 lines of Go on the vendored `golang.org/x/crypto` (BLAKE2b, Ed25519). GPG would need a keyring, a large library, or a binary on every device. Tauri's updater only speaks minisign anyway.
- **Not cosign without keys (Sigstore):** it ties trust to the identity of a GitHub workflow and to Sigstore's services being reachable. A key held by the owner and compiled in needs no service, and survives a change of CI.
- **Signing `SHA256SUMS` and not each binary:** one signature covers every binary of the release, `SHA256SUMS` is already there, and the agent already reads it.
- **Signing in its own job:** a build runs third-party code (npm, cargo, Go modules). The key goes only to a job that runs minisign from Ubuntu's archive on files it did not build.
- **The desktop through the control plane:** the app already asks its control plane for the version, and a self-hosted control plane can serve its own users. The signature, not the server, decides what is installed.
