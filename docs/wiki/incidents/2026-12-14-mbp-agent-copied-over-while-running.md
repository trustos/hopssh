---
type: incident
title: 2026-12-14 — MBP: after the in-app update to v0.11.37 the system agent never started (the copy went over the running file)
status: fixed (fix/replace-agent-by-rename)
last_compiled: 2026-12-14
sources:
  - clients/desktop/src-tauri/src/lib.rs
  - internal/api/distribution.go
supersedes_cause_of: incidents/2026-12-10-mbp-amfi-signature-lost-on-copy
---

# 2026-12-14 — MBP: the system agent died at every start after the in-app update

## What happened

The owner installed v0.11.37 from the app's update banner on the MBP. The app showed "agent unreachable". launchd's `com.hopssh.agent` respawned every 10 s and failed each time: `last exit reason = OS_REASON_CODESIGNING`, `job state = spawn failed`. Running `/usr/local/bin/hop-agent version` by hand ended with exit 137 (SIGKILL). The kernel log, for every spawn: `load code signature error 2 for file "hop-agent"`, then `ASP: Security policy would not allow process`.

The file was valid: `codesign --verify` passed, and its bytes were identical (SHA-256) to the app's bundled agent, which ran. A fresh copy of the same bytes ran too.

## Cause

The update is installed by the code of the app it replaces: here v0.11.36. Its refresh step was `cp <bundled agent> /usr/local/bin/hop-agent && launchctl kickstart -k`, with no re-sign (the re-sign of 2026-12-10 first shipped in v0.11.37). The log shows the order: the old app's `osascript` at 10:05:14, the admin prompt at 10:05:22, then `launchctl kickstart`, then the first refused spawn.

`cp` onto an existing file writes into that file (same inode). The old agent was still running from it until the kickstart. **The kernel keeps the code signature it loaded for a file while the file is in use, and does not take it again when the contents change: every later start of the new contents fails against the old signature, and keeps failing after the old process has exited.**

The 2026-12-10 note named the cause as "a copy drops the ad-hoc signature's validity". That is not it: a copy to a new file runs. What breaks is a copy **over a file that is running**. Its `codesign --force` re-sign repaired it only because `codesign` writes the signed binary to a new file and renames it into place, a new inode.

Reproduced on a Mac with two different ad-hoc signed binaries (copies of `/bin/sleep` and `/bin/echo`, re-signed): `cp` over the running one → the new one is killed (137), also after the old one exits; `cp` over one that has exited → runs; `cp` to `x.new`, `codesign`, `mv -f x.new x` while the old one runs → runs.

## Who else is hit

Every Mac with the background service that takes the update in the app while on v0.11.36: v0.11.36's code does the copy. A fix in the next release cannot change that step, so the next release also repairs it at launch.

## Fix

- One shell step for the service's agent, `replace_service_agent` (lib.rs): `cp <agent> /usr/local/bin/hop-agent.new && codesign --force --sign - …new && mv -f …new /usr/local/bin/hop-agent`. Used by the in-app refresh (`build_service_refresh_script`) and the switch to the background service (`build_convert_script`).
- `install-mac.sh` (distribution.go): the same three steps with `sudo`, then the kickstart; a failure removes the `.new` file and warns.
- At launch, macOS (`repair_background_service`): with the LaunchDaemon installed, when the service's agent cannot run (`version` cannot be read) and the app's can, the refresh script runs, with one admin prompt. This repairs a Mac that the v0.11.36 app broke during the update.
- `hop-agent update` already renames a new file over the old one (`internal/selfupdate`), and was not affected.

Verified on the MBP itself: the exact refresh command, run through `osascript … with administrator privileges`, put a new file in place (new inode, no `.new` left), `hop-agent version` printed v0.11.37, launchd started the agent on its next try, and it reached the lighthouse and both Macs directly.

## Tests

- `replacing_a_running_agent_leaves_one_that_starts` (lib.rs, macOS): runs the real step against a running binary. Its control, a `cp` over the running binary, must leave one that cannot start, so the test shows it can see the fault.
- `service_replacement_never_copies_over_the_installed_agent`, `a_service_agent_that_cannot_run_is_repaired_at_launch`, `the_app_repairs_the_background_service_at_launch`, and the updated `service_refresh_*` and `convert_*` tests.
- `TestMacInstallScript_RefreshesSystemAgentOnLaunchDaemon`: copy to `.new` < sign < rename < kickstart, and no `cp` over the installed agent.

## Rule

Never write into a binary that is, or may be, running. Put the new one in a new file beside it and rename it over the old one. A launchd job that fails with `OS_REASON_CODESIGNING` while `codesign --verify` passes is the kernel's cached signature for that file: compare the inode with the time of the last update.
