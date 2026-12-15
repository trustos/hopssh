---
type: incident
title: 2026-12-15 — release v0.11.39: the release run passed, but its upload job was skipped, so no Go file went up
status: fix on fix/release-upload-skipped (not yet on main); the half release v0.11.39 is the owner's call
last_compiled: 2026-12-15
sources:
  - .github/workflows/release.yml
  - internal/cigate/skipped_jobs_test.go
  - internal/release/release.go
  - internal/release/runs.go
---

# 2026-12-15 — v0.11.39: the release run passed without uploading the Go files

## What happened

`make release` tagged v0.11.39 at 35a8f3a. release.yml (run 49471490569) concluded success, but its jobs were: gate, locate (mode promote), sign and docker (retag) passed, while frontend, build, docker and the upload job `release` were skipped. release-desktop.yml passed and uploaded the desktop files, so the GitHub release v0.11.39 exists with desktop files only. No SHA256SUMS, signature, binaries or install.sh went up. The release tool waited five minutes for SHA256SUMS and stopped with "has no SHA256SUMS and its signature after 5m0s". Nothing was deployed: hopssh.com runs v0.11.38, and GitHub's latest is v0.11.38.

## Cause

The `release` job had `needs: [sign, gate]` and no `if:`. GitHub adds `success()` to a job's condition, and `success()` is false when any job in its needs, through others, was skipped. `sign` ran (it has its own `!cancelled()`), but it needs `build`, which a promotion skips. So `release` was skipped too. This shape came in with the promotion (PR 47), and no real release had exercised it before today. The structural tests in internal/cigate checked the job's needs, not what a skipped need does to it.

## Fix

- `release` has `if: ${{ !cancelled() && needs.sign.result == 'success' && needs.gate.result == 'success' }}`: `!cancelled()` keeps GitHub from adding `success()`, and the two results are tested by name.
- internal/cigate `TestJobsAfterASkippedJobSayWhetherTheyRun` reads every workflow: a job whose needs (through others) include a job with an `if:` must have `!cancelled()`, `always()`, `failure()` or `cancelled()` in its own `if:`, or be in `intendedSkips` with a reason (`release.yml` `build` and `docker`, skipped on purpose in mode promote). `TestPromoteModeRunsTheUpload` models which jobs run in each mode, and reproduces the skip on the old workflow. `TestPromoteModeRunsThePublish` guards release-desktop.yml, which was never broken, and passes on either version.
- internal/cigate `TestServerReleaseRunsTheFullGate` holds the release job's `if:` to each result by name, with no `||`, `always()`, `failure()` or `cancelled()` (other than `!cancelled()`), and to no `name:` (the release tool finds the job by its display name). `TestSucceededProblemsRejectAnAlternative` pins that rule on shapes.
- internal/release: `finish` stops at once when the release run passed without its upload job (`filesUploaded`), naming the run; `releaseState` reports such a tag as failed, not as unchecked. The next `make release` then releases origin/main as the next version.

## Who else is hit

Only a release in promote mode, since the promotion (PR 47). Before v0.11.39 no release had run that way, so no earlier tag is known to be affected. The desktop workflow was checked end to end: its promote path runs sign-desktop, publish-desktop and mark-latest. `mark-latest` runs after a skipped publish by design, and the script checks the Go files before it makes a release latest.

## Rule

A job with no `if:` is skipped when any job it needs, directly or through others, is skipped. A job that must run after a job with a condition needs `!cancelled()` and tests each needed result by name: `needs.<job>.result == 'success'`. Test the shape over every workflow, not only the job that broke.

## Open

v0.11.39 stays a half release: desktop files only, its tag on origin. Nothing of the Go side is deployed, and hopssh.com runs v0.11.38.

The desktop files are already served. Read-only requests to hopssh.com on 2026-12-15 showed v0.11.39 for the five desktop platforms in `/version`, `/desktop/update` offered 0.11.39 to a 0.11.38 app, and `/download` redirected to the v0.11.39 files. The tool stopped before its desktop part, so it never verified those offers. The owner decides what happens to the half release, its desktop files included.

A rerun of run 49471490569 is a run of commit 35a8f3a, whose release.yml still has the bug, so it cannot repair v0.11.39. The fix goes to main, then the next `make release` releases the new commit as v0.11.40.
