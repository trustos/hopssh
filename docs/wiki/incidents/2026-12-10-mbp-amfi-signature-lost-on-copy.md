---
type: incident
title: 2026-12-10 — MBP: after the .app update the system agent never started (AMFI killed it, exit 69)
status: fixed (PR 38)
last_compiled: 2026-12-10
sources:
  - clients/desktop/src-tauri/src/lib.rs
  - internal/api/distribution.go
  - internal/selfupdate/selfupdate.go
  - scripts/dev-deploy.sh
---

# 2026-12-10 — MBP: the system agent died at every start after the update

## What happened

The owner updated the MBP's `.app` to v0.11.36. The agent never came up: launchd's `com.hopssh.agent` respawned and died in a loop, 27 crash reports between 00:17 and 00:22, each exit 69 with `OS_REASON_CODESIGNING`. The `.app` showed "hopssh isn't running". The Mac mini, updated the same way, had the same broken signature (`runs=1`, exit 69) but had not been restarted since, so it kept running.

The kernel-panic screenshot the owner reported (`boot_stack_protector`) was from the 22:56 update itself — a one-off; the machine had been up 13 days and had no panic since. It is not part of this incident.

## Cause

> **Corrected 2026-12-14** ([[incidents/2026-12-14-mbp-agent-copied-over-while-running]]): a copy does not drop the signature. What breaks is a `cp` **over a file that is running**: the kernel keeps the old signature for that file. The re-sign below helped only because `codesign` writes a new file. The rule now is a new file renamed into place.

A copy (`cp`, `ditto`, `scp`) of a Go binary drops the ad-hoc code signature's validity. AMFI then kills the spawned process at every start. The desktop app's `convert_to_system_service` copies the bundled agent with plain `cp` into `/usr/local/bin/hop-agent` (lib.rs `build_convert_script`), so the system agent lost its signature at the convert step.

The same latent bug sat in every other path that copies a binary into `/usr/local/bin`:

- `internal/api/distribution.go` — the install script's system-agent refresh (`sudo cp` from the `.app`), before the kickstart.
- `internal/selfupdate` — `Apply` renames the downloaded file over the running binary; the new file keeps the download's signature, which is fine, but a later `cp`-style copy of that binary anywhere else is not. The rename-swap itself does not need a re-sign; a copy of it does.
- `scripts/dev-deploy.sh` — `sudo cp`/`ditto` to both dev Macs.

The fix rule: **every path that copies a binary into `/usr/local/bin` re-signs it ad-hoc (`codesign --force --sign -`) immediately after the copy, before anything spawns it.**

## Fix (PR 38)

- `lib.rs::build_convert_script`: `cp … && codesign --force --sign - /usr/local/bin/hop-agent && …` (copy → sign → install, ordering asserted by tests).
- `lib.rs::build_service_refresh_script`: the same re-sign between the copy and the `launchctl kickstart`.
- `internal/api/distribution.go` install script: `sudo codesign --force --sign - /usr/local/bin/hop-agent || true` after the successful `sudo cp`, before the kickstart.
- `internal/selfupdate.Apply`: on darwin, after the rename-swap, a best-effort `codesign --force --sign - <exe>`; a failure warns, it does not fail the update.
- `scripts/dev-deploy.sh`: re-sign on both the mini side and the laptop side after the copy, before the bootout/kickstart.

Fixed by hand on both Macs the same day: `sudo codesign --force --sign - /usr/local/bin/hop-agent` + `sudo launchctl kickstart -k system/com.hopssh.agent`. Zero crashes after; both agents v0.11.36; mesh up (mini↔MBP 4–71 ms).

## Tests

Tripwires pin the copy → sign → spawn ordering in each script generator:

- `lib.rs` cargo tests: `service_refresh_is_one_admin_command_with_quoted_paths`, `service_refresh_survives_an_apostrophe_in_the_path`, `convert_command_copies_the_bundled_binary` (cp < sign < install), `convert_script_copies_only_when_the_service_agent_is_elsewhere` (the sign is present whenever the copy is).
- `internal/api/distribution_test.go::TestMacInstallScript_RefreshesSystemAgentOnLaunchDaemon`: copy < sign < kickstart.
- `internal/selfupdate/resign_test.go::TestApply_ResignsTheInstalledBinaryOnDarwin` (added 2026-12-10 after the coverage audit): the re-sign is present, after `replaceBinary`, inside `if runtime.GOOS == "darwin"`, and a failure warns rather than failing the update. `TestE2E_Update` runs `Apply` for real but its "new binary" is text, so `codesign` refuses it and only the warning prints — deleting the whole block left `go test ./internal/selfupdate/` green, which is why the source scan exists. `TestAdHocSignsABinary` runs the command line against a real file so the invocation itself is exercised.

## Coverage gaps left open (2026-12-10 audit)

Ranked; none of these is a defect, each is a path with no tripwire:

1. `scripts/dev-deploy.sh` — re-signs on both sides, no test reads the file. Developer-only, so low.
2. The bundled agent inside `/Applications/hopssh.app` is not re-signed after an in-app update (`lib.rs::desktop_update_install`). `build-dmg.sh` and `dev-deploy-desktop.sh` sign at build time, so the shipped bundle is signed; only an in-place update leaves it as the download's signature.
3. The failure branches are silent by design (`distribution.go` `|| true`, the selfupdate warning). Nothing records that decision, so a future reader may "fix" them into hard failures.

## Rules

1. Any copy of a macOS binary into a location a service spawns from must be followed by `codesign --force --sign -` before the spawn. Renames keep the signature; copies do not.
2. A launchd agent that dies at every start with exit 69 / `OS_REASON_CODESIGNING` is a signature problem, not a code problem — check `codesign -v` on the binary before reading the agent's log.