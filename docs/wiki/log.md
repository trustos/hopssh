# Compile-pass log

Append-only record of wiki operations. One entry per material change. Format mirrors Karpathy's gist convention so Unix tools can filter by date or operation:

```
## [YYYY-MM-DD] <operation> | <short title>

<one-paragraph context>

Pages touched: <tally>
```

Operations: `bootstrap`, `ingest`, `query`, `lint`, `schema` (when SCHEMA.md itself evolves). Filter examples: `grep '^## \[2026-05' log.md` → all May entries. `grep 'lint |' log.md` → all lint passes.

---

## [2026-12-15] ops | the macOS QoS hint works without cgo; the fourth hinted thread (listenInWorker) does not exist

- **Why:** the hint was a cgo call, so a `CGO_ENABLED=0` darwin build (a cross-compile) had a stub and no QoS class on its packet threads.
- **What changed (vendor patches, `patches/darwin-udp.patch` and `read-loop.patch`):** `udp.ApplyOSThreadHints` is the one implementation, in udp. It calls `pthread_set_qos_class_self_np` through libSystem the way golang.org/x/sys/unix calls its own: `cgo_import_dynamic` lines, assembly trampolines (`qos_hint_darwin.s`), and `syscall.syscall`. No new dependency. `HOPSSH_QOS` keeps its meaning (off, initiated, default interactive). nebula's `listenOut` and `listenIn` call it; nebula's cgo copies are gone.
- **Threads with the hint:** three, one each of `listenIn` (one goroutine: TUN read, encrypt, send; no worker), `listenOut` (the `ListenOut` reader, in `interface.go`) and `listenOutWorker` (darwin-udp's pipeline worker), per routine. macOS runs one routine whatever the config: `interface.go` falls back to one when the TUN and the UDP conn report no multiqueue, and darwin's do not. `listenInWorker` was the worker of patch 12, which was dropped in the upgrade to v1.11.2; no inbound worker lacks the hint. Docs fixed: `macos-latency-research.md`, `performance.md`, `macos-pipelined-listenin.md`.
- **Evidence:** `TestOSThreadHint*` (`qos_hint_darwin_test.go`) pass with `CGO_ENABLED=0` (arm64 native; amd64 under Rosetta) and `=1`. Stubbing the hint to a no-op makes the default and initiated tests fail (both settings); `off` passes, as it should. The darwin agent built with `CGO_ENABLED=0` for arm64 and amd64 imports `_pthread_set_qos_class_self_np` and `_pthread_self` from libSystem; `pthread_get_qos_class_np` is test-only and the linker drops it from the agent. `make test-race`: all five packages ok.
- **Not checked:** the RTT effect with cgo off on hardware (no A/B run). The release workflow still builds darwin with `CGO_ENABLED=1`; whether it should stop is a decision left open. Its comment said the hint needed cgo, which was wrong, and is corrected (see the follow-up below).
- **Review follow-up (same day):** the test-only helpers (`currentThread`, `threadQoS`) moved from `qos_hint_darwin.go` to its test file; the two trampolines for the tests stay in the `.s`, since a `.s` file is part of every build. `ci.yml` darwin job runs `TestOSThreadHint*` with `CGO_ENABLED=0` (no `-race`, which needs cgo), and `internal/cigate` pins that step. `patches/README.md` ("Needs") and `scripts/patch-check.sh` say what does not hold: each patch applies alone, but `read-loop.patch` and `paths.patch` need `darwin-udp.patch` (`udp.Flush`, `udp.ApplyOSThreadHints`), and `control-api.patch` needs `paths.patch` and `read-loop.patch`. Found by building with one patch left out, not by `patch-check`, which has no step for that.

Pages touched: 3 updated (log.md, macos-latency-research.md, performance.md), plus macos-pipelined-listenin.md, open-questions.md, patches/README.md and the workflows.

---

## [2026-12-14] ops | make release: the server deploys once its Go files are verified; the desktop run is checked after

- **Why:** on v0.11.38 the deploy waited for the desktop run, which sets the lead time. Tag 10:19:07Z; release.yml done 10:28:24Z; release-desktop.yml done 10:33:13Z; hopssh.com ran the tag at 10:34:29Z, 15 min 22 s after the tag. The server does not need the apps: `/version` `version` names the Go release as soon as its files are up, and `hop-agent update` installs it. Owner decision (option C): deploy once the signed Go release is complete and verified, and wait for the desktop run after the deploy.
- **What changed (internal/release):** `finish` runs in two parts. The Go part watches `release.yml`, verifies the Go files (`verifyGo`), waits for GitHub's latest, and deploys. The desktop part watches `release-desktop.yml`, verifies the updates (`verifyDesktop`), and with Deploy checks `/desktop/update`. `watchRuns` looks at both runs and approves each one that waits, so the desktop run is not held by the Go part; it awaits only the run it is asked for. A desktop stop after the deploy is reported as one: hopssh.com runs the tag, nothing is rolled back, and the owner decides what to rerun. A stop by the clock or an interrupt is "not finished", with no failed job named. A rerun checks the desktop offers again, and a failed approval read of the desktop run is looked at again by the next loop instead of holding the Go part. An offer that names another release is asked again until OfferWait: hopssh.com keeps its list of releases for 60 s (`versionCacheTTL`).
- **Polls and GitHub calls:** GitHub every 5 s (was 10 s); hopssh.com `/version` every 3 s (new `VersionPoll`). Per phase, one call a look: 12 calls a minute, or 36 while both runs wait for approval, against 5000 an hour (83 a minute) for a login.
- **What the server serves between the deploy and the apps (internal/api/distribution.go):** `/version` `version` and `current` name the tag; `desktop` names the previous release; `/download/desktop/*` redirects to the newest release that has the file; `/desktop/update` offers the newest release with the file and its `.sig` that is newer than the app. The list is cached 60 s.
- **Timings:** the old order measured on v0.11.38 (full path): 15 min 22 s from tag to deploy. Predicted for the new order, full path: about 10 min (release.yml done at 9 min 17 s, then about 50 s: verify, clone and push, the deploy run's start and its 24 s Deploy step, and the poll looks). Promote path: predicted about 6 min (release.yml of a promoted tag, estimated at 5 min, is not measured). Neither is measured yet. The whole release ends about when it did: the desktop run (14 min on v0.11.38) is still the long pole.
- **Tests:** `TestDeployDoesNotWaitForTheDesktopRun`, `TestDesktopRunThatFailsAfterTheDeployIsReported` and `TestDesktopRunThatNeverAppearsAfterTheDeployIsReported` failed on the old order, for the reasons their names give. `TestReleaseVerificationStops` failed on it too: it asserts that a Go check stops before the deploy and a desktop check after it. `TestDeployWaitsForAnOfferThatStillNamesThePreviousRelease` does not depend on the order: it guards the retry of an offer that names the previous release, and fails when that retry is off. `TestDesktopRunIsApprovedWhileTheGoRunGoes` passes on both (it keeps the approval during the Go part). `TestVersionIsLookedAtEveryVersionPoll` and `TestPollIntervals` (was `TestPollEveryTenSeconds`) pin the intervals. Added in review: `TestRerunChecksTheDesktopOffersAgain`, `TestFailedApprovalOfTheDesktopRunDoesNotHoldTheGoPart`, `TestDesktopPartThatRunsOutOfTimeIsNotReportedAsFailed` and `TestDesktopStopByAnInterruptIsNotAFailure`, each red before its fix.
- **Not checked:** a tag on the new order (the first one shows the real timings); a promote-mode run; the apps' offers in the window before the desktop files are up, checked in the code, not on hopssh.com.

Pages touched: 2 updated (log.md, entities/hopssh-cloud.md), plus .claude/skills/release/SKILL.md and CLAUDE.md (the release steps).

---

## [2026-12-14] ops | desktop: Cargo.lock committed, desktop promotion on, the gate off the signing path

- **Why:** the desktop crates were not locked, so a tag's desktop-audit checked versions picked on the day of the tag, and promote-check.sh kept the desktop group in full (`DESKTOP_PROMOTE`). Owner decision the same day: commit the lock.
- **Lock:** `clients/desktop/src-tauri/Cargo.lock`, generated with the stable toolchain of the runners (cargo 1.100.1, not pinned in the repo; lock format 3 because the crate's rust-version is 1.77): 547 packages. cargo-audit 0.23.0 on it: no vulnerability; three unmaintained warnings (`zbus_names`, `zvariant`, `zvariant_derive`, from Tauri's Linux stack). Every cargo and tauri build or test takes it (`--locked`): ci.yml, build-main.yml, release-desktop.yml, build-dmg.sh, dev-deploy-desktop.sh, the Makefile and package.json. `make desktop-audit` generates no lock any more. cigate checks the flag on every build line, and that the lock is tracked and not ignored.
- **The Tauri version check:** with a lock present, `tauri build` stops with "Found version mismatched Tauri packages" (exit 1) unless each Rust plugin's major.minor equals its npm package's. The fresh lock had plugin-shell 2.6.0, updater 2.14.1, autostart 2.7.0 and opener 2.7.3; npm had 2.3.5, 2.10.1, 2.5.1 and 2.5.3, because Cargo resolved the newest crates while the npm lock stayed old. Without a lock the check does not run, which is why no build failed. Fixed in its own commit: the four npm packages moved to the Rust versions (the frontend imports only opener, dynamically, and the Rust side is what ships).
- **Promotion:** DESKTOP_PROMOTE is gone. The desktop group is promoted unless Apple's secrets are set, which sends it to the full path.
- **Gate:** every job that holds a signing key waits for it: sign and sign-desktop (their `if:` tests the gate's result), and build-macos, the one job that imports Apple's certificate and notary credentials (it also waits for desktop-audit, as before). The Windows and Linux builds hold no key and run beside the gate. release, docker, docker-retag, publish-desktop and mark-latest still need it. mark-latest tests the gate's result: its `!cancelled()` would otherwise run after a failed gate. cigate: `TestWritesAndSigningNeedTheGate`, `TestSignHoldsNoPermissionAndWaitsForTheGate`, `TestDesktopSignWaitsForTheGate`.
- **Review fixes:** the manifest is attested (`manifest/MANIFEST`), and promote-check.sh verifies it before docker-retag uses its image digest; the lock guard holds `cargo metadata`, `fetch`, `clippy`, `tree`, `doc` and `vendor` to `--locked`.
- **Measured** (tag v0.11.38, runs 49263626718 and 49263626743): release gate 42 s, desktop gate 34 s, desktop-audit 116 s. The Windows and Linux builds no longer wait for the gate or the audit; the Mac build still waits for both, as before.
- **Not run yet:** a tag on the new graph, and promote mode (no build-main run on main has happened). Signing approval waits for the gate, which takes about 40 s and ends before the builds do, so it appears when it did before; `make release` still pushes no tag before CI passed.

Pages touched: 2 updated (log.md, open-questions.md).

---

## [2026-12-09] ops | v0.11.36: the first signed release, and the first run of make release

- **What ran:** `make release` from the owner's Mac, at 5671f63 (PRs 34 to 36 merged), with no GitHub page opened. 1 h 13 min in all.
  - **Waiting for CI, 55 min:** `ci.yml` passed in 10; in `macos.yml`, `macos` and `desktop` passed within 15 min, but GitHub cancelled `race` twice after 15 min in the queue with no runner. Each time `make release` saw a job cancelled before it started and asked for it again; it ran on the third attempt.
  - **Tag and builds, 17 min:** v0.11.36 pushed. The `release.yml` run asked for `release-signing` after 3 min and was approved from the Mac within a second; it ended 2 min later. `release-desktop.yml` asked after its builds (10 min), was approved within a second, and ended 2 min later.
  - **Checks and deploy, 2 min:** the signed `SHA256SUMS`, 12 files against their digests, the desktop update files of five platforms; then `jobs/hopssh.nomad.hcl` from v0.11.35 to v0.11.36, its deploy run (31 s), and `/version` naming v0.11.36.
- **Checked by hand afterwards:** `/version` and `/healthz` of hopssh.com; GitHub's latest release is v0.11.36 (47 files); `SHA256SUMS.minisig` verifies with minisign against the committed `hopssh-release.pub`, and a downloaded `hop-agent-linux-arm64` matches its line.
- **Found:** nothing to fix in the release command. The wait for Mac runners is the cost; `macos.yml` now has one Go job instead of two (next entry).
- **Not checked:** an agent updating itself to v0.11.36 (`sudo hop-agent update`), which is the first real check of the signature by an agent, and the desktop app's in-app update. The owner's devices do this.
- **Also on 2026-12-09:** the container images of `ghcr.io/trustos/hopssh` older than a week were deleted at the owner's word, one at a time through the packages API (1270 versions, one of them on a second try after a 502: 241 release images, 18 `dev-*`, `dev`, and 1010 untagged layers). Kept: v0.11.36 (`latest`) and v0.11.35, the image before it; neither used a layer of the deleted ones (checked in their manifests). GitHub can restore a deleted version for 30 days.

Pages touched: 3 updated (log.md, open-questions.md, decisions/update-signing.md).

## [2026-12-09] ci | macos.yml: the Go suite and the race detector in one Mac job

- **Why:** each job of `macos.yml` needs a Mac runner of its own, and a release waits until all of them passed on its commit. In the first run of `make release` (v0.11.36) `macos` and `desktop` passed within 15 minutes, while GitHub cancelled `race` twice after 15 minutes in the queue with no runner; it ran on the third try, 45 minutes after the start. The day before, three of main's last four runs lost a Mac job the same way.
- **What changed:** the `macos` job runs `make test`, then `make test-race` (also after a failed `make test`, so one run shows both). The `race` job is gone. `desktop` stays a job of its own (Node and Rust, not Go). A commit now needs two Mac runners for its tests, not three. The job takes about the sum of the two (medians 15.7 and 13.6 min on 2026-12-02), so its timeout went from 60 to 90 minutes.
- **Tests (`internal/cigate`):** `TestCIRunsEveryKindOfTest` wants `make test` and `make test-race` in the `macos` job, each in a step whose failure fails the job; the new `TestMacJobsAreFew` wants exactly `desktop` and `macos` on Mac runners. Planted and caught: the race step dropped, `make test` dropped, the race step only on a push, a separate race job again.
- **Cost:** a rerun after a flaky test repeats both suites, about 30 minutes instead of 14.
- **Not checked:** the time of the joined job on a runner; the first run on main gives it.

Pages touched: 1 updated (log.md); open-questions.md (the Mac race job); CLAUDE.md (the release-gate rule names the `macos` job).

## [2026-12-08] fix | make release: the review fixes (reruns, keys, deadlines, previous tag)

- **What changed:** a run GitHub failed, whose jobs it cancelled before a runner took them, is asked again; a cancelled run, a job cancelled after it started, and a signing job are not (`rerunnable`). The release reads its keys from origin/main's commit and stops before any tag when one is missing (`keysAt`); `selfupdate.VerifyChecksumsWith` takes the key texts, and `VerifyChecksums` delegates to it. API and JSON reads time out after 60 s and downloads after 10 min. Each read of GitHub or hopssh.com that gets no answer, a 5xx or a 429 is tried again until its step's own deadline, and the stop then names the step and that deadline (`pollRead`, `failedLook`). A CI run that does not appear within 10 min stops with `[skip ci]` as the likely cause. Offers that answer 204 or a 5xx are tried again within 3 min each. A release tag already on origin/main's commit is finished, not made again: a finished one is reported as `released as <tag>` and exits 0; an unfinished one is finished first, CI check included, and the last line says the asked bump was not applied. Before a new tag, the newest release tag is looked at: unfinished, it is finished first and the run stops with `origin/main has moved since <tag>`; failed for real, origin/main is released with a new tag. A tag that someone else made on origin/main's commit gets the CI check before any push or approval. The desktop query table is `selfupdate.DesktopUpdateFiles`, which the control plane and the command both read; `updaterQueries` is derived from it.
- **A bug the tests found:** `remoteTag` ran `ls-remote` with a pattern, and git leaves the peeled line out when a pattern is given. For an annotated tag it returned the tag object, not the commit, so resuming such a tag on origin stopped with a false `origin has … at …`. It now lists every tag and matches the name (`TestRemoteTagNamesTheCommitOfAnAnnotatedTag`).
- **Also fixed while testing:** a `/version` look that started after its deadline reported "did not answer" although the control plane had answered: the wait now says what it last answered (`hopssh.com still runs …, not …`).
- **Spec tension, decided in the code:** the review asks for approval only on a tag on origin/main's commit. Finishing an older unfinished tag (the previous release) approves that tag's own two runs, on its own commit, after CI passed there. The code does that, and the decision and the skill say so. The owner should confirm it.
- **Unsigned older releases:** a previous release with no `SHA256SUMS.minisig` is "not checked", not a stop, so the first signed release can follow the older ones.
- **Git calls to origin:** `clone`, `fetch`, `ls-remote` and `push` stop after 5 min with no answer ("the remote gave no answer within 5m0s; run make release again"); local git calls have none. The `ReleaseKey` and `DesktopKey` config fields are gone: a test cannot inject keys, so the tests put them in the fixture's origin/main.
- **Tests:** `go test -mod=vendor -count=1 ./internal/release/...` passes, `go vet` is clean. Added: the keys from origin/main, the missing key, the rerun rules, the CI that never appears, 502s during CI and the release watch, the three previous-tag cases, a tag pushed by hand on a red commit, a commit already released, a hung `/version`, offers that answer 204 or a 5xx, the client timeouts, the derived query table, and the remote tag of an annotated tag.
- **Planted bugs:** 20 planted in the command; its tests caught 13, and `internal/api`'s caught one more (the desktop table). Tests were added for the 6 missed (the token on a command line, keys read from HEAD, approval of a whole rerun's second attempt, the deploy commit a resume waits for, the Makefile defaults, flag checks in `scripts/release`) and for the desktop table in `internal/release`; each fails under its plant.
- **Not checked:** it has not run against GitHub or hopssh.com. The keys reached main with PR 34 (2026-12-09), so the first `make release` is the first run of all of it.

Pages touched: 3 updated (decisions/update-signing.md, open-questions.md, log.md); CLAUDE.md (Deployment) and the Makefile comment; the skill (`.claude/skills/release/SKILL.md`, not a wiki page).

## [2026-12-08] feat | make release does the whole release

- **Built:** `make release` runs `scripts/release` (package `internal/release`) from the owner's machine, and that one command does the whole release. It waits until `ci.yml` and `macos.yml` passed on the commit of origin/main (`scripts/ci-passed.sh` has the last word), then tags that commit with the next version and pushes the tag. It watches `release.yml` and `release-desktop.yml`, approves `release-signing` for those two runs only (once per attempt), and asks GitHub to run again the jobs it cancelled before a runner took them: three times per run at most, and a failed job stops it. It checks `SHA256SUMS` against the release key of the repository, each desktop update against `clients/desktop/src-tauri/updater.pub`, and waits until GitHub's latest release is the tag. With `DEPLOY=yes` (the default) it names the tag in the production job of `trustos/oci_nomad_cluster`, pushes it (rebased on a refusal, three tries), waits for that repository's `hopssh.yml`, and waits until `/version` names the tag and `/desktop/update` offers each desktop update with the release's signature. Every step looks first, so running it again resumes. A stop prints its reason and exits 1. `make release` no longer depends on `ci-passed`.
- **Built (with it):** `selfupdate.VerifyChecksumsWith` (a key from a file: the tests and the command use it, production uses the keys compiled in); the skill `.claude/skills/release/SKILL.md`, which says when an agent may run the command, how to run it in the background, and what to do at each kind of stop; the approval text of [[decisions/update-signing]]; the Deployment and Development release steps of CLAUDE.md; the 2026-12-02 open question about a cancelled Mac build ([[open-questions]]).
- **Decided by the owner** (the same day): one command; the approval comes from the owner's machine through `make release`; no GitHub web page for a normal release; reruns are automatic; agents still do not update themselves.
- **Tests:** `go test -mod=vendor -count=1 ./internal/release/...`: 55 tests, 96 with subtests, all pass (17 deploy, 13 release, 6 semver, 5 previous tag, 4 keys, 3 rerun, 3 wait, 3 poll, 1 git). They run against a fake GitHub API (`hub_test.go`, httptest), a bare origin and a bare production-job repository in temp directories, and a stub CI script (`fixture_test.go`). They cover: the happy path; CI that failed; cancelled jobs rerun, and the limit of three; a failed job; approval refused; a tag resumed; a tag never moved on origin; a CI script that refuses; a platform that failed in a passing run; verification stopping; latest must move; and for the deploy: the tag already running, an image not pushed, an image line that is not one, a failed deploy workflow, a version that never flips, a failed look waited out, a desktop offer that is not the release, `DEPLOY=no`, a refused push rebased, an edit already pushed, and a workflow run that never appears. `internal/cigate` (`TestReleaseNeedsCI`) and `internal/selfupdate` pass too.
- **Not checked:** it has not run against GitHub or hopssh.com. Every run so far used fakes, so the first real release is its first run. The stop messages in the skill come from the code, not from a run. The public keys were not on main when this was written; they are since PR 34 (2026-12-09). The Docker image is pushed before the approval, since the `docker` job of `release.yml` does not wait for `sign`; the decision says so. The 30 to 120 minutes are the owner's estimate, not measured. A stopped release keeps its tag; a fix pushed to main gets the next version.

Pages touched: 1 created (`.claude/skills/release/SKILL.md`, not a wiki page), 3 updated (decisions/update-signing.md, open-questions.md, log.md); CLAUDE.md (Deployment, Development).

## [2026-05-03] bootstrap | Initial seed of docs/wiki/

Seeded SCHEMA.md, index.md, log.md, entity pages (mbp, mac-mini, hopssh-cloud), concept pages (sleep-wake, cert-renewal, watchdog, macos-system-mode), phase pages (phase-s, phase-t), benchmark placeholder (cellular-baseline). Source material drawn from existing `CLAUDE.md` Discovery Log + `docs/sleep-wake-plan.md` + 2026-05-02 forensic SSH probes on `10.42.1.6`.

Pages touched: 13 created, 1 (`CLAUDE.md`) updated with wiki pointer.

## [2026-05-03] schema | Reconcile against Karpathy's actual gist (Phase U)

Initial bootstrap was built from the Medium article alone. Fetched the source gist via WebFetch and found 6 concrete deltas: missing `raw/assets/` carve-out, log-entry format divergence, ingest framed as silent compile rather than conversation, lint missing the web-search-gap-fill clause, no LLM-image-handling note, schema not marked as living. Closed all six in this pass. No content pages changed — only `SCHEMA.md`, this `log.md`, and `index.md`.

Pages touched: 3 updated (SCHEMA.md, log.md, index.md). 0 new, 0 deleted.

## [2026-05-03] schema | Phase V — adopt dev-wiki framework v0.1.0

Generalized the hopssh-only wiki design into the portable [dev-wiki framework](https://github.com/trustos/dev-wiki) (sibling repo `dev-wiki`). Ran `init.sh --update-existing` against this wiki: added `decisions/`, `incidents/`, `runbooks/` dirs (3 new page types matched to dev-domain question shapes); added `open-questions.md`; vendored `lint.sh` to `scripts/wiki-lint.sh`; recorded framework version in `.framework-version`. Seeded the new dirs with 4 real pages: 1 ADR (Phase S renewal ticker), 1 incident (2026-05-02 watchdog auto-recovery during v0.10.84 deploy bounce), 2 runbooks (mesh kickstart, system-mode binary refresh). Index extended to list new types. Source insights from the $50M Markdown article (Manus todo.md as attention-shaping; OpenClaw durable+dated split; files-first escalation tiers) absorbed into the framework's PATTERN.md.

Pages touched: 4 created (1 ADR + 1 incident + 2 runbooks), 1 created (open-questions.md), 3 updated (index.md, log.md, SCHEMA.md unchanged in this pass).

## [2026-05-03] schema | Phase V.3 — adopt dev-wiki framework v0.2.0 (context-engineering discipline)

Bumped vendored framework from v0.1.1 → v0.2.0. Five gaps closed: (i) `claude-pointer.snippet.md` rewritten from descriptive to directive — CLAUDE.md now mandates wiki consult before refactor / bug-investigation / entity-config and operationalizes three production patterns from the $50M Markdown article (Manus's todo.md rewrite-loop, OpenClaw's compaction-flush, Manus's save-intermediate-results-to-disk); (ii) SCHEMA.md gained `Sources discipline` section (prior-knowledge marker convention) and `Session handoff — three layers of memory` section (in-flight / unresolved / durable); (iii) `lint.sh` added `--missing-sources` mode flagging pages with empty `sources:` AND no prior-knowledge marker — wired into `--all`. Framework's README documents three enforcement tiers (Tier 1 directive wording shipped; Tier 2 section-trigger rules shipped; Tier 3 settings.json hook deferred). CLAUDE.md addition was 24 lines, well under the 200-line adherence threshold the article warns about. Lint --all clean post-sync (5 modes pass in 0.89s).

Pages touched: 0 created, 3 updated (CLAUDE.md, SCHEMA.md, log.md). Plus framework-vendored: `scripts/wiki-lint.sh` + `.framework-version`.

## [2026-05-04] schema | Phase V.4 — adopt dev-wiki framework v0.3.0 (operating playbook + hooks + reasoning capture)

Bumped vendored framework from v0.2.0 → v0.3.0. Three additions: (i) new `docs/wiki/USAGE.md` — the operating playbook ("what to do today") complementing SCHEMA.md ("conventions + reference") — documents the 4-mode flow (Consult / Work / Ingest / Lint), task-shape decision table, concrete cert-renewal walkthrough, quick-reference card; (ii) Claude Code hooks installed at `.claude/settings.json` — three default hooks (SessionStart / PreCompact / Stop) auto-invoke the operating contract at session boundaries with near-zero steady-state token cost (~150/session, never per-tool-call); merged into hopssh's existing settings.json under empty permissions; (iii) Tier R1 reasoning capture — ADR template gained mandatory `## Decision basis` section; new lint mode `--missing-decision-basis` enforces structurally (wired into `--all`); CLAUDE.md mandate added; `decisions/phase-s-renewal-ticker.md` back-filled with real Decision basis content (5 prior-knowledge claims marked HIGH/MEDIUM/LOW). Lint --all now passes 6 modes in 0.88s. Tier R2 thought-log documented as opt-in in USAGE.md; Tier R3 thinking-block externalization explicitly NOT shipped.

Pages touched: 1 created (`docs/wiki/USAGE.md`), 2 updated (`docs/wiki/decisions/phase-s-renewal-ticker.md`, `docs/wiki/log.md`). Plus framework-vendored: `scripts/wiki-lint.sh` + `.framework-version`. Plus settings.json: dev-wiki hooks merged into existing permissions.

## [2026-05-07] ingest | Phase DD wiki coverage + dev-wiki framework v0.3.0 vendored to git

Two-fold wiki ship. (a) Created `incidents/2026-05-07-mbp-watcher-wedge.md` documenting the `watchNetworkChanges` deadlock that motivated Phase DD (v0.10.96): MBP's home-enrollment watcher went silent at 17:22 after a network-change handler entered the rebind block at 18:00:45 and never logged again for 3.5+ hours. Forensic timeline + root cause (vendor Nebula `RebindUDPServer` / `CloseAllTunnels` deadlock — `defer recover()` doesn't catch deadlocks) + fix breakdown (F1 stamp + watchdog, F2 hard 5s timeouts, F3 UI honesty) + architectural lesson (third class of silent goroutine failure; agent now has THREE independent watchdogs). (b) Rewrote `concepts/watchdog.md` from "Stuck-data-plane watchdog (Phase P2)" to "Agent watchdog architecture (3 independent watchdogs)" — comparison table for renewal / data-plane / watcher; common stamp+threshold+cooldown+restartFn pattern; defense-in-depth hard timeouts on the iteration body. (c) Vendor-committed the dev-wiki framework v0.3.0 to git proper — `.claude/settings.json` hooks, `docs/wiki/USAGE.md`, `decisions/phase-s-renewal-ticker.md`, `runbooks/{mesh-dead-kickstart,refresh-system-mode-binary}.md`, `scripts/wiki-lint.sh`, `raw/` source corpus. Force-added the SKILL.md (matches the existing pattern for `.claude/settings.json` + `CLAUDE.local.md` tracked despite `.gitignore: .claude/`).

Pages touched: 1 created (`incidents/2026-05-07-mbp-watcher-wedge.md`), 1 rewritten (`concepts/watchdog.md`), several updated (`index.md`, `open-questions.md`). Plus dev-wiki framework files newly tracked.

## [2026-05-08] ingest | client plans refresh + relocate (Phase II ADRs)

Refresh + relocate of `docs/clients/*.md` (5 files, ~115KB) into the wiki. Each plan gets proper frontmatter + decision-basis section + a "Lessons from macOS Phase V→DD" section back-propagating production-discovered patterns to the not-yet-implemented platforms (Phase X TCP probe pattern, Phase Y autostart-per-OS mapping, Phase Z boot-before-login race, Phase AA uninstall hygiene, Phase BB forbidden-jargon source-scan, Phase DD three-watchdog primitive). Layout change: `client-apps-plan.md` → `concepts/client-strategy.md`; `client-{macos,ios,android}-plan.md` → `decisions/client-{macos,ios,android}-architecture.md`; `client-desktop-supplement-plan.md` → `decisions/client-windows-linux-architecture.md`. All ADRs gain `Decision basis` sections per the dev-wiki R1 reasoning-capture rule.

Pages touched: 5 relocated (git mv preserves history) + content refreshed. Plus `concepts/desktop-client.md` (NEW) — current-shipped-state inventory for the macOS client.

## [2026-05-09] ingest | Karpathy behavioral guidelines (Phase KK) + Phase LL pre-release audit Tier 1

Two ships. (a) Phase KK adopted [forrestchang/andrej-karpathy-skills](https://github.com/forrestchang/andrej-karpathy-skills) (MIT) into the project as both an always-on rule set in CLAUDE.md (§ Behavioral guidelines, above § Coding Principles) and an explicitly-invocable skill at `.claude/skills/karpathy-guidelines/SKILL.md`. Two layers, two roles: CLAUDE.md sets background discipline for every turn; the skill is for explicit `/karpathy-guidelines` invocation. Marketplace install was deliberately skipped — vendor-copy keeps the adoption project-local + reproducible. (b) Phase LL Tier 1 — pre-release audit. Created `phases/phase-ledger.md` (NEW) — single canonical table mapping every phase letter → version → commit → status (live/superseded). Resolves the A/B/C/D namespace collision (April 19 multi-network agent series vs April 28+ desktop-client series). CLAUDE.md gained one consolidated Discovery Log entry covering the entire Phase EE→II.4 series (8 ships) — captures architectural lessons spanning the series rather than 8 per-phase paragraphs. `docs/features.md` refreshed to v0.11.4 (was 8 days stale at Phase N / v0.10.80) with 16 new entries. `docs/roadmap.md` reconciled — added "Recent Releases" section, struck out "no desktop apps" in "Where we lose" (macOS now ships), Phase 2A item #4 (connection diagnostics) marked partial via Phase GG. Plan file annotated with a "this is session-memory, not the durable ledger" header pointing readers at the wiki ledger as canonical. Phase LL Tier 2 (this entry) + Tier 3 (top-level docs sweep) to follow.

Pages touched: 1 created (`phases/phase-ledger.md`), 4 updated (`CLAUDE.md` Discovery Log + `docs/features.md` + `docs/roadmap.md` + `docs/wiki/index.md`). Plus `.claude/skills/karpathy-guidelines/SKILL.md` (NEW). Plus plan file annotation.


## [2026-05-10] ingest | Linux fresh-install panic resolved (v0.11.19) — Start must run before StartLocalAPI

Investigation closed. SSH'd to the aarch64 Ubuntu VM and captured the actual panic from journalctl: `http: panic serving 127.0.0.1:46684: cannot create context from nil parent` originating from `internal/client/client.go:145` inside `startInstance`'s `context.WithCancel(ctx)` with `ctx == nil`. The local API's auto-connect handler reaches `c.runCtx`, which is set by `Client.Start`. Pre-fix, `cmd/agent/main.go` only called `c.Start` when enrollments existed (`else` branch of the listener-decision if/else); on fresh installs (zero enrollments) it skipped Start, but `client.StartLocalAPI` was always called and exposed connect/enroll endpoints whose handlers needed runCtx. Phase NN regression: pre-extraction the equivalent closure captured the agent-wide `renewCtx`, always live regardless of enrollment count. Two-layer fix in v0.11.19 (commit 10ff0c9): (1) `c.Start(shutdownCtx)` runs UNCONDITIONALLY before `StartLocalAPI` — Start is idempotent and a near-no-op with zero enrollments; (2) defensive nil-runCtx guard in `(*Client).connect` returns "client not started" error instead of panicking. Two regression tripwires shipped: source-scan in `cmd/agent/main_test.go` enforces Start-before-StartLocalAPI ordering; behavioral test in `internal/client/local_api_lifecycle_test.go` exercises the nil-runCtx path. Live-verified on the VM: fresh-install `hop-agent v0.11.19-dev` accepts `/local/status`, `/local/connect?enrollment=does-not-exist`, and `/local/enroll/device-flow/start` without crashing. Architectural lesson: any agent state that exposes a network surface BEFORE its full lifecycle is initialized is a panic-trap; force ordering at every entry point AND keep a defensive guard at the read site.

Pages touched: 0 created, 4 updated (`incidents/2026-05-09-linux-desktop-stuck-onboarding.md` flipped open→resolved with captured-panic + Resolution section; `open-questions.md` moved entry to Resolved; `index.md` updated incident summary; this `log.md`). Plus 4 source files committed (cmd/agent/main.go, cmd/agent/main_test.go, internal/client/client.go, internal/client/local_api_lifecycle_test.go).


## [2026-05-10] ingest | Linux desktop first-user-test surfaces stuck-onboarding + Load-failed (open incident) + v0.11.18 platform-neutral copy

Two strands. (a) **First Linux .deb desktop client user-test (aarch64 Ubuntu VM)** surfaces two symptoms: onboarding stuck at step 2 even after device-flow approval, and manual Connect later returns "Load failed" (JS `TypeError: Failed to fetch`). Disk state confirms enrollment IS persisted; both `hopssh-desktop` + `hop-agent` PIDs alive at user's snapshot; journalctl excerpt has Go stack frames at `internal/client/client.go:87` (the `_, err := try()` line in the 4-attempt connect retry) — most likely a panic but the panic message itself wasn't captured before the diagnostic SSH session ended at precompact. Filed as open incident `incidents/2026-05-09-linux-desktop-stuck-onboarding.md` with hypotheses ranked + next-investigation steps; mirrored in `open-questions.md`. **Action**: SSH back to the VM (creds in `e2e-connections` repo), capture the panic message, root-cause from there. (b) **v0.11.18 platform-neutral copy** — three remaining "Mac"-only strings in the dashboard frontend (`/device` authorize page subtitle, network-detail Desktop badge tooltip, sidebar Get-Desktop tooltip) plus one in `internal/client/client.go:109` (port-conflict error → user-visible toast) flipped to "device" / platform-neutral phrasing. Tripwire test in `parallel_install_test.go` updated to match. Linux + Windows desktop clients are first-class as of Stages 5+6 (v0.11.13+); the dashboard copy needs to keep up. v0.11.18 is dashboard + agent only — the Linux Connect crash root-cause investigation is separate work.

Pages touched: 1 created (`incidents/2026-05-09-linux-desktop-stuck-onboarding.md`), 2 updated (`open-questions.md`, `index.md`). Plus 4 source files committed (3 frontend + 1 client.go + 1 test).


## [2026-05-09] ingest | Phase NN — `internal/client/` substrate extraction (v0.11.5)

Extracted ~22k LOC of client-lifecycle code (89 files) from `cmd/agent/` (which was `package main`) into a new `internal/client/` package. The package exposes a gomobile + Rust-FFI compatible public API surface (`Client`, `Config`, `EnrollOptions`, `Snapshot`, `EnrollmentSummary`, `PeerInfo`, `Event`, `EventCallback`, `SubscriptionID`, `InstanceHTTPHook`) with three reflection tripwires in `internal/client/api_constraints_test.go` enforcing no `chan`/`func`/`interface{}` in exported struct fields. `cmd/agent/` reduced to 9 thin-shell files (main.go runServe constructs `*client.Client`, hands a `BuildHandler` hook for the per-instance HTTP listener). Local-API HTTP server moved into `internal/client/` too — its handler-internal coupling to the (now unexported) registries made the originally-planned in-place rewrite a 3-5× larger refactor than the move-into-package alternative; mobile gomobile bindings dead-code-eliminate the unused HTTP server. Three watchdogs (renewal/keepalive/watcher) preserved with stamp-ordering invariants intact; `restartFn` now closes over `c.connect(name)` instead of the runServe-local `connectFn(name)`. Validation: `go test ./...` green; `make build-all` produces working `hop-agent v0.11.5` + `hop-server v0.11.5`; all 41 cargo tests in `clients/desktop/src-tauri/` pass; dev-deployed to mini + MBP, mesh handshake completes ~30s post-restart, ICMP through utun: 6-9ms RTT 0% loss, NAT-PMP mappings established, no CRITICAL log lines.

This unblocks Phase NN+1 (`clients/mobile-go/mobilehop/` gomobile binding), NN+2 (iOS NEPacketTunnelProvider), NN+3 (Android VpnService) — all three were paper-blocked on the substrate per the iOS + Android ADRs. ADR statuses flipped from `proposed/substrate-blocked` to `substrate-built` with progress-checklist marking the substrate done and the gomobile binding + VPN-extension scaffolding as the remaining open work.

Pages touched: 0 created, 6 updated (`docs/wiki/decisions/client-ios-architecture.md` + `client-android-architecture.md` status + path citations; `docs/wiki/concepts/client-strategy.md` status snapshot + project structure; `docs/wiki/concepts/cert-renewal.md` + `watchdog.md` source path updates; `docs/architecture.md` watchdog section header). Plus `CLAUDE.md` Discovery Log entry, `docs/development.md` project structure section, this `log.md`.

## [2026-11-18] ingest | Phase HH (2nd) — all certs expired on MBP after ~6 months; three-layer root cause + fix (v0.11.27)

> **Wrong in parts, corrected by the 2026-11-23 entry below:** the main cause was missed, the household explanation in (A) is unproven, and nothing was shipped.

On yavors-macbook-pro, both enrollments showed "certificate expired" plus `no live instance` and never recovered. Three root causes:

- (A) the server put `/api/renew` + `/api/heartbeat` on the anonymous 10/min/IP `publicRL`, so heartbeats behind one household NAT starved renewals (production does set `--trusted-proxy`, so buckets are per household, not global);
- (B) `Client.connect` tears down an instance whose Nebula failed to start (an expired cert), which killed the renewal goroutine that would have fixed it (regression since v0.11.6);
- (C) every watchdog `restartFn` had been a no-op since v0.10.36, because `connect` short-circuits on "already up".

The fix:

- a dedicated `agentRL`;
- pre-start renewal (`ensureUsableCert`);
- a per-enrollment wall-clock recovery loop owned by the `Client`;
- `restartInstance` as the real restart.

It is covered by 33 agent tests and 2 router tests. In the same pass: Go 1.25.8 → 1.26.0, dependency bumps (chi, quic-go, x/crypto, x/net, x/sys), CI reads `go-version-file: go.mod`, the Dockerfile moved to golang:1.26, and `npm audit fix` ran. govulncheck is clean.

Pages touched: 1 created (`incidents/2026-11-18-mbp-all-certs-expired.md`), 4 updated (`concepts/cert-renewal.md`, `phases/phase-ledger.md`, `index.md`, `open-questions.md`). Plus the `CLAUDE.md` Discovery Log entry.

## [2026-11-18] ingest | Nebula upstream survey (v1.10.3 → v1.11.2 / v1.12.0)

A background research pass compared our Nebula pin (v1.10.3, 25 patches) with upstream through v1.12.0. The raw survey is at `raw/nebula-upgrade/2026-11-18-upstream-survey.md`; I spot-checked the PR and release facts with `gh api`.

Recommended target: v1.11.2. It brings firewall-bypass fixes, a relay re-establishment fix and hostmap/roam race fixes, and lets us drop patches 01 and 03. Patch 25 (clock-skew) stays ours. About 10–14 patches need real rework.

Also corrected stale CLAUDE.md "Vendor Patch" claims:
- PR #1375 was closed unmerged; the actual fix is #1661 in v1.11.0;
- `scripts/check-nebula-patch.sh` doesn't exist;
- there are 25 patches, not 1.

Pages touched: 1 raw source created, `open-questions.md` updated (upgrade entry + patch-12/Makefile entry), `CLAUDE.md` Vendor Patch section rewritten.

## [2026-11-23] correct | Phase HH (2nd) — main cause found, 2026-11-18 explanations corrected, project evaluated

Ran the released code instead of reasoning about it. The main cause is that agents since v0.10.82 never renew before expiry. Also found and fixed: work on closed instances, a process exit when closing an in-app network, a boot panic on an empty `nebula.yaml`, macOS packets held back or dropped, a netstack leak per close, and four bugs in the 2026-11-18 watchdog change itself. New vendor patches 27–30. Patch 12 turned out to be in no clean build. Nothing is committed, released or deployed.

Pages touched: 2 created (`concepts/macos-udp-send.md`, two reports in `raw/evaluation/`), incident page rewritten, 9 updated (`cert-renewal`, `watchdog`, `mesh-dead-kickstart`, `phase-s`, `phase-s-renewal-ticker`, `index`, `phase-ledger`, `open-questions`, this log), `CLAUDE.md`, `patches/README.md`.

## [2026-11-23] ingest | End-to-end tests with the real server and the real agent

The question was whether the fixes have proper E2E tests, mainly of the API. They did not: the existing ones ran real Nebula against a fake control plane, and 22.7 % of the server-side statements were run by any test. Built `internal/e2etest` (the real `hop-server` as a process), 17 API tests, 7 agent tests (the real agent as a process) and tests for `db`, `mesh` and `selfupdate`. On their first runs they found L, M, N, O, Q, S and T; all fixed. What is wrong and not fixed is pinned with `KnownGap`. 81 planted bugs, all caught. `TestE2E_Upgrade` goes from v0.11.26 to this tree and back.

Corrected on the way: "v0.11.27 recovers the MBP" (not if the machine was silent for more than 7 days, L), the recovery loop gave up for good after a 401 (now asks hourly), and the runbook.

Pages touched: 1 created (`concepts/e2e-tests.md`), 8 updated (incident page, `cert-renewal`, `mesh-dead-kickstart`, `index`, `phase-ledger`, `open-questions`, `development.md`, `features.md`), `CLAUDE.md`.

## [2026-11-23] ingest | The tests under the race detector and on Linux

`-race` found one data race in the agent (U). The first run on Linux (local Fedora VM, arm64) failed in six places, all one bug: a closed network keeps its UDP port until the next packet (V). A new root test for kernel TUN found that the device stays too (W) and that programs started from the web terminal inherit it (X). Vendor patches 31 and 32; CI has a step for the root test. Linux passes since.

Pages touched: 4 updated (incident page, `e2e-tests`, `open-questions`, this log), `CLAUDE.md`, `patches/README.md`.

## [2026-11-24] ingest | Switched-off tripwires, WebSocket and clipboard tests, coverage

Read every skipped test. Four that guarded the watchdogs' wiring had been off since May 2026; `TestE2E_BackgroundWork` (and one source scan) replaces them. 14 wiring bugs planted: without it 11 get through, with it none. The first version missed bug C itself (a watchdog "restart" that only reconnects). Four older tests failed whenever UDP 4242 was taken, since fix O made the port probe real; they use a free range now. New: WebSockets through the real agent, `TestE2E_Clipboard`, the clipboard's rate limits. 16 + 3 bugs planted there, all caught; two new gaps pinned. Coverage of the eight server-side packages: 22.7 % before the E2E tests, 72.9 % now.

Test-only changes; run on macOS, not again on Linux.

Pages touched: 3 updated (`e2e-tests`, `open-questions`, this log), `CLAUDE.md` (rule 14).

## [2026-11-24] ingest | Production checked, release v0.11.27 prepared

Looked at production before the release. No device is left on it: the sweep (L) deleted the last two on 2026-08-07. Automatic deletion is off since today (`HOPSSH_NODE_PRUNE_AGE_HOURS=0`), the database is copied, the volume is a local disk. The log explains the 429s (deleted devices that keep asking) and 8 server crashes in June 2026 (the idle reaper, G), and has networks whose lighthouse did not come back after an idle close (V). New test: `TestReapIdleInstances`; its first version passed without the patch it is meant to guard. Found by running `npm run check`: the dashboard's "Clean up" button called a function that does not exist. All tests on Linux again: pass. The workflows read `go-version-file: go.mod` since 2026-11-18, which means Go 1.26.**0**, without the 34 security fixes of its patch releases; they ask for the newest 1.26 now.

Pages touched: 1 created (`runbooks/release-v0.11.27.md`), 8 updated (incident page, `cert-renewal`, `e2e-tests`, `open-questions`, `phase-ledger`, `hopssh-cloud`, `index`, this log), `CLAUDE.md` (rule 15), `CHANGELOG.md`.

## [2026-11-24] ingest | v0.11.27 released, server deployed

`main` pushed and CI green (first run with Go 1.26, the E2E tests and the kernel-TUN step); database copied again; tag; image and binaries checked; server on v0.11.27 since 07:26 UTC. Corrected on the way: the runbook's push command (the repository has a tag `main`), "all other patches apply cleanly" (GNU patch also refuses hunk 3 of 19), and the log line for pruning (v0.11.27 says nothing while it is off). New open items: proof on devices, the mode of the database file, security headers and a dead link.

Pages touched: `runbooks/release-v0.11.27`, incident page, `macos-udp-send`, `e2e-tests`, `cert-renewal`, `phase-ledger`, `hopssh-cloud`, `open-questions`, `index`, this log, `CLAUDE.md`, `patches/README.md`.

## [2026-11-24] ingest | Network lab: real agents behind simulated routers

`internal/netlab` + `scripts/netlab.sh` run the real server and real root agents in Linux namespaces behind simulated routers. Nine faults of v0.11.27 found and fixed by `path_watch.go`, the `preferred_ranges` key and vendor patches 33 to 36; one more came from our own fix of `preferred_ranges` (a one-way LAN went dead) and was fixed by patch 35; three gaps pinned (UDP between devices, no way without UDP, lost big packets). Corrected: the patch 14/15 entries (15 was never in effect). Final code: the whole lab passed three times (37 tests), 39 of 47 planted bugs noticed, the 8 others explained in the page; a clean vendor tree with all patches is identical to the tested one (patch 12 fails as before).

Pages touched: 1 created (concepts/netlab), 6 updated (index, open-questions, concepts/e2e-tests, log, patches/README.md, CLAUDE.md).

## [2026-11-24] ingest | Path fixes: what the first review of the pull request led to

The path loop stamps, has a time limit and survives a panic, and `runWatcherWatchdog` watches it (it looks twice now, so that a machine that wakes up is not restarted). An old `preferred_ranges` list is moved as it is instead of being replaced by ours. Found on the way: a ticker is microseconds early or late, so every limit of the loop took a second longer in about half the cases; it counts whole ticks now. Tests sharpened: `TestOwnNets`, `TestHomeAndPhone`, NAT-PMP errors in the lab; new: `TestE2E_LighthouseAnswers`, and no new tunnel during a session on a path that works. Corrected: `TestServerRestart`'s number (it was the time after the server is back, not the silence), and the two values of `TestRoaming` explained. 25 more planted bugs, all noticed, two only after their tests were sharpened.

Pages touched: 5 updated (concepts/netlab, concepts/e2e-tests and concepts/macos-udp-send (status), open-questions, this log), patches/README.md, CLAUDE.md.

## [2026-11-24] ingest | Path fixes: a second, independent review, and a race found by one run too many

A race in patch 35, found when `TestOneWayLAN` failed once in an extra run, explained and fixed: the first packet was handed to the machine before the path was changed, so a quick kernel answered into the dead path (`concepts/netlab`, cause 12). New: `TestE2E_MovesBeforeItAnswers`. From the second review (two agents on Opus, independent of the first): the path loop logs its start, its end and that it runs, as every long-lived goroutine must (v0.10.26); its comment says what happens after a panic; the rule of v0.10.28 is marked as superseded where patch 35 replaced it. Everything else they found was known, or checked against the code and not a fault; what is left of it is in `open-questions`.

Pages touched: 3 updated (concepts/netlab, concepts/macos-udp-send (date, backlink), open-questions), this log, patches/README.md, CLAUDE.md.

## [2026-11-25] ingest | Two data races fixed, a renewal test for a long outage, field tools

`go test -race` showed two races in Nebula's own code between sending, receiving and status: the address a peer is sent to (patch 37) and a peer's relay list (patch 38); each has a red/green test in the vendored package. New: `TestE2E_RenewalFailsPastExpiry`, a running agent whose renewals are refused until its certificate is no longer accepted. It showed that the agent then waited up to 30 minutes between tries; `renewNow` now keeps the first wait (1 minute) for as long as there is no valid certificate (a 401 keeps the long wait). An audit of the certificate and path tests lists what has no test yet. `cmd/hop-field` (pull request 3) records real machines; its first 4 hours are in `open-questions`.

Pages touched: 2 updated (open-questions, this log), patches/README.md, CLAUDE.md.

## [2026-11-25] ingest | Before v0.11.28: suite, upgrade test and lab on the state to be released

All packages pass, `TestE2E_Upgrade` from v0.11.27 passes, the lab passes except `TestRouterReboot` once (60.9 s of silence, limit 45 s). Run alone it passed 8 of 8 afterwards, 4 with the branch and 4 with main. The mechanism is in `open-questions`; the limit was not changed.

Pages touched: 1 updated (open-questions), this log.

## [2026-11-26] ingest | Nebula v1.10.3 to v1.11.2 (branch `upgrade/nebula-1.11.2`, not merged, not released)

The 34 patches are 10 files now, one theme each, no file in two of them; 01, 02, 03, 12, 13, 27, 30 and 37 are gone because upstream does the same or they were in no build. `make patch-vendor` stops at a patch that does not apply. Nebula logs with `log/slog`; `nebulacfg.Logger` sets the level, which Nebula itself no longer does.

Tested: all packages (one old flake, `TestPeerCache_SaveSkipsWhenUnchanged`); `-race` on the Nebula packages, `internal/client` and `internal/mesh`; upstream's own e2e on the patched tree; `TestE2E_Upgrade` from v0.11.28 (150 s, pass); the lab, 30 of 30 with the same silences as before (`concepts/netlab`); on Linux the close tests and the kernel-TUN test.

**Found on Linux only:** upstream's new close looked like our patch 31, so 31 was dropped, and on the Mac everything was green. In the VM `TestKernelTunClose_ReleasesDeviceAndPort` failed 4 of 5 and `TestUserspaceClose_DoesNotExit` every time: upstream wakes the reader and returns, and the kernel keeps the port and the device until the reader has left. Waiting restored (`linux-udp-close.patch`, `linux-tun.patch`): 10 of 10.

**Speed, mini and MBP, 15 s iperf3 each way, three rounds, the same half hour** (`results/perf-20261126-nebula-1.11.2/`): v0.11.28 162 to 181 Mbit/s with 6666 to 10220 retransmits; v1.11.2 165 to 185 Mbit/s with 3631 to 9203; ZeroTier beside both 173 to 188 with 99 to 1569. No difference to be seen; the line is the limit. The Macs run v0.11.28 again.

Pages touched: 2 updated (concepts/netlab, open-questions), this log, patches/README.md, CLAUDE.md, docs/architecture.md.

## [2026-11-26] ingest | v0.11.29 released and deployed; cellular, restart and reboot measured on the two Macs

Nebula v1.11.2 is merged (PR 5, three reviews: no behaviour of the old patches lost), released as v0.11.29 and on the production server and both Macs since 10:27.

**Restart of the mini's agent, MBP pinging every 0.5 s:** clean restart 120 of 120 answers, SIGKILL 118 of 120.

**MBP from Wi-Fi to a phone hotspot (10:49):** both networks direct to the mini again about 2 s after the change was seen, no relay. Speed in 8 s runs (`results/perf-20261126-cellular-v0.11.29/`, not in git): up 24.8 and 29.2 Mbit/s (ZeroTier beside 18.9 and 4.9), down 97.6 and 62.8 (47.9 and 41.7); idle ping 44 ms against 57 ms, no loss. Retransmits 1813 to 17526 against 244 to 959.

**Back to Wi-Fi (11:02):** silent 2.0 s on both networks.

**Reboot of the MBP (FileVault on):** agent stopped 11:05:07, answers again 11:06:09 (`work`) and 11:06:16 (`home`): 62 and 70 s, of which the mesh itself took about a second per network once the agent ran. The three networks start one after the other, about 3 s each. The agent started before the network was up (two failed handshake sends) and recovered by itself. No CRITICAL, WATCHDOG or panic.

Not explained: three silences of 2.0 s on both networks at once (10:58:16, 10:59:17, 11:06:32) with nothing in either agent's log.

Pages touched: this log, open-questions, raw/others (already in PR 5).

## [2026-11-26] ingest | Follow-ups after v0.11.29 (branch `fix/followups-v0.11.29`, not pushed, not released)

**Found while measuring retransmits:** one UDP send on the MBP did not return for four minutes; the network was dead and could not be closed. [[incidents/2026-11-26-mbp-send-stuck-in-kernel]]. Fixed: a send may wait 1 s (`darwin-udp.patch`), and a network that did not shut down and whose port is still taken ends the agent at once.

**Retransmits:** see open-questions. Numbers of 8 s runs, MBP to mini and back over `home`, test build: up 135 to 178 Mbit/s with 3641 to 6643 retransmits, down 123 to 173 with 1629 to 9085; ZeroTier beside, down, 109 to 167 with 112 to 715.

**Networks start together** at boot (`Client.Start`), not one after the other; one with a busy port no longer holds the others for its 25 s of retries. `TestStart_NetworksStartTogether`. On the MBP the three networks came up in the same second (11:57:57); before, about 3 s apart.

**Broadcasts are dropped** (`tun.drop_local_broadcast`, set by `ensureP2PConfig` on every start), so no more handshakes with `x.x.x.255`. `TestEnsureP2PConfig_DropsLocalBroadcast`. The setting is in every network's config on both Macs; that the handshakes are gone needs a network change to show.

**Gate:** `make test-race`, `make preflight` (vet, tests, race), and `make release` runs it first and refuses a dirty tree. CI: a `race` job on Linux and on a Mac (the vendored macOS tests ran nowhere before); the dead `check-patches` job is gone. The release workflow builds nothing when the tests fail. The workflows have not run yet: the branch is not pushed.

Pages touched: 1 new (incidents/2026-11-26-mbp-send-stuck-in-kernel), index, open-questions, this log, patches/README.md, CLAUDE.md.

Both Macs run this branch as a test build (v0.11.29-followups, 2e88874) since 11:57; pings both ways without loss. The release binary is beside it in `~/hopssh-saved-2026-11-25/`.

## [2026-11-26] follow-ups, second round: the loss on the line, the router-reboot test

**Loss of our packets on the line is the line's limit.** Capped sender: 0 lost at 60 Mbit/s, up to 0.5 % at 100, 1.3 % at 140; uncapped 173 to 185 Mbit/s with 2 to 3 %. ZeroTier beside it stops at 122 to 167 and loses none. Not the bursts (test builds with the tunnel reader's batch at 4 and 1 against 32, alternating, no difference), not fragments (none). Nothing changed in the code.

**`TestRouterReboot` failed in the full lab run (60.9 s, limit 45 s), 29 of 30 passed.** It is TCP's retry timer, not the path: see open-questions 2026-11-25, closed. The test now asks with a new connection after the router is back (limit 5 s; measured 0.1 to 1.2 s in 4 runs) and allows the open session 65 s.

**Recorder for the 2.0 s silences** runs on the MBP since 12:19: `ping -i 0.5` over `home`, `work` and ZeroTier, into `/tmp/hoprec/*.log`.

Pages touched: open-questions, this log. Both Macs are back on v0.11.29-followups (2e88874) after the test builds.

## [2026-11-26] follow-ups, third round: the MBP on the hotspot (13:15 to 13:54), the recorder

Build v0.11.29-followups on both Macs. The MBP was reached through the mini (`ssh -J`), ZeroTier from the third machine found no path to it on cellular.

- **The switches.** To the hotspot (13:15:43): `home` missed one ping of the recorder (0.5 s apart), `work` none, ZeroTier 88 (44 s). Both networks were direct to the mini again at 13:15:46. Back to Wi-Fi (13:53:59): ours 40 pings (20 s), ZeroTier 94 (47 s); the agent logged the change at 13:54:21. How much of the 20 s was the Mac joining the Wi-Fi is not known.
- **Broadcasts:** no handshake with an `x.x.x.255` address after the start of this build (last one 11:57:12, the old one), through both switches. Closed.
- **"Flush failed":** six lines in the second of the first switch ("can't assign requested address", "cannot allocate memory"), none else. No send ran into the 1 s limit.
- **Speed, 8 s, one run each:** hop up 20 Mbit/s (6153 retransmits), down 54 (1327); ZeroTier up 2 (259), down 33 (891). **The upload numbers are not valid:** a Screen Sharing stream from the MBP over ZeroTier was using the uplink at about 5 MB/s the whole time (`nettop`: `avconferenced`, `zerotier-one`). The "udp lost" column of the script counts all UDP of the machine and was drowned by it. A second try came after the MBP had left the hotspot. So the cellular upload retransmits (17526 on 2026-11-25) are still open.
- **Nothing fragmented** on cellular (0 fragments received on the mini).
- **Recorder, 12:19 to 14:05:** no silence of 2 s without a cause. Single pings lost on `home` and `work` in the same instant three times on cellular (13:22:19, 13:32:19, 13:45:08), nothing in the log. Two pings lost on `work` at 14:01:55: its cert renewal, which restarts the network (about 1 s). 13:11:13: all three, ZeroTier too, so the line.

Pages touched: this log, open-questions.

## [2026-11-26] follow-ups, fourth round: cellular upload, measured cleanly

MBP on the hotspot again (about 14:30), nothing else sending (56 UDP datagrams a second before the runs). 8 s uploads to the mini:

| run | speed | retransmits | our UDP lost on the way |
|---|---|---|---|
| hop, uncapped | 27 Mbit/s | 4194 | 3284 of 25666 (13 %) |
| hop, uncapped, again | 17 Mbit/s | 1026 | 762 of 14744 (5 %) |
| hop, capped at 10 Mbit/s | 10 | 46 | none |
| hop, capped at 5 Mbit/s | 5 | 161 | none |
| ZeroTier, uncapped | 11 Mbit/s | 480 | none |

Same as on Wi-Fi: the loss is the line's limit. TCP inside hop pushes the cellular uplink past what it takes and loses 5 to 13 % there; ZeroTier limits itself below that and is 1.5 to 2.5 times slower. No tunnel drops, nothing fragmented. The 17526 retransmits of 2026-11-25 are this. What would lower them is a queue on our side that holds TCP back before the line does (pacing, or dropping early like fq_codel); not built, see open-questions.

Pages touched: this log, open-questions.

## 2026-11-26 (fifth round) — the loss is the start of a connection; an early signal tried and removed

- Per second of the earlier runs: nearly all retransmits in seconds 1 to 3 (the TCP window goes to 2 to 3 MB, then to 0.5 MB), none after. Counted at both interfaces on the hotspot: 22456 packets left the MBP, 21722 reached the mini.
- Lab: `Wire.Queue` (how deep the line's queue is) and `TestLimitedLine`. A sender that doubles until loss loses 0.1 to 1.5 %, more with a deeper queue, the same through the tunnel and beside it. The test is a gate now (the tunnel may not lose more than twice as much, nor be below 70 % of the speed); a planted 1 % drop fails all five lines.
- Prototype in the vendored tree (not kept): test requests with the time in them every 32 packets, one TCP packet held back when the answer took 20 ms longer than the shortest. Lab: helps only with a 200 ms queue. Macs on Wi-Fi: retransmits 54, 21, 20 instead of thousands, speed 69, 37, 50 instead of 180 Mbit/s, download 3.9. The Wi-Fi's own pauses of about 100 ms set it off. Removed with `make vendor`; both Macs are back on v0.11.29-followups (control run: 147 Mbit/s, 3939 retransmits).
- `networkQuality -d` on the hotspot: 31 Mbit/s up. It does not count in `netstat -s -p tcp`.

Pages touched: concepts/loss-on-a-limited-line (new), open-questions, index, concepts/netlab.

## 2026-11-26 (sixth round) — Tailscale beside us; a filter on the MBP caps our download

- Tailscale started on the mini for the comparison (the user signed in), stopped again afterwards.
- Upload, three rounds: hop 179 to 186 Mbit/s with 708 to 3158 retransmits, Tailscale 172 to 178 with 1112 to 2837, ZeroTier 165 to 192 with 455 to 1028. Tailscale has the same burst at the start.
- Download: hop 34 to 65, Tailscale 157 to 161, ZeroTier 91 to 180. Cause found on the MBP: Microsoft Defender's network extension inspects hop's packets (56 % CPU) and not ZeroTier's. Ruled out: path, packet size (MTU 1280 to 1420), the line, Tailscale, the mini.
- Open: why it was fast at noon.

Pages touched: concepts/loss-on-a-limited-line, concepts/defender-filter-on-the-mbp (new), open-questions, index.

Correction the same evening: a repeat showed Defender's filter as busy during a ZeroTier download that was still fast, so the filter is a suspect only. The downloads are slow since the MBP rejoined Wi-Fi at 13:54, perhaps on another office network. Page and open question reworded.

20:14: the MBP switched to the office's other Wi-Fi name: same gateway and subnet, hop download still 36 to 38 Mbit/s, ZeroTier 180 to 186. The Wi-Fi name is not the cause.

20:29 to 20:45: the slow state ended by itself (hop download 145 to 179 Mbit/s, Defender's filter at 3 to 9 % CPU where it had been at 50 to 100 %). Found before that: capped at 20 and 40 Mbit/s the slow state passes clean; a test program could not make the filter busy by any way of using a socket; our send buffer is 9 kB, ZeroTier's 1 MB. A test agent with 1 MB was fast, and so was the unchanged one three minutes later: not shown, not in. The send limit of 1 s was seen ending 106 stuck sends at 20:1x to 20:2x. A test agent with 1 MB on `work` only is on the MBP and a watcher compares the two networks every 10 minutes.

Pages touched: concepts/defender-filter-on-the-mbp (rewritten), incidents/2026-11-26-mbp-send-stuck-in-kernel, open-questions, index.

21:37 to 21:45: the slow state came back for five minutes. Side by side in it: `home` (9 kB send buffer) 36 to 43 Mbit/s down and 170 up, `work` (1 MB) 9 to 10 down and 55 to 87 up, ZeroTier 129 to 191. The big buffer is ruled out. Six provoked rebinds did not bring the state on; screen sharing does not line up. The MBP is back on v0.11.29-followups (2e88874), the watcher has ended.

22:00 to 23:00: the recorder read (12:19 to 20:32). One minute of silence on `home` at 20:09:54, every send into the 1 s limit while receiving went on; the agent now replaces a socket that takes nothing for 5 s (`send_watch.go`, `SendStuckFor` in two patches). The 20 s on hotspot to Wi-Fi is the change itself (ZeroTier: 47 s). The short silences stay unexplained. The 1 in 30 failure of `TestPeerCache_SaveSkipsWhenUnchanged` fixed (both saves in one second of the clock). Recorder stopped. PR 6 opened; Actions minutes are not billed for this repo, it is public.

Pages touched: incidents/2026-11-26-mbp-send-stuck-in-kernel, open-questions, index.

22:12 to 22:40, Linux: the whole lab on the tip. All pass but `TestLimitedLine/5ms` (8 of 8 runs, with and without the new loop; passed at 16:00). Filed in open-questions. CI on PR 6 green on `75f5c50`, macOS and Ubuntu.

23:27, fleet: 24 minutes after the start of v0.11.30 both Macs have 0 lines of `send-watch`, `Flush failed`, `CRITICAL`, `WATCHDOG`, panic, rebind and failed heartbeats; pings MBP to mini 20 of 20 on both networks. The orphan node of the mini in `member-test` was deleted in the dashboard.

23:30 to 00:10, Windows 11 ARM64 in UTM, agent v0.11.30 against this tree's server on the host's bridge address (commands through `utmctl exec`, files through `utmctl file`). Works: token enrollment, service, tunnel, name lookup, restart. Found and fixed on `fix/windows-vm-findings`:

- `enrollWithToken` sent `"os":"linux"` on every system (`TestTokenEnrollBody_ReportsThisSystem`).
- The line `HOPSSH_LOCAL_API:<addr>:<token>` went to stdout, which for the system service is its log: `/var/log/hop-agent.log` is readable by everyone on the Macs, `hop-agent.log` by `Users` on Windows. With the token a local user can enroll the root agent into a network of their own and open a terminal as root. Now only into a pipe, which is what the desktop app gives the agent it starts (`TestAnnounceLocalAPI_*`). The Go tests read it through a pipe already; `clients/desktop/scripts/smoke-test.sh` was changed to.
- The split-DNS setup ran before the watcher, the path loop, the mesh listener and the local API. On Windows it starts PowerShell twice; in the VM they came 98 s after "mesh connected" on two starts, 5 s with the setup beside the rest. No test: the tests run in userspace mode, where there is no DNS setup.

Pages touched: open-questions.

00:15 to 00:25, the Ubuntu 26.10 VM joined as second device (no root there: userspace mode, started by hand). Windows to Linux: direct handshake from the Windows VM's own address, ping 4 of 4, lookup by name. Through the server: health and exec on both, a terminal on both (ConPTY on Windows: prompt, a command and its output came back). Forced renewal: Linux at once, Windows 9 s, both reachable after. The Linux agent's log has no token line (the fix).

Pages touched: open-questions.

01:00, the Ubuntu VM again, now as root with the service: kernel TUN `hop-hop`, split-DNS (the resolved drop-in fallback fired, as on 24.04 and 25.10), ping and lookup by name both ways. Restart: the Windows peer answers after 2 s. Forced renewal: at once, no "busy" or "in use". Stopped for 40 s: "sleep/wake detected (tick gap 40s)", peer answers 2 s after. No token line in the journal.

Pages touched: open-questions.

01:05 to 01:15, lab: `TestLimitedLine/5ms` three times on the tip and three times with the binaries of `bf557ea`: fails with both. The host's load average was 31 on 18 cores. Filed in open-questions; the test is unchanged.

Pages touched: open-questions.

01:55, lab: with the host idle `TestLimitedLine/5ms` passes three of three (13.0 to 14.0 against 16.1 to 16.3 Mbit/s). It was the host's load.

02:05 to 02:25, the one Windows line left unexplained: `Failed to write to log, write /dev/stderr: The handle is invalid.`, once per start. It is logrus's own complaint, not ours. The port mapper logs with logrus (`internal/portmap/portmap.go:54`), and logrus took `os.Stderr` when the process started; a Windows service has no console handles, so the write fails. Every `portmap:` line was lost, and the log got the complaint instead. Fix on `fix/windows-vm-findings`: `routeStandardLog` points the standard logrus logger at wherever the standard log writes when the line is written, so it follows the service's redirect (`TestStandardLogrus_LandsInTheAgentLog`, `TestStandardLogrus_FollowsTheLogWhenItMoves`; red before the fix, green after). In the VM with the new binary: the `portmap: no protocol available` line is in `C:\ProgramData\hopssh\hop-agent.log`, and no failed-write line after that start (the start two minutes earlier, old binary, still had one). Nebula's own lines were already fine: `nebulacfg.Logger` sets its writer.

Pages touched: open-questions.

02:30 to 02:40, two networks at once on the two VMs. A second network `vmtest2` (domain `.lab`) on the private server, both VMs enrolled into it. Windows: both interfaces up (`hop-hop` 10.42.1.3 on 4242, `hop-lab` 10.42.2.2 on 4243), each network with its own DNS forwarder on its own loopback (`127.53.0.1:53` → 15300, `127.53.0.2:53` → 15301) — a query for `.lab` sent to `.hop`'s forwarder is refused, which is that design, not a fault; NRPT sends each domain to its own. Traffic passes both ways on both networks, and a restart of the service brings both back within 6 s. Linux: the second enrollment did **not** come up at all — `installAgentSystemd` ran `systemctl start`, which does nothing to a unit that is already running, so the new network waited for a reboot. macOS (`bootstrap` after `bootout`) and Windows (stop + start) already restart what is running. Fix: `serviceStartCmd(active)` asks with `systemctl is-active --quiet` and restarts then (`TestServiceStartCmd_RestartsARunningService`, `TestInstallAgentSystemd_RestartsWhatIsRunning`; the tripwire fails on the old installer). With the fixed binary in the VM, `hop-agent install` with the service running brought `lab` up in the same minute (interface, listener, path loop, split-DNS) and both networks passed traffic both ways. Seen once and not explained: `[dns hop] WARNING: failed to cleanup DNS for .hop: remove NRPT rule: exit status 0xc0000409` — the PowerShell that removes the rules died; the next start re-registers them.

Pages touched: open-questions.

02:40 to 03:05, the two VMs again: a change of network and sleep, both of which had never run on Windows. Windows: an address change on the adapter (`netsh interface ip set address`) — `network change detected, rebinding Nebula` at 02:54:54, both networks rebound within 2 s, the tunnel to the Linux VM answering again 4 s later, about 5 s of pings lost. Sleep: the process frozen with `NtSuspendProcess` for 40.4 s (the VM has no sleep states, and this is the SIGSTOP equivalent the log already prescribes) — `sleep/wake detected (tick gap 44s)`, rebind, an out-of-cycle heartbeat, on both networks; pings were lost exactly during the freeze and 0 % after the resume. Linux: an address change recovered in about 4 s the same way. Do not use `netsh interface set interface "Ethernet" admin=disable` in that guest: the adapter never comes back and the guest agent dies with it; only `utmctl stop` + `utmctl start` recovers, and the address change tests the same path.

03:05 to 03:35, CI on this branch, two red jobs, and the same question twice: a UDP port "still held" after a close. What the logs actually said: `race (ubuntu-latest)` died with `hop: network "home" did not shut down and still holds UDP port 35997 after 1s — exiting (75)`, which is `restartInstance`'s own escalation (`recovery.go:219`) killing the test binary; `build` failed inside `TestUserspaceClose_DoesNotExit` at cycle **0** of 10, on port 54695. Both ports are in the ephemeral range, and both tests ask once, at one instant. Measured in the Ubuntu VM: 300 real start/close cycles of userspace Nebula, with four goroutines hammering the hostmap so the reader is always in its syscall — the port was still held **0 of 300**, and `/proc/net/udp` showed no socket left. The patch's give-up warning (`udp reader did not exit`) appears in no CI log, so the readers exited and the closed socket was gone. What was left holding the port, then: another socket. `go test ./...` runs packages in parallel, `cmd/agent` and `internal/e2etest` bind UDP ports too, and Nebula sets `SO_REUSEPORT` on Linux (`vendor/…/udp/udp_linux.go:46`), so a second instance binds a port that is already taken and neither one fails. The sibling helper `freeUDPPorts` already knew this and picks "below the ports the OS hands out"; `freeUDPPort` asked the kernel instead. Fix: one helper `reserveUDPPorts` for both, from the 20000–29999 band, and no port handed out twice in one test binary (`TestFreeUDPPort_NotFromTheEphemeralRange` is red on the old helper — it returned 63223 — and green on the new). Both assertions also stop glancing: `within(t, 10s, …)` waits for the port to be free and for the reconnected network to be live, and says how long it took. Nebula's close gives each reader a second before closing the socket, so "free" is a wait, not an instant. 20 of 20 and 15 of 15 on Linux after, and the whole `internal/client` package green there. **Still open:** the other failure in the same run, `TestE2E_DisconnectDuringRenewal` at `recovery_e2e_test.go:284` — `reconnect: err <nil>, live false`, so `Connect` returned no error and 100 ms later the instance was not live. `Connect` returns as soon as `startInstance` succeeds; something closed it in that window, most likely a renewal that was already in flight when the network was disconnected. Not reproduced (15 runs on Linux, 8 under `-race` here); the wait now covers it, and the mechanism is unfixed.

Pages touched: open-questions.

03:40 to 04:05, the last Windows path never run: self-update. The VM's agent was replaced with one built from this tree and stamped `v0.11.28`, the private server on the Mac reports `v0.11.30`, and `hop-agent update` on the VM did the whole thing: `Update available: v0.11.28 -> v0.11.30`, download from `/download/hop-agent-windows-arm64.exe`, SHA-256 verified, the running `C:\hop\hop-agent.exe` renamed to `.old` (Windows allows that, not an overwrite), the new binary placed, `sc stop` + `sc start`. `version` then says `v0.11.30`, the service is RUNNING, and both meshes are back: 0 % loss Windows→Linux and Linux→Windows on both networks, 1-3 ms. One thing to know: the `.old` (24 MB) was still there after the update — `cleanupOldBinary` runs at the start of `runServe` and its error is discarded, and the SCM can still hold the image of a service it just stopped. The next start removed it. So the leftover is one cycle, not permanent, and nothing tells you about it.

04:40 to 05:05, the flake that was not in the product. `TestE2E_DisconnectDuringRenewal` failed 9 times in 10 on the Mac at the line that glances at `live()` after `Connect`. The failure text was the answer all along: `TempDir RemoveAll cleanup: lstat …/home/node.crt: directory not empty`. `t.TempDir` removes the instance directory when the test ends, and a renewal POST already on its way still writes `node.crt` and `node.key` after `Stop` cancels its loop — the removal and the write race, and the test died in teardown, not in the assertion. The wait for `live()` that an earlier session added made the test quiet without fixing anything, and it hid the real question. Fix in the harness: `newE2EMesh`'s own cleanup calls `Stop` and then waits for the last `runCertRenewal` frame to leave the goroutine stacks (30 s, and it prints the stacks if one stays), so the directory is empty before `TempDir` removes it. The assertion is a glance again, so a reconnect that comes back wrong is still a failure. 10 of 10 green on the Mac. The `live false` from CI on 2026-11-27 00:36 stays unfound: 15 Linux runs and 8 under `-race` here, no reproduction. The only mechanism found that could produce it is a reload closing the running Nebula before starting the new one (the v0.10.33 ordering), which leaves `control()` nil for up to 2 s of port-free wait plus the start — but nothing in that test fires a renewal within 100 ms of `Connect` (the loop's first check is one 60 s tick in), so it stays a guess and is not claimed as the cause. The test now waits out a swap of that size (live within 5 s) and checks it is still live 3 s later: the glance passed 10 of 10 here, so the wait costs nothing, and a reconnect that never comes back or comes back and dies now fails instead of passing.

05:05 to 05:25, and the pair race that failure had been circling. Nebula opens `node.crt` and then `node.key` (`vendor/github.com/slackhq/nebula/pki.go:307`, `:320`) and refuses the combination with `ErrBadPrivKey` if they do not belong together. The renewal loop is already running while `connect` holds `startMu` and Nebula reads, so a renewal landing in that window left the new cert next to the old key: `Could not load client cert … private key is not a pair with public key in nebula cert`, the whole start fails, and the network falls to the OS stack with Nebula only on the retry. `certInstallMu` only ordered renewals against each other. Fix: `writeCertPair` takes `inst.startMu` for both writes; both writers (the renewal loop and the pre-start `fetchAndInstallCert`) go through it, and the only other `node.crt` writes are enrollment-time, into a directory with no instance. Tripwire `renew_pair_test.go::TestRenewalWaitsForTheStartToReadThePair`: red 3 of 3 without the lock, green 3 of 3 with it. Neither Mac in the fleet has logged a "not a pair" line, so the window is common to hit, not one that has been seen.

05:25 to 05:40, three small things. (1) `reloadNebula`'s cold branch — no Nebula running, which is what a failed boot start leaves — logged the failure and returned, while the hot swap schedules retry-with-backoff. The next chance was the next renewal, about 13 h later on the 24 h certs, for a failure that is usually the UDP port still held by the start that failed at boot. Now both branches call `scheduleRetryReload` (`TestReloadNebula_I6_ColdStartFailureIsRetried`: red with the call removed, green 10 of 10 with it). The retry starts in the TUN mode it was asked for (`startNebulaByMode` has no userspace fallback, unlike `connect` and the cold start) — left as it is, and the comment that claimed otherwise corrected. (2) The mini's 10 log lines containing "429" are coincidental substrings: Nebula's handshake indexes, `.429` timestamps, `ticks: 4291`. No HTTP 429 anywhere in its log, so the agent limiter (600/min) is not being hit. (3) `govulncheck ./cmd/server ./cmd/agent` on v0.11.30 found one thing: **GO-2026-6278** (GHSA-w67g-5rqw-f597, CVSS 6.9) — gorilla/websocket picks WebSocket frame **mask keys with `math/rand`**, so a peer on the path can predict the mask and inject frame content. We use gorilla on both sides: the browser terminal and event stream in, and the control plane dialing an agent's shell out (`internal/api/proxy.go:271`, `:938`). `v1.5.3` is the newest tag and still has it — that tag's note is "Reverts to v1.5.0", which undid the v1.5.2 fix — and the fix is on master only (`d67f41855da4`, "Use crypto/rand for mask key"), so the fixed version is the pseudo-version the vuln DB names. Pinned there on `deps/gorilla-mask-key` (PR 9): build, vet, `TestE2E` in `internal/api`, `-short` for `internal/api` + `internal/client` + `cmd/agent`, `make vendor` (all 10 patches apply) and `make test-race` green, `govulncheck` clean. The behaviour changes in the 14 commits between were checked against our code: a request with no `Upgrade` header now gets 426 from `Upgrade()` instead of 400, but our handlers answer that case first, so `internal/api/e2e_test.go:153` still sees 400; a client that offered subprotocols and got none now fails the handshake, and we offer none anywhere.

Pages touched: cert-renewal, open-questions.

05:40 to 06:00, PR 9 (the pinned gorilla/websocket) on the path it guards, not only under `go test`. The browser terminal is the only place we use gorilla inbound, so the pinned build was driven through the real thing: the private server on the Mac (built from `deps/gorilla-mask-key`), the Windows VM's agent, and a dependency-free probe (`$S/vm/wsprobe.py`) that sends the real `Upgrade` request with the dashboard's session bearer token, checks `Sec-WebSocket-Accept` against the SHA-1 of its own key, then hand-rolls masked client frames. Result: `HTTP/1.1 101`, accept correct, 10 text frames, and a real PTY round-trip — the probe typed `echo PIN$(echo CHECK)_OK` once the agent's banner arrived and read back `PINCHECK_OK`, which is what the shell printed, not what was typed. That last detail is the lesson: the first version of the probe asserted a marker that was also in the command it typed, so terminal echo alone made it pass. Assert a marker the shell has to produce.

06:00 to 06:25, why the Windows VM was listed with the Linux icon, and what now fixes it. Only enrollment ever wrote `nodes.os` and `nodes.arch`, and the token path guessed: `internal/client/enroll.go` posted a literal `"os":"linux"` in the token-enroll body (the device flow already used `runtime.GOOS`), and the server stores `body.OS` as given — it never substitutes its own. `scripts/install.sh` pipes the token to `hop-agent enroll --token-stdin`, so every machine installed that way was listed as Linux, whatever it was. `RecordHeartbeat` (`internal/db/nodes.go`) never touches those columns, so a wrong value is permanent. The agent-side fix (`72f2165`) is on `fix/windows-vm-findings` only — it is **not in v0.11.30 or any tag**, so released agents still enroll wrong. What corrects them is this: the heartbeat body now carries `runtime.GOOS` and `detectArch()`, and the handler writes them through `NodeStore.SetPlatform` when they differ from the row (the beat is every 30 s per node, and this handler is deliberately write-free otherwise). `COALESCE(NULLIF(?, ''), ?)` because an agent before v0.11.31 omits the fields — no opinion must not erase what a newer agent reported. Tests, red before the fix: `TestSendHeartbeat_ReportsItsOwnMachine` (the body had no `os`), `TestE2E_HeartbeatCorrectsPlatform` (against the real server: a node enrolled as linux/arm64 is windows/amd64 one beat later, and a beat without the fields leaves it). On the real machines: the Windows VM's row on `vmtest` went `os=linux` → `os=windows arch=arm64` within one heartbeat of the new binary, its fresh enrollment on a third network reported `windows/arm64` at once (that agent is built from this branch, so it proves `72f2165`, not a release), and the Linux VM's rows stayed `linux` — the correction is not a blanket overwrite.

06:25, one Windows swap gotcha for the next dev-deploy: `Stop-Service hop-agent` and then `Copy-Item` over `C:\hop\hop-agent.exe` fails with "being used by another process" even though the service reports STOPPED — the SCM still holds the image of the service it just stopped. The rename-then-copy that self-update already uses (`hop-agent.exe` → `.old`, which Windows allows for a running image) is what works; `cleanupOldBinary` removes the `.old` on the next start.

Pages touched: log, concepts/e2e-tests.

07:00 to 07:40, the fleet on the fixed code, and what our firewall really opens.
(1) **Production is on everything that was broken.** The Nomad job runs
`ghcr.io/trustos/hopssh:v0.11.30` and sets `HOPSSH_NODE_PRUNE_AGE_HOURS = "0"`, so
the control plane no longer deletes a node for being quiet (cause L). Both Macs run
agent v0.11.30. The renewal deadline is now a countdown to a fixed instant, read
live on the mini: `due in 20m21s`, then `19m21s`, `18m21s`, `13m21s` (cause E). A
watcher is waiting for the mini's `home` renewal to land so the reload can be seen
in the log, not only scheduled.
(2) **The office loss is not "the office network".** In the worst hour `home` lost
9 % in both directions between the two Macs while `work` between the same two lost
nothing; over 40 hours 0.59/0.63 % against 0.16/0.09 %. Corrected in
[[concepts/loss-on-a-limited-line]] and reopened in [[open-questions]]. The lab pair
(two networks on the same two VMs, 1000 pings each) is clean, so it is not our
two-network plumbing either. What would settle it is a packet count on the wire
during a lossy minute; the run that does it (5 pings a minute per network for 40
minutes, counting pings, wire packets and the agent's unfiltered log together) was
refused by the permission classifier on the office Mac and needs the user's OK.
(3) **The UDP rule protects nothing the TCP rule has not already given away.** Read
off the live `nebula.yaml` on the mini: inbound is TCP on every port from the `node`
group, TCP 41820 from `admin`, and ICMP — no UDP. `hop client join` allows inbound
ICMP only, so a joined client accepts nothing from the mesh. The control plane's own
lighthouse allows all three protocols. So opening UDP between nodes costs no
exposure that all-TCP does not already allow; firewall rules (roadmap #13) are the
thing that would actually restrict anything.
(4) `govulncheck ./...` on this branch: one reachable finding, the gorilla/websocket
one that PR 9 pins. Nothing else.

07:43, the renewal seen in production, and the release gate for v0.11.31.
(1) **A renewal on the mini, end to end, in the log.** `home`, agent v0.11.30,
kernel TUN: `07:42:06 cert OK, renewal due in 21s` → `07:43:06 cert needs renewal
NOW (past half its life)` → `attempting renewal POST` → `stopping Nebula mesh
connection (kernel TUN)` → `Nebula interface is active interface=utun6
networks=[10.42.1.2/24] udpAddr=0.0.0.0:4242` → `Nebula restarted with new
certificate (mode: kernel)` → `HTTP server restarted on new Nebula mesh listener`
→ `certificate renewed successfully` → `network-change watcher started`. No
"address already in use", no retry line, no CRITICAL, no watchdog trip. That is
cause E (a fixed renewal instant, counted down in the log) and the close-before-
start reload of v0.10.33 working on a real machine, not only in a test.
(2) **`TestE2E_Upgrade` against the released binaries: PASS (140.18 s).** Built
v0.11.30's `hop-server` and `hop-agent` from `refs/tags/v0.11.30` in a worktree
(`go mod vendor` + `make patch-vendor`), with `PortmapEnabled = false` in the old
tree so an old agent cannot touch the router of the machine running it. Old server
+ old agent enroll, then the new ones take over, then two forced renewals and a
ping. Helper: `$S/field/build-old.sh`.
(3) **`make preflight` green on `fix/windows-vm-findings`** (vet, `go test -short
./...`, and `-race` over `internal/mesh`, `internal/client` and the vendored
nebula + nebula/udp). Remaining release item: the same tests on Linux (rule 13).

08:20, the client's tests as root on Linux, and the release gate.
(1) **Five path tests fail as root on real Linux and pass as an ordinary user on
the same machine** (and on the Mac): `TestE2E_NewTunnelStays`,
`TestE2E_StartsWhereBothHear`, `TestE2E_MeetOnTheLAN`,
`TestE2E_QuestionMovesNobody`, `TestE2E_NoAnswerToADeniedAddress`. Their numbers
were the ones that look like a path bug: `still sent to 127.0.0.1:9 after
1.000354208s`, `no tunnel to 10.42.1.2 in 3s`, `first answer after 1.02s, want
under 0.8s`. Nothing of ours is wrong: `readTunMode` upgrades a network to kernel
TUN whenever the process is root, so the harness asked for userspace (`tun:
{user: true}`, a `tun-mode` file saying userspace) and quietly got a real TUN
device, while every peer in these tests lives on a 127.0.0.x address, which only
the userspace netstack answers. Found only because rule 13 was followed and the
package was run as root on Linux for the first time.
(2) **Fix:** `tunUpgradeAllowed` in `internal/client/nebula.go` (a variable;
production is `isPrivileged`), used by `readTunMode` and `currentTunMode`;
`newE2EMesh` refuses the upgrade for its own process. Tripwire
`TestE2E_RootStaysInUserspace`, which fails if the harness ever starts a kernel
device. Green in the Ubuntu VM as root: the five pass again (5.60, 5.61, 12.08,
11.13, 19.62 s) and the tripwire passes (5.51 s).
(3) **A start failure took the whole package's results with it.** In
`TestE2E_NewTunnelStays` the `tunnel()` helper dereferenced the hostmap entry
without checking; when there was no tunnel it panicked, and a panic in a test
binary stops every test after it, so the run reported one crash instead of the
five failures that were there. `tunnel()` now fails its own test.
(4) **The release gate had holes; now it is what a laptop runs.** `make
test-race` (the only `-race` run over the Nebula code we patch) was in no release
path, the kernel-TUN test (which found V, W and X) was in none either, and
`release-desktop.yml` built shipped Windows and Linux binaries in jobs that waited
for nothing. `release.yml`'s test job now runs `make preflight` plus the
kernel-TUN test as root in a fresh network namespace, and all three desktop build
jobs need `preflight`. Tripwire: `internal/cigate/workflow_test.go`, red with 4
findings before the workflows changed, green after.
(5) **What `-race` over the vendored Nebula actually runs.** `go mod vendor`
carries no upstream test files, so the only tests in those packages are the ones
our patches add: `hostinfo_remote_race_test.go`, `remote_list_relays_race_test.go`
and the hostmap/control testers in the root package, and in `nebula/udp` only
`udp_darwin_batch_test.go` and `udp_darwin_listenout_pipeline_test.go`. On Linux
and Windows the `nebula/udp` argument therefore compiles and runs nothing — the
batched UDP and TUN code is tested on a Mac only, as CLAUDE.md already says.

09:05, the client package as root on Linux, end to end.
(1) After the userspace pin, `internal/client` as root on the Ubuntu VM is
green: 1089.91 s, 3 skips, no failure. The kernel-TUN close test as root in a
fresh network namespace passes there too (2.30 s) — the pair CI's release gate
now runs.
(2) **One tripwire could only ever pass on the machine that built it.**
`TestInstallAgentSystemd_RestartsWhatIsRunning` found `service.go` with
`runtime.Caller(0)`, which returns the path as the compiler saw it; run from the
VM it read the path of `service.go` on the Mac and failed. It was the only source scan in
the repo written that way — the other 27 use a path relative to the package,
which is also why they failed loudly (not silently) when I first copied the test
binary to the VM without its tree. Now relative like the rest. A scan that reads
a source file must name it relative to the package, or it tests the build
machine, not the test machine.
(3) **`internal/api` and `cmd/agent` cannot be run as root in that VM**: their
end-to-end tests build `hop-server` and `hop-agent` themselves (`go build
./cmd/server`), and the VM has no Go. They ran as root in the podman
`golang:1.26` container instead (no `/dev/net/tun` there, so the agent stays in
userspace). Running them as root on a machine with a real TUN device needs a Go
toolchain in the VM — not installed, because that is a download.

09:40 to 10:00, v0.11.31, and the agent's end-to-end tests as root with a real TUN device.
(1) **Released.** `make release` ran the full gate first (cmd/agent 266.5 s,
internal/api 403.6 s, internal/client 217.6 s, `-race` green) and tagged
v0.11.31 from merge commit `554c290`. Release and Release Desktop green; the
image `ghcr.io/trustos/hopssh:v0.11.31` is pushed; production moved to it in
`oci_nomad_cluster` `7c0b0d1` (`HOPSSH_NODE_PRUNE_AGE_HOURS = "0"` kept).
(2) **Go 1.27.4 in the Ubuntu VM** (user's OK), so the agent and server tests now
run there as root with `/dev/net/tun`. `internal/api` end to end: ok, 140.7 s.
`cmd/agent`: one test failed, `TestE2E_Lifecycle`, twice, for one reason: the
agent is a separate process, so the userspace pin of 08:20 does not reach it, and
as root it moves itself to a kernel TUN device as an installed service does.
Then the "both in userspace" check failed, and the known gap "every renewal ends
all open sessions of an in-app network" reported **FIXED** — with kernel TUN the
kernel holds the agent's end of the TCP session and a renewal replaces only
Nebula, so the shell lives on. That is the product working; the gap is
userspace only. The test now expects the mode the agent picks (`agentTunMode`:
root means kernel) and, in kernel mode, asserts as an ordinary test that the
shell survives the renewal. Green as root in the VM (97.3 s) and as a user on the
Mac (110.2 s, the gap still reported there). Planted on the Mac (mode forced to
kernel): fails at the status line and at "the open shell is dead after the
renewal of a kernel-TUN network", the two places it should.

13:00 to 13:50, how firewall rules could be set: research, design, two reviews.
The question was whether rules belong in the UI. Three agents read the code, the
dashboard and five products' own docs; one drafted a design; two checked it,
one against the code and one looking for ways it breaks. Result:
[[concepts/firewall-rules]] (proposed), raw notes in `raw/firewall-rules/`.
(1) **Today nothing can change a running firewall**: the block is written once at
enrollment, the heartbeat carries no rules, and Nebula's in-place reload, which
keeps conntrack, is never called (no `*config.C` is kept).
(2) **The reviews moved the design**: TCP 41820 must stay open from `node` too,
since every peer's keepalive dials it, or a restrictive rule makes the watchdog
restart the network every ~4.5 min; a rejected policy must leave the running
rules and the file as they were, never close and restart.
(3) **Seven things found on the way, each checked by hand**: the OS-stack
fallback serves the agent API on `:41820` on every interface; a deleted node's
address is reused while its cert still works (`NextNodeIndex` takes MAX over the
nodes still listed); four writers of `nebula.yaml` without a lock, routes not
atomic; DNS buttons vs API; capability and route writes not audited; Nebula's
firewall pointer swap is a data race; a stale heartbeat comment.

14:00 to 14:15, two of those seven fixed, test first (branch `test/lifecycle-root`,
not pushed). (1) **A network whose Nebula is down serves nothing**: the OS-stack
listener is gone (`serverset.go`), not moved to loopback, because nothing needs
it: renewal and heartbeats are outbound, and the dashboard reaches an agent only
through Nebula. On Linux it could also keep another network's kernel-TUN
listener off `<mesh IP>:41820`. Once Nebula comes up, `rebindMesh` starts the
mesh listener. Tests in `internal/client/fallback_listener_test.go`: on the old
code two failed with `listening on [::]:41820 (OS stack)`; the third, recovery
after a failed start, passes on both. (2) **A deleted node's address is not given
out again**: migration 008 adds `released_node_ips` and a trigger on every
delete of a node (API, prune, network cascade, by hand); `NextNodeIndex` never
goes below the highest address ever used, and in a full /24 reuses only one
released more than 48 h ago (`ErrNetworkFull` otherwise; before, a full network
failed in `pki.NodeAddress`). Red on the old code: `.3` came back after the delete
of `.3` (`internal/db/node_ip_test.go`), and `TestE2E_AddressNotReused` saw the
deleted and the pruned address come back from the real server. Five planted bugs,
each caught at the line meant for it; removing the cleanup trigger left 2 rows,
which shows that a network's cascade does fire the node trigger. Not checked:
whether `sqlc generate` (run by hand only, not in CI) parses `CREATE TRIGGER`.

14:15 to 14:45, the gate and a review of the plan. The whole Go suite on the Mac
passed in the second of two runs; in the first, one health check of
`TestE2E_Proxy` hung for the route's 30 s while both ends had started a tunnel
at once. Alone it passed 45 of 45, and in 35 of those the same double tunnel
formed without harm, so load is part of it (open question filed). The changed
packages passed in the Linux VM as user and the two new client tests as root.
Two reviewers read the draft plan against the code
(`raw/firewall-rules/plan-review-2026-11-27.md`). Found: agents probe clients on
TCP 41820, which a client's ICMP-only firewall drops, so an agent whose only
peers are clients sees the network as stuck (read, not run); a second plain
writer of `nebula.yaml` (`listenport.go:73`); a Nebula reload callback cannot
return an error, so validation has to build a scratch firewall first; "new
networks only" needs no heartbeat field, a network column sent at enrollment is
enough. Corrected in `concepts/firewall-rules.md`.

15:35 to 16:10, the first small fixes of the approved plan, each red on the old
code first. (1) **A full network answers 409 with a JSON error**, not 500, on all
four ways to add a node (`allocNodeIP` in `internal/api/enroll.go`;
`TestE2E_NetworkFull` failed on all four before). The agent's local API already
turns a 409's `error` into the message the user sees
(`TestDeviceFlowPoll_NetworkFull`). (2) **The debug listener binds 127.0.0.1**:
with `--token` and no enrollment it served exec, shell and upload on `[::]:41820`
(`TestE2E_DebugListenerLoopback` in `cmd/agent`, red on the old code). (3) The
heartbeat comment says 60 s; `HeartbeatInterval` is marked unused. (4) **DNS
create and delete accept the owner and admin members**, plain members get 403,
outsiders 404 (`requireAdmin` in `internal/api/dns.go`); the dashboard shows
Delete to admins only (it showed it to every member). `TestE2E_Access` was red on
the old code (an admin got 404); a planted bug without the admin check was caught
by both `TestE2E_Access` (member got 201) and the source scan. Loose ends filed in
`open-questions.md`.

16:10 to 16:25, **one lock for every writer of `nebula.yaml`** (step 3 of the
plan). Seven functions write the file; each now holds `lockNebulaYAML` from its
read to its write and writes with `writeNebulaYAML`, which also keeps
`nebula.yaml.bak`. `startInstance` restores a missing, empty, unparseable or
cut-short file from a whole backup (`repairNebulaYAML`; "cut short" is a missing
top-level key, since `yaml.Marshal` writes them in alphabetical order).
`atomicWrite` now uses a temp file of its own (`os.CreateTemp`) and syncs it
before the rename. `applyRoutesUpdate` saves `routes.json` only after the
rewrite worked; before, one failed rewrite made the routes count as applied for
good. Red on the old code: the renewal and routes writers run at once lost a
change in 281 to 300 of 300 rounds (4 runs; 224 to 234 on Linux, whose `/tmp` is
tmpfs), and 8 writers of one path saw 208 to 219 of 320 `atomicWrite`s fail.
Planted bugs, each caught for the stated reason: no repair call (Nebula got an
empty file), the routes writer without the lock (the race test and the source
scan, which names the function), one fixed temp name (176 of 320 writes failed),
routes saved first (routes never reached the file). On the way: **`upgradeTunMode`
replaced the whole `tun` section** when a user-mode agent was installed as root,
which dropped `unsafe_routes`; `routes.json` said they were applied, so they were
never written again. Fixed to change only the device
(`TestUpgradeTunMode_KeepsRoutes`, red first). Also: rsync from macOS copies
AppleDouble `._*` files (426 in the VM's copy); Go's build skips them, a test
that globs `*.go` does not. Sync with `--exclude='._*'`; the source scan now skips
what the build skips.

16:25 to 16:30, **golden tests of every firewall block** (P0, step 4). `git show`
of the commits that changed a firewall block gives three agent blocks (80fdbaa:
TCP from group `server`; 791ac0b: TCP 41820 from `admin`, TCP from `user` and
`agent`; 41ce077 to today: TCP 41820 from `admin`, TCP from `node`) and one client
block (3f30d27 to today: ICMP only), all in `internal/client/testdata/firewall/`.
`firewall_golden_test.go` reads them through `nebula.AddFirewallRulesFromConfig`
with a recorder, so it compares what Nebula would install, not text. It pins:
each old block still parses and allows what it did; today's agent template (both
TUN modes) and client template give the newest block; the production file of
2026-05-02, rewritten by `yaml.Marshal`, gives today's; and `ensureP2PConfig`, the
routes and renewal writers, `upgradeTunMode` and the repair leave the firewall
alone, for the oldest block too. Planted: TCP from `node` widened to any proto
(caught, both TUN modes, the message lists the new rule), TCP 41820 added to the
client (caught), `ensureP2PConfig` dropping the ICMP rule (caught), a fixture
edited (caught). Green on Linux. The client's template text moved into
`clientNebulaConfig`, since `writeClientNebulaConfig` writes to `/etc/hop-client`.

16:30 to 16:55, **a firewall preset per network, and the keepalive of clients**
(step 5: items 3 and 6 of the plan). Migration 009 adds `networks.firewall_preset`:
the column's default is `all`, and the same migration sets every existing row to
`tcp`, so old networks keep what their devices run (`TestMigration009_FirewallPreset`
builds a database at 008 first). The token, device-flow and bundle answers send it
as `firewall`; the client join answer does not. `agentFirewallYAML` renders `tcp`
(today's block, byte for byte) or `all` (every protocol from `node`, with
`inbound_action: drop` written out); an empty or unknown value gives `tcp`, never
more. Red before the change, with two real Nebula peers
(`internal/client/firewall_e2e_test.go`): UDP from one agent to another did not
get through, and an agent whose only peer was a client counted 0 of 1 probes
alive. The first red run of the UDP test was wrong for another reason: the
harness's certificates had no groups, so no `groups: [node]` rule could match;
they now carry `node`, as the server's do. How UDP is seen without a listener:
gVisor answers a datagram to a closed port with ICMP port unreachable, the read
of a connected UDP socket does not wake on it, and the next write returns
"connection refused". Item 6 went to the client side (TCP 41820 from `node`)
because an agent can't tell a client's node from an old agent's. Golden tests
now also record what happens to a packet no rule allows, and pin the two new
blocks as fixtures dated 2026-11-27. Planted, each caught for the stated reason:
`all` rendered as `tcp` (UDP test and golden), the client rule's group renamed
(keepalive test and golden), `inbound_action: reject` (golden), an unknown preset
rendered as `all` (golden), the migration without its UPDATE (old network "all")
and with default `tcp` (new network "tcp"), the bundle naming `tcp` (API e2e), the
local API dropping the answer's preset (agent e2e: a real agent wrote `tcp` rules).
The netlab's `TestUDPBetweenDevices` was a known gap; its network is new, so it
now asserts that UDP gets through (passes in the VM). The same VM run failed
`TestE2E_DebugListenerLoopback` (step 1's test, until then run on the Mac only):
the VM's installed agent listens on port 41820 at its mesh addresses, and the
test took any answer there for the debug listener. It now asks for `/health`
with the debug token, which only its own agent knows, after checking that
loopback answers. With the listener planted on every interface the Mac reports
each address; in the VM the planted listener can't bind beside the installed
agent and the test fails waiting for it. The whole gate then passed in the VM
(Linux arm64): `internal/client` 267.6 s, `internal/api` 409.6 s, `internal/db`
5.3 s, `cmd/agent` 272.6 s; on the Mac 248 s, 385 s, 5.4 s, 398 s. (Times of today's entries from 14:15
on were corrected afterwards from the commits and the session's clock; they had
run ahead by up to three hours.)

17:00 to 17:55, **the proxy hang** (step 6: item 13 of the plan). Not the two
tunnels: one is enough. A scratch test of 4 s of back-to-back health checks
through the real server hung 10 rounds of 10, at requests 514 to 3167, 0.26 to
1.58 s in (17:03 to 17:13, load about 5). Each hang was a new connection whose
SYN got no answer at all. gVisor lets a SYN reopen a connection in TIME_WAIT
only when a listening socket is there (`handleTimeWaitSegments`, `connect.go`);
Nebula's userspace service accepts through the forwarder and has none, so the
SYN and every retry were dropped until the TIME_WAIT ended 60 s later, past the
server's 30 s timeout. The side that closes first keeps the TIME_WAIT, and
with `DisableKeepAlives` that is the agent. A/B with two peers in one process
(17:21, load 3.8): listener closes first, 3 stalls in 776 connections and 3 in
364, each a dial that timed out after 3 s; dialer closes first, none in 25,760
and 26,469. Upstream unchanged (gVisor's `go` branch, Nebula master). Fix:
`patches/gvisor-time-wait.patch`, a SYN that may reopen a TIME_WAIT goes to the
stack's forwarder when no socket listens (new `Stack.TransportProtocolHandler`).
`TestE2E_ConnectAgainAfterTimeWait` (internal/client, 2000 connections, each
under 800 ms): red 3 of 3 without the patch (connections 251, 190, 210), green
3 of 3 and then 20 of 20 with it (17:29, load 3.1, 124 s); one run passed
through the new path 47 times. A planted variant that drops the SYN once was
caught ("<nil> after 1.003s"). `TestE2E_ProxyBackToBack` (internal/api, the
real server, 4 s): red 5 of 5 without the patch (health checks 769 to 894,
0.36 to 0.41 s in, 503 after 30.0 s), green 10 of 10 with it (8454 to 8856
checks each; 17:51 to 17:54, load falling from 17 to 5). Under `-race` gVisor
takes about 0.5 s for a connection (dial p50 237 ms, echo p50 285 ms; without
`-race` p50 172 µs and 136 µs); the profile is the race runtime and the
scheduler. So both tests skip under `-race`, with `raceEnabled` in each
package; 800 connections under `-race`, 2 of them through the new path, gave
no report. The scratch tests are gone.

17:55 to 18:40, **the gate, a review of the patch, and a test of it without
Nebula** (step 6, continued).

- The gate on the Mac (17:55 to 18:07, load 5 to 22): build, vet and
  `go test ./...` passed (`cmd/agent` 417 s, `internal/api` 405 s,
  `internal/client` 254 s). The race run failed in `internal/client` on
  `TestE2E_FirewallUDPBetweenAgents` (from 45c94c7), not on the patch. Its UDP
  probe gave two tries one deadline. A gonet read does not wake for the ICMP
  "port unreachable"; the next write returns it as "refused". Under `-race`
  the first read used up the deadline, and the second write failed on that
  instead of on the refusal. Red 3 of 3 under `-race` (18:07). With a deadline
  per try it passed 5 of 5, and `TestE2E_KeepaliveReachesClient` beside it
  5 of 5 (18:09 to 18:11). The planted bug (UDP left out of the `all` block in
  `agentFirewallYAML`) is still caught, 2 of 2 with and without `-race`.
- `TestE2E_ProxyBackToBack` became a count, 2000 checks instead of 4 s, so it
  is the same test on a slower machine. In the VM (18:02 to 18:05) it failed
  5 of 5 without the patch (checks 169 to 1426, 503 after 30.0 s) and passed
  5 of 5 with it (2000 in 4.1 s; on the Mac 0.9 s).
- A review of the patch (17:56 to 18:03; 11 findings, each checked by a
  skeptic, then by me in the code) led to three changes. A SYN+ACK no longer
  takes the new path: the forwarder refuses it, so it ended the TIME_WAIT for
  nothing. `TestTimeWaitReopen` is new: two bare gVisor stacks, no Nebula; the
  server accepts through a forwarder and closes first, then the client
  connects again from the same port, once to a server that accepts and once
  to one that refuses. It is in the race run, where a connection between the
  bare stacks takes 75 to 380 ms. The 800 ms bar of
  `TestE2E_ConnectAgainAfterTimeWait` went: over Nebula one lost packet on a
  loaded machine fails it, and `TestTimeWaitReopen` pins the answer to the
  first SYN instead. Without the patch that test still failed 3 of 3, at
  connections 55, 237 and 319 (18:24, load 36: VMs and other programs).
- `TestTimeWaitReopen` without the patch (18:30 to 18:34): 10 of 10 failed,
  both cases, and 10 of 10 under `-race`; each second connection timed out
  after 3 s. With the patch 10 of 10 passed under `-race`. In the VM (18:34)
  10 of 10 failed the same way without it, and 10 of 10 passed with it. A half
  fix that lets only the resend through was caught at 1.00 s (18:23).
- In the VM (18:29 to 18:31), with the patch as it is now: `TestTimeWaitReopen`
  5 of 5, `TestE2E_ConnectAgainAfterTimeWait`, `TestE2E_FirewallUDPBetweenAgents`
  and `TestE2E_KeepaliveReachesClient` 3 of 3 each, `TestE2E_ProxyBackToBack`
  3 of 3.
- The race run again on the Mac (18:35 to 18:40): passed, `internal/client`
  281 s, with `TestTimeWaitReopen` in it; both tests through Nebula skipped.
- Left for the firewall work (item 17), from the review, read and not run:
  the conntrack reach on port 41820 ([[open-questions]], under the
  `TestE2E_Proxy` entry).

18:40 to 19:10, **the audit log** (step 7: item 12 of the plan). A scout read
every route; 19 that change something wrote no entry, among them removing a member, deleting
a network, approving a device and downloading a bundle. `TestE2E_Audit`
(internal/api, the real server) does each of 28 audited routes as the user who
may, then reads every actor's `/api/audit`: who, network, node and details,
for 24 entries. It also checks that no entry holds an invite code, enrollment
token, device code or bundle token, and that every route that is not a GET is
in `auditedRoutes` or, with a reason, in `notAudited` (logout, the anonymous
device code, renew, heartbeat, clipboard announce). Red at 18:49 with 20
entries missing. A machine enrolls and fetches its bundle without a session, so
migration 010 adds `nodes.created_by`, written in the same transaction as the
node by every path that creates one, and those two entries name that user; a
token or bundle from before the migration gets none (they live 10 and 15
minutes). Green at 19:00; `internal/api` and `internal/db` passed (140 s, 6 s),
and `TestE2E_Upgrade` against v0.11.30 both ways (144 s). The `KnownGap` for
member removal in `TestE2E_History` reported itself fixed and went. 11 bugs
planted one at a time (19:01 to 19:06), all caught for the stated reason:
[[concepts/e2e-tests]]. The coverage map: `raw/audit/coverage-2026-11-27.md`.

19:10 to 20:00, **an adversarial review of the audit work**, four findings
confirmed. (1) Removing a member or revoking an invite that was not there
wrote an entry, and of 16 DNS deletes of one record at once several did: the
stores did not say whether they deleted anything. The three delete queries
are `:execrows` now (sqlc's generated shape, written by hand: `make generate`
needs a download not approved), the stores return `(bool, error)`, and the
handlers write the entry only for the delete that deleted; HTTP stays 204.
(2) The secrets check missed the agent tokens (enroll, join, device poll, the
bundle) and the user code; all are in it now. (3) Four actions were "audited
elsewhere" on trust; `TestE2E_Audit` does them itself now (shell, exec, a
proxied request, node delete). (4) The route gate trusted every GET; the GETs
that change nothing are a list of 27 (`readOnly`), the node health check is in
`notAudited` with its reason, and a route must be in exactly one of the three
lists. The racing DNS delete was caught only now and then: the test client
opens a new connection per request, so 16 deletes rarely met (3 of 10 runs).
With the connections opened first they arrive together: 10 of 10, and the
test without a plant passed 10 of 10. 21 planted bugs, all caught, each for
its own reason (`TestE2E_Audit` lines: "N entries … want 1", "an entry holds a
secret", "no entry …", "list it in exactly one of …"). What is left:
[[open-questions]], 2026-11-27 audit entry.

20:05, the audit work committed (a212291). 20:07 to 20:15, **firewall rules,
phase 1** (step 8: item 16), the server side, drafted while the audit gates
ran. The five points the owner asked to settle are in
[[decisions/firewall-rule-sets]]. Migration 011 (a network's own rules with a
version, rule sets owned by one user, which sets a network has attached), the
store (`internal/db/firewall.go`: a change and its check of node IDs in one
transaction), the rules (`internal/fwpolicy`) and eight routes with
`ETag`/`If-Match`. `TestE2E_Firewall` (the real server): who may change what,
428/409/400 for a missing, stale or malformed version, two changes against one
version store one, what is refused stores nothing, sets per user, attach only
by the network's owner and only their own sets, a change of an attached set
checked in every network it is in, delete only once attached nowhere, a
network's delete takes its attachments and not the set, a deleted node stays
in the rules that name it, a new enrollment gets the preset. Its first run
failed: `sourceNodeID` was accepted, since Go's JSON decoder matches field
names without regard to case (it is `sourceNodeId`, so nothing was lost); the
case now sends a field the API does not know, which is refused. Also
`TestE2E_Access` (8 rows), `TestE2E_Audit` (6 routes, attach and detach of
the same set at once write one entry), `TestE2E_DeleteNetwork` (the two new
tables). The agent learns the `ping` preset: TCP 41820 from `admin` and
`node`, ICMP; golden fixture `agent-2026-11-27-ping.yaml`. Two planted bugs in
that block: one only broke the build (vet counts the `%d`), so it proved
nothing, replaced by one that keeps it (`node` → `admin`), caught by
`TestFirewall_TodaysTemplates` for that reason. Agents of v0.11.31 and before
ignore the preset and write `tcp`. Next: the Firewall tab, a review, the gates.

20:15 to 20:25, **the Firewall tab** (`frontend/src/lib/components/firewall-tab.svelte`,
a tab of a network's page), tried in a browser against a local server with two
devices and an admin member. As the owner: a rule (tcp 22 from one device to
the other) and the `ping` preset saved as version 1; a change made through the
API meanwhile, then a save from the tab: 409, the tab says so and reloads
version 2. A rule set with port 0: 400, shown with the rule and the value; with
443 it is saved, attached, its Delete greyed while attached, detached and
deleted. Each change is in the audit log under its own label, and the refused
save is not. As the admin: preset and rules can be changed, an attached set is
shown read-only, and attaching is left to the owner. The tab says plainly that
devices do not apply the rules yet, and that a preset reaches only devices that
join from now on with an agent newer than v0.11.31. Fixed on the way: "1
rules", and the reason a set cannot be deleted was only in the tooltip of a
disabled button, which some browsers never show. `svelte-check`: the 5 errors
from before, none new.

20:27 to 20:55, **a review of phase 1**: nine agents, each finding checked by
one that tried to refute it. Three hold, each reproduced; one was refuted.
- **A rule set renamed to a name its owner already has: 500.** The store
  returned the unique violation as it was, and only the create mapped it to
  409. Now 409 for both, and nothing changes. A stale version is now **412**,
  not 409: RFC 9110 requires 412 for a false `If-Match`, and the tab has to
  tell "someone changed this first" (reload) from "that name is taken" (keep
  what was typed). `TestE2E_Firewall` checks both; red before the fix.
- **The tab threw away an unsaved change of the network's rules** on attach,
  detach, saving or deleting a rule set (each reloaded everything), and a
  refused save of the network's rules closed an open rule-set editor. Now a
  reload keeps an unsaved change together with the version it was made
  against, so if someone saved meanwhile its save is refused (412) and not
  written over theirs. A rule set saved against a stale version reopens as it
  is now.
- **A device of another network read "deleted device"** in the editor of a
  set that is not attached here. It reads "not a device of this network" now;
  in the network's rules and in an attached set an unknown device is still a
  deleted one (an attached set can name only devices of the networks it is
  attached to, and IDs are never reused).
- Refuted: "members cannot see that a rule set changed". They see the set,
  its version and its time. What holds of it: the audit entry of a set's
  change says in how many networks the set is, not in which; the attach
  entries say which. Left as it is.

The dashboard had no tests of its own. `frontend/tests/firewall-tab.test.mjs`
(`npm test`, and a CI step) compiles the tab's real script with Svelte's
compiler against a fake API and calls its functions: 9 cases. 10 bugs planted
one at a time in the tab, all caught, each by the case about it.

20:43 to 20:56, **33 bugs planted in phase 1** (store, migration, handlers,
rule checks), one at a time: all caught, each by the line about it. Four were
first "caught" only because they did not compile (a variable left unused): a
build failure is not a test noticing anything. Rewritten so that they compile,
the tests catch them. Three showed only the known-gap notes of
`TestE2E_Access`; the line that failed was behind them. The planting script
now calls a plant that does not compile BROKEN, and leaves the known-gap
notes out. Details: [[concepts/e2e-tests]], "Firewall rules".

21:00 to 21:42, **phase 2 designed; ports of a range bounded first.** Two
designs of how a device applies the rules, ranked by two judges
(`raw/firewall-p2/design-review-2026-11-27.md`; the code map beside it); the
chosen one is in [[concepts/firewall-rules]], "Delivery and apply", and what it
found in Nebula is in [[open-questions]]. While checking it, measured on the
vendored Nebula (v1.11.2): **Nebula keeps an entry of about 800 bytes per port
of a range, per rule.** One rule for TCP 1-65535 took 50 MB and 70 ms to build;
ten from ten /32 sources 226 MB; a hundred 1.7 GB and 4.4 s. The same hundred
over 1-4096 take 108 MB, over 1-40 1 MB. Phase 1 accepted all of it, so a
network's rules could have run every device of the network out of memory once
phase 2 sends them (twice during a reload, old and new). Now the ports the
rules reaching a device cover together — the network's own rules and every
attached set — are at most `fwpolicy.MaxPorts` (4096, about 3 MB), checked on
every change that adds rules: the network's rules, a set's change (in every
network it is in) and an attach; refused with 400 saying that a rule for every
port is port "any". `TestValidateRules_Ports`, `TestPorts` and the "wide"
section of `TestE2E_Firewall` were red before it. 9 bugs planted, all caught,
each by the line about it: a change of the network's rules, of a set or an
attach not counted; a set's old rules counted beside its new ones; the
network's own rules left out of a set change; a range counted as one port;
the bound off by one; one list not checked; the refusal answered 500.

21:43 to 21:51, **a network is managed from its first save or attach on.**
Phase 2 sends a network's rules to its devices only once someone chose them:
a network with a `network_firewall` row. A save wrote one; an attach did not,
so a network with only attached sets would never have reached its devices.
An attach now stores an empty row at version 0 (updated at 0, by nobody), the
versions don't change, and a detach of the last set leaves the row, since a
device that applied a set's rules must get the preset back, not keep them.
The answer says `managed`. `TestE2E_Firewall` was red before it at three
lines (a save, an attach, the last detach). 6 bugs planted, all caught, each
for its reason: an attach that writes no row, resets a saved network's
version, or stamps the rules as updated; the flag never read; a detach that
ends it; the flag left out of the answer.

**`make patch-check`** (`scripts/patch-check.sh`, 10 s): against a pristine
vendor tree built offline from the module cache (`go mod vendor -o`), each
patch applies alone, all apply in order and in reverse order with no fuzz and
give the same files, and the pristine tree with them is all of `vendor/`. The
firewall swap of phase 2 has to touch `interface.go` (in `read-loop.patch`)
and `outside.go` (in `paths.patch`), so the rule "no file is in two patches"
became "hunks and the lines around them are apart, and patch-check passes"
(`patches/README.md`). Planted: a patch that repeats a hunk of
`read-loop.patch` (fails in order and in reverse order, and the two orders
differ), a line added to `outside.go` (touched by a patch) and to `cert.go`
(touched by none) in `vendor/` (both fail). It passes on the 11 patches here
and in the Linux VM with GNU patch 2.8 (given a pristine copy, as the VM has
no module cache). In `make preflight` and CI's build job.

21:52 to 22:10, **patch `firewall-swap`** (phase 2 of firewall rules, its
first step). A reload of the firewall section swapped the interface's
firewall with a plain pointer write while the packet threads read it on every
packet (finding 6 of [[concepts/firewall-rules]]; upstream v1.12.0 is the
same). The field is now an `atomic.Pointer`; five reads in `inside.go` and
`outside.go` and four in `interface.go` load it. `TestFirewallSwapIsSafeToRead`
reloads the firewall 200 times while the main goroutine reads it: without the
patch it fails 5 of 5 under `-race` (and passes without), with it 30 of 30.
The same patch adds `Control.CheckFirewall(text)`, which builds the firewall
a text would install without installing it (under `recover`: no certificate
panics) and returns its rule hash, and `Control.FirewallRuleHash()`.
`TestCheckFirewall` pins why: `ReloadConfigString` of a rule Nebula refuses
(`proto: foo`) returns nil, logs, and keeps the old rules. The patch touches
`interface.go` and `outside.go`, which other patches touch too; patch-check
passes, after it learned to delete the `.orig` that Apple's `patch` keeps when
a hunk lands at an offset (in one of the two orders; the files are the same).
`make test-race` green, and the two tests, build and vet in the Linux VM.

22:15 to 23:30, **firewall rules, phase 2: the devices apply them**
([[concepts/firewall-rules]], "Built"). The heartbeat answer of a managed
network carries the device's policy (`fwpolicy.Resolve`, its fingerprint
`Delivered.Sum`); the agent checks it (`Delivered.Check`: preset, ports,
sources inside the network, the fingerprint), renders its own block, has
Nebula build it (`CheckFirewall`), reloads in place only when the rule hash
differs, checks the hash, and writes `nebula.yaml`. Its next heartbeat says
what it runs; the server keeps one report per device (`node_firewall`,
migration 012) and the Firewall tab shows each device as applied, pending,
refused or without a report. A beat ends applied, refused (not tried again
on that Nebula) or later (a start in progress, a reload over 5 s, a file
changed since Nebula loaded it). Found by reading: when only the backup
`nebula.yaml.bak` failed, the old rules were reloaded although the file had
the new ones; now that is applied. Tests: `TestE2E_FirewallDelivery` in
`internal/api` (real server) and in `internal/client` (two real peers, 35 s
under `-race`), `TestManagedFirewall`, `TestRecordReport`,
`TestE2E_FirewallApplied` in `cmd/agent` (real server and agent process,
131 s), and the tab's `npm test` (11). 21 bugs planted, all caught; one only
after the test was fixed ([[concepts/e2e-tests]], "Firewall rules on the
devices"). Green on the Mac (vet, and the tests of `internal/api`, `db`,
`fwpolicy`, `client`, `cmd/agent`, `mesh`, `authz`) and in the Linux VM as a
user and as root, where `TestE2E_FirewallApplied` ran in kernel TUN mode
(134 s) and the client's test skips the read-only directory. Not run on
Windows. Known gaps in [[open-questions]].

## 2026-11-28 — firewall rules, phase 3: the device switch "Block incoming" and "who can reach"

23:30 to 01:30, **phase 3 built** ([[concepts/firewall-rules]], "On the
device"). Each network on a device has a switch "Block incoming from other
devices": the file `block-incoming` in the enrollment's directory, set by
`hop-agent block-incoming on|off --network <name>`, by the desktop app
(Settings, per network) or by `POST /local/block-incoming`. While it is on,
Nebula runs what hopssh always keeps (TCP 41820 from `admin` and from every
node, ICMP) and nothing else; `nebula.yaml` keeps the network's rules, and
a policy from the heartbeat still goes there, so switching off brings them
back. Applied at once by an in-place reload (no new handshake), and by
every start. The heartbeat's report says `blocked`, from what Nebula runs;
the Firewall tab shows the device as blocking incoming, and a new list on
the device's row, "Who can reach this device", shows what the network's
rules, its sets and hopssh let in (`GET
/api/networks/{id}/nodes/{nodeId}/firewall`, `fwpolicy.Reaching`), struck
through while the device blocks. Found by the real-process test
(`cmd/agent`'s `TestE2E_BlockIncoming`): the heartbeat an agent sends at
start-up (`warmPeersFromHeartbeat`) carried no report, so for one beat after
every restart the dashboard said "not blocked". Every heartbeat now carries
it; the client test counts beats that don't. The tab and the list were
checked in a browser against a test server with three devices (one
blocking, one without a report). 24 bugs planted (17 in Go, 7 in the
dashboard's script); 22 caught at first, the other two after two checks
were added ([[concepts/e2e-tests]], "Firewall rules: the device switch").
Green on the Mac (vet, and the tests of `internal/api`, `db`, `fwpolicy`,
`client`, `cmd/agent`, `mesh`, `authz`; `cmd/agent` alone took 731 s, so a
gate needs `-timeout 30m` as the Makefile has it: the default 10 minutes
killed it twice) and in the Linux VM as a user and as root. The first root
run looked green but was not: `internal/api` took 0.8 s and `cmd/agent`
1.8 s, because every real-server test skipped (UDP 42001 was in use while
they started, and outside CI the harness skips then). Run again with `-v`
they ran (`cmd/agent` 632 s, `internal/api` 325 s; only `TestE2E_Upgrade`
skipped, which needs `HOP_E2E_OLD`). Read a gate's times, not only its
`ok`. Not run on Windows. Open points in [[open-questions]].

## 2026-11-28 — item 14: deleted devices refused with `pki.blocklist` (not released)

A device deleted in the dashboard kept a cert valid for up to 25 hours, and
every device and the lighthouse accepted it. Now the server records every
cert it issues (`node_certs`, migration 013, written in the transaction that
writes the node's cert), a network's blocklist is its certs whose node is
gone and that have not expired, the lighthouse reloads it in place (on a
delete or the API's prune, every 30 s, at a start), and every heartbeat
answer carries it. The agent checks it, keeps it in `blocklist.json`, never
lists its own cert, and gives Nebula the active entries as `pki.blocklist`
by an in-place reload, at every start and in the start's warm-up heartbeat
(the agent owns the key; `nebula.yaml` never has it). Measured: the
lighthouse ends the deleted device's tunnel 1 to 1.5 s after the refresh; a
device 5 to 8 s after the heartbeat; with real processes, cut off 67 s after
the deletion (the next heartbeat, 60 s ± 10 %). Found in review before the
code: a device that renews in a loop before it is deleted could push its own
certs off the 4096 entries; a node now holds at most 16 unexpired certs, and
a renewal over that is answered 429 (`Retry-After: 3600`). A delete and the
API's prune now refresh DNS too, so `TestE2E_DNS`'s known gap is a plain
check, and `cmd/agent`'s `TestE2E_DeletedPeer` (a device in the mesh before
the delete, cut off only by the agent) is a plain test.

The review of the built change confirmed three faults on the device, all
fixed. (1) A reload that can't read the CA keeps Nebula's old pool, logs,
and returns no error; the device took the list as in force and never tried
again. Patch `control-api` now has `Control.CABlocklist`, and the device
compares what the pool refuses, not the text it loaded. (2) A heartbeat took
the running Nebula before the start lock, and a renewal's restart has no
warm-up heartbeat, so a list saved during a restart waited for the next
beat. The Nebula is taken under the lock, and a restart (and a retried one)
gives the new Nebula the list saved then. (3) A reload over 5 s went on
alone while the next beat queued another behind it, and one built from the
text before it could undo it (a beat turning "Block incoming" back off): one
in-place reload at a time now, and one built from older text is refused. The
full gate then found the 16-cert cap breaking `TestE2E_RateLimits` and
`TestE2E_ManyAgents`, which renew in a loop; both fitted to it. 31 bugs
planted, 29 caught, the other two can't fail (the lighthouse's own cert left
out of its list, which is never in `node_certs`; the check after a reload
that the pool took the list, which only changes the log line)
([[concepts/e2e-tests]], "Deleted devices"). The race run found one test
that assumed an order: b's fingerprint is random and sorts first about one
time in 16; the expected list is sorted now. A second review of the fixes
(four candidates, each checked by another agent) confirmed one more fault,
which fix (3) brought in: the switch "Block incoming" while a reload of over
5 s had not finished was refused, and nothing gave it to Nebula before its
next start. Every heartbeat now gives Nebula the switch when it runs the
other state (`reapplyIncomingBlocked`);
`TestE2E_BlockIncoming_AfterBusyReload` failed without it, both ways. Two
candidates were refuted, and one, older than item 14, is in
[[open-questions]]. Green before the switch fix on the Mac (vet, gofmt,
every package; `internal/client` 429 s, `cmd/agent` 826 s, `internal/api`
144 s; 14 skips, all for another OS), with `-race` on the vendored Nebula
packages, `internal/client` (475 s) and `internal/mesh`: no race, and in the
Linux VM as a user and as root (13 skips: the OS-specific ones and
`TestE2E_Upgrade`, which needs `HOP_E2E_OLD`). As root `internal/api`'s
`TestE2E_Audit` took 580 s once; alone it took 2.9 s three times and 3.65 s
in a second full root run ([[open-questions]]). After the switch fix, green
again on the Mac (`internal/client` 450 s, `cmd/agent` 653 s; 14 skips),
with `-race` on `internal/client` (492 s, no race), and in the VM as a user
(472 s and 654 s; 12 skips) and as root (491 s and 583 s; 13 skips). Not run
on Windows. Concept page [[concepts/deleted-devices]]; open points in
[[open-questions]].

## 2026-11-28 — self-endpoints in the heartbeat checked and capped (not released)

The addresses a device reports in its heartbeat (`selfEndpoints`) were kept
as sent and given to every other device of its network, which hands them
to Nebula and writes them to its peer cache: no bound on how many, no check
that each is an address a peer can send to. One device could put a megabyte
in every answer to its peers. Nebula keeps the first 10 per address family
of what it is given and only then drops what it refuses, so junk in front
pushed the real addresses out. Found in the review of item 14. Now the
server keeps, in the order sent, only addresses a peer can send to (not
port 0, with a zone, unspecified, loopback, multicast, link-local,
0.0.0.0/8, 240.0.0.0/4 or in 10.42.0.0/16, every network's mesh), each once
(IPv4 written as IPv6 counts as IPv4), at most 10 per address family
(`nebula.MaxRemotes`), each with the lifetime sent at its own index
(`selfEndpointHints`, `peerCanSendTo`). A report with nothing usable clears
what the device said before, and a heartbeat that dropped any logs one
line. Real agents send only such addresses, so nothing changes for them.
`internal/api`'s `TestE2E_SelfEndpoints` (real server) was red before: the
list came back as sent, junk first and all 12 LAN addresses after it.

Two reviews. The first found one cap of 10 for both families (ten IPv4
addresses pushed every IPv6 one out) and a lifetime multiplied before it
was compared (a huge one wrapped and expired the address at once). The
second found that an address with a zone got through: `[2001:db8::7%eth0]`
and `[2001:db8::7]` were kept as two, `[::%eth0]` is not unspecified to
`netip`, and a zone can be any length, so ten entries could still carry a
megabyte; also 0.0.0.0/8 and 240.0.0.0/4, and no test had an IPv4-mapped
address of a refused class (`TestPeerCanSendTo` now). Each was made red
before its fix. 17 bugs planted, all caught ([[concepts/e2e-tests]],
"Self-endpoints"). `internal/api` and `cmd/agent` green on the Mac (797 s and 652 s) and in the VM as a user (498 s and 808 s) and as root (732 s and 585 s); one skip each time, `TestE2E_Upgrade`. Not run on Windows. Left open
([[open-questions]]): the agent bounds nothing it gets in
`peerEndpoints`; a real agent never sends an empty list, so what a device
no longer has stays with its peers until it expires; a directed broadcast
or a NAT64 address is let through; a peer gets the self-endpoints after the
lighthouse's list, so Nebula may take fewer than 10 of them (as before);
a device can make the server log a line per heartbeat (as the firewall
report already could).

Also explained: `TestE2E_Audit`'s 580 s as root (log of item 14) and 680 s
as user today. It waited for its turn (`takeTurn`, one hop-server per
machine) until `cmd/agent`'s tests ended, then ran in a second; in the
last root run 585.8 s against `cmd/agent`'s 584.6 s. A
package's time in a run of several is not its own.

## 2026-11-28 — the turn's deadline, the generated code checked, a device's own addresses first, item 4, the API docs (not released)

**A real-server test waits as long as `go test` lets it.** `takeTurn` (one
hop-server per machine) gave up after 25 minutes whatever `-timeout`
allowed; `cmd/agent`'s run alone takes 11 minutes in the Linux VM. It now
waits until a minute before `-timeout` ends the binary (an hour without
one). `TestTurnDeadline`.

**The generated database code matches the migrations.** 008 to 013 went in
without `make generate`; the next one would have changed what
`GetNetworkByID` and `ListAllNetworks` return. Regenerated with sqlc
v1.30.0; `make sqlc-check` (`sqlc diff`) runs in CI's build job and in
`make preflight`, and `TestGeneratedDatabaseCodeIsChecked`
(`internal/cigate`) fails when either stops running it.

**A peer gets a device's own addresses before the lighthouse's list.** The
peer's Nebula keeps the first 10 per family of what the server sends, so
ten lighthouse entries pushed out a NAT-PMP mapping only the device knew.
`TestMergePeerEndpoints_SelfEndpointsFirst` was red (the mapping came
11th).

**Item 4: an existing network moves to "Everything" and back.** The
Firewall tab already did it (the first save makes a network managed, and
the heartbeat answer carries the preset with no rules); nothing tested it.
`TestE2E_FirewallTCPNetworkToAll` in `internal/api` (real server) and
`internal/client` (two real Nebula peers): UDP passes from the device's
next heartbeat and stops after "TCP only", on the same tunnel. 5 planted
bugs, all caught; `TestE2E_FirewallDelivery` missed two of them
([[concepts/e2e-tests]]). Agents up to v0.11.31 and `hop client join`
devices keep their block.

**The API docs.** `swagger/` was made in April: 15 of the 33 documented
paths, no firewall route. Worse, the page at `/swagger/` loaded and
`doc.json` answered 500 the whole time: http-swagger v2.0.2 reads swag v1's
registry, and `swagger/` registers with swag v2. The server now serves
`doc.json` itself; `TestE2E_APIDocs` (real server) was red with the 500 and
checks the served paths against `swagger/swagger.json`. The spec no longer
names `localhost:8080` as its host, so "Try it out" calls the server the
page came from (checked in a browser). `make swagger` regenerates with the
version go.mod has (v2.0.0-rc5, the same bytes every run); `make
swagger-check` regenerates and fails when `swagger/` changed, in CI and in
`make preflight` (`TestGeneratedAPIDocsAreChecked`). Checked: it fails on
the April docs. Only handlers with an `@Router` annotation are in the
docs: 41 operations; `/api/heartbeat`, the members, invites
and clipboard routes, among others, have none ([[open-questions]]).

Gates before the API docs: Mac `cmd/agent` 634 s, `internal/api` 778 s,
`internal/client` 449 s (14 platform skips); VM as a user 803 s, 480 s,
471 s, as root 753 s, 150 s, 475 s (13 skips, all for another system or
for a user without root). One failure in the VM as a user,
`TestGeneratedDatabaseCodeIsChecked`: its copy of `ci.yml` was older than
the commit (the rsync left `.github/` out); green after syncing it. With
the API docs: `internal/api` and `internal/cigate` on the Mac (149 s, no
skips) and in the VM as a user and as root (151 s, 150 s), the item-4
client tests in the VM as a user and as root. The first Mac run caught
the new route missing from `TestE2E_Audit`'s table. Not run on Windows
(the VM is gone from UTM).

A review of item 4 and the API docs, each finding checked by a skeptic,
kept three of four. The TCP-only step had no sign that the tunnel still
carried anything: a reload that leaves b with no tunnel to a, and no error
back, passed every check but the new one (a reach TCP 41820). The docs
test compared path names only: a host named again and an operation that
differs both passed; it compares the whole document now. And
`swagger-check` compared with the index, so docs only staged passed it; it
compares with the last commit. Each made red first. The fourth, that
`internal/cigate` reads only the CI line and not the recipe, was refuted:
a recipe made to do nothing would show in review, and a substring check
of it would not stop that.

**The real-server tests filled the disk.** Each test process builds
`hop-server` in a temporary folder of its own (about 54 MB), and nothing
removed it: 478 folders and 26 GB on the Mac, and in the Linux VM a full
`/tmp`, which failed the gates with "no space left on device" and
"database or disk is full". The folder's name now carries the process's
pid, and the next build removes the folders of processes that have ended
(`TestSweepBuilds`, `TestBuildSweeps`). Six planted bugs, each caught by
the check written for it: a sweep that removes nothing, one that removes
everything, a build that does not sweep, a name without the pid, a pid
not cut from the name, names it cannot read removed. Two of them did not
compile at first and were made again. Folders from before, named
`hop-e2e-bin<digits>`, go by hand.

A review of the fix, each finding checked by a skeptic, kept four of
five. Nothing tested a living process the user may not signal: a sweep
that took EPERM for "ended" removed root's folder and passed; pid 1 is in
the test now. `filepath.Glob` read a "[" in the temp path as a pattern,
so nothing was swept there (and with the right name a folder next to it
could be); it reads the folder instead. `TestBuildSweeps` failed on its
second run with `-count=2`, since the build runs once per process; the
test resets it. And a comment read as if the folders from before went
too. The fifth, refuted only for want of a Windows machine: there
`FindProcess` fails for a living process it may not open, which counted
as ended; only "no such process" (ERROR_INVALID_PARAMETER) does now.
Three more plants, each caught by the check written for it, and the six
earlier ones again on the new code; the Windows branch is cross-compiled
only, not run.

Gates with it: `internal/api`, `internal/cigate` and `internal/e2etest` on
the Mac (149 s, 0.3 s, 2.7 s) and in the VM as a user (150 s, 0.0 s,
0.6 s) and as root (150 s, 0.0 s, 0.6 s), no skips; the two sweep tests
with `-count=3` on both. The VM's `/tmp` stayed at 3 %, with one folder
left, the last run's.

## 2026-11-28 — the Mac's race job failed two runs of three; a data race in Nebula's handshake (not released)

CI's `race (macos-latest)` failed `TestE2E_BlockIncoming` in two runs of
three, each time at another line ("a's keepalive does not reach b", "the
policy does not let a in", "after the refused requests a does not reach
b"). Two causes, neither a fault of the product's firewall.

**The checks waited too little.** A handshake hop takes 1 ms, 56 ms under
`-race` on 18 CPUs and about half a second under `-race` on two; a UDP
check gave an answer one second from its first write, a TCP dial and a
keepalive dial 2 s. With `GOMAXPROCS=2` the test failed 5 runs of 12 here,
at the lines CI named and two more. The checks now wait `reachWait` (4 s),
a UDP probe writes again every quarter second, and a keepalive cycle is
run again (three times at most) while no dial got an answer. A check that
expects no answer waits the full 4 s, so a leak that answers late is
caught too.

**A data race in Nebula.** With the checks sending that often the race
detector failed one run of twenty: `continueHandshake` read
`len(hh.packetStore)` for a log field under the handshake's own lock,
while `cachePacket` adds to it under the manager's. Upstream v1.11.2 and
v1.12.0 are the same. In production it is a wrong number in a log line at
worst; under `-race` it fails whatever test sends while a handshake is
being answered. Patch `handshake-cache` reads the count under the
manager's lock. `TestE2E_PacketsWhileHandshaking` closes a tunnel forty
times and sends every millisecond until it is back: red in 10 of 10
processes without the patch, green in 10 of 10 with it. With 10 rounds it
was red in only 5 of 8, and since the detector reports one pair of stacks
once per process, `-count` says nothing about the odds.

After both: `TestE2E_BlockIncoming` on two CPUs under `-race` passed 20 of
20 in one process and 10 of 10 in separate ones. On **one** CPU it still
fails 2 of 3, at the 3 s waits for "the dashboard hears it at once"; that
is a check of the product's own promptness, and no CI machine has one
core, so it stays. Three planted bugs in `firewall_block.go`, each caught
at the line written for it: a live switch that does not block (UDP and
TCP reach b), a start that does not block (after a restart a reaches b),
switching off that does nothing (the answer and the heartbeat). A review,
each finding checked by a skeptic, kept one of six: a comment gave the
wrong reason for the keepalive's second try.

Gates: `make patch-check` (13 patches, 36 files); `make test-race` on the
Mac (`internal/client` 605 s, `internal/mesh` 20 s, Nebula and its `udp`);
in the VM without `-race` (it has no C compiler) `internal/client` and
`internal/mesh` as a user (564 s, 12 s) and as root (556 s, 12 s).
Seen on the way and left: `GOOS=windows go vet ./internal/client` stops at
`renew_sleep_test.go` (`syscall.SIGSTOP`), as it did before this change.

The push failed CI's `build` in 26 s: `make patch-check` found
`handshake_manager.go.orig` in `vendor/`. `paths.patch` has hunks below
the new one in that file, so applied after it they land six lines lower,
and `patch` keeps a `.orig` then. `make patch-vendor` now removes them, as
`patch-check` already did in its own trees. Here the check had passed
because `vendor/` was edited by hand and the patch made from it: a new
patch is checked only after `go mod vendor` and `make patch-vendor` from
nothing, which is what CI does. Done that way it fails without the change
and passes with it.

## 2026-11-28 — vet stopped for Windows; the block-incoming test on one CPU (not released)

`GOOS=windows go vet ./...` stopped at two places and nothing ran it:
`internal/client/renew_sleep_test.go` used `syscall.SIGSTOP`, which Windows
does not have, and six e2e test files of `internal/api` used `newHousehold`
from `e2e_test.go`, which is built everywhere but on Windows. The SIGSTOP
test moved to `renew_sleep_unix_test.go`; the six files got the same build
line as `e2e_test.go` (on the Mac the package lists the same 32 `TestE2E_*`
as before). `make vet` now runs for darwin, linux and windows, so CI and
`make preflight` stop at the next such file.

`TestE2E_BlockIncoming` gave the heartbeat that the switch sends 3 s. On
one CPU under `-race` it took 0.8 s to 2.0 s in eight measurements, and
earlier the same day the wait ran out in two runs of three there. It waits
`2*reachWait` (8 s) now: 8 of 8 on one CPU and 3 of 3 on two, each in its
own process. The loop's own heartbeat is a minute away, so the wait still
tells the two apart: with the switch's `signalHeartbeat` taken out the test
fails at that wait, 2 of 2. The failure at 3 s did not show again in the
four runs measured before the change, so how often it failed is known only
from the three earlier runs.

## 2026-11-29 — the tests on Windows, in a VM (not released)

First run of the test binaries on Windows (Windows 11 ARM64 in a local VM,
as an administrator): built on the Mac for windows/arm64 and run there in
each package's directory. Go 1.27.4 was put in the VM later, for the tests
that build hop-server themselves.

Two faults of the product:

- **selfupdate**: a download that was refused left its temp file
  (`hop-update-*`) next to the program. The file was still open when it
  was removed, and Windows does not remove an open file. It is closed
  first now. `TestE2E_Update/no_such_binary` showed it.
- **`atomicWrite`** (enrollments, certs, peer cache): with several writers
  of one file the rename failed with "Access is denied", 161 of 320 writes
  in `TestAtomicWrite_ConcurrentWriters`. On Windows the rename is tried
  again for up to two seconds (`renameOver`). The test takes 1.0 s to
  2.7 s there now, 3 of 3.

Three faults of the test harness `internal/e2etest`, which had never run
on Windows: hop-server was built without `.exe`; a server that did not
start made `Stop` panic on a nil process; and `ended` took an ended
process for a living one while a handle to it was open, so the build
folders were never swept (it asks the exit code now,
`ended_windows.go`). Windows has no SIGTERM, so there the harness ends the
server at once and a shutdown is not tested. `TestBuildSweeps` and
`TestE2E_APIDocs` (the real hop-server, on Windows) pass.

Eight tests assumed Unix and were changed, not switched off: path
separators, `os.Getuid` (always -1 on Windows), equal clock stamps in two
order checks (`stamp()`), `echo`/`sh` in the agent's exec tests, an open
file in a temp directory. Two checks are skipped on Windows because what
they check does not exist there: the 0600 mode of `node.key` (the config
directory of the service belongs to SYSTEM and Administrators, read with
`icacls`) and the service file of uninstall (the SCM has none).

A review of these changes found one more fault of the product, there
before them: when the new binary could not be put in place on Windows,
the running one, already moved aside to `.exe.old`, was not moved back,
and the next update could not start. `replaceBinary` moves it back
(`TestReplaceBinary_PutsTheOldOneBack`, on every system). Left as it is:
`writeCertPair` holds `startMu` while it writes, so a rename that keeps
being refused on Windows now holds a connect or a reload for up to 4 s.

After that, in the VM: `internal/client` 448 pass, 15 skip, none fail;
`internal/mesh`, `internal/selfupdate`, `cmd/hop-field`, `cmd/agent`,
`internal/e2etest` pass; `internal/api` passes, without the eight e2e
files that are not built on Windows (two were excluded there before; the other six
use the helpers of one of those, `e2e_test.go`, and are excluded with it so
that the package builds). Not run on
Windows: `-race` (no C compiler there), the service under the SCM, a real
network change.

## 2026-11-29 — Wi-Fi to a phone hotspot and back, on the MBP (v0.11.32)

The MBP at the office pinged the mini at home on two networks, five times
a second, plus one 1372-byte ping a second, while it went from the office
Wi-Fi to a phone hotspot (00:13) and back (00:27).

| | to the hotspot | back to Wi-Fi |
|---|---|---|
| pings lost (of 5 a second) | 7 and 6 | 19 and 18 |
| silence | about 1.5 s | about 4 s |

On the hotspot, 13.5 minutes: no ping lost on either network (about 4000
each), median 37 ms, and none of 800 big pings lost per network. The path
was direct all the time (`46.10.240.91:4242`/`:4243` in the handshake and
in the recorder); a relay was asked for at each switch and not needed.
Sleep, on the office Wi-Fi: the lid was closed for 143 s (00:44:53 to
00:47:16, "Clamshell Sleep" in `pmset -g log`). After the wake both
networks answered again in about 4 s (18 pings of 5 a second lost); in
that time the Wi-Fi came back with a new address, and the paths were
direct again at once. Sleep on the hotspot was not measured.

## 2026-11-29 — the race detector in the Linux VM; a handshake test that failed there; a UDP socket that stops sending (not released)

The Linux VM got a C compiler (gcc 15.3.0, libc6-dev), so `-race` runs
there for the first time. `TestE2E_PacketsWhileHandshaking` failed in the
first run of five packages at once. How often, measured:

| Run in the VM (6 CPUs, `-race`) | Result |
|---|---|
| `./internal/client` alone | 5 of 5 pass |
| the one test under 8 busy loops | 34 of 35 pass |
| five packages at once | fails 2 of 3 |
| six copies of the test and 12 busy loops | fails 6 of 6 |

**Cause.** We write `handshakes.try_interval: 20ms` with 10 tries
(`internal/nebulacfg/defaults.go`), so Nebula gives a handshake attempt
up after 20·(1+…+10) = 1.1 s; upstream's default (100 ms) is 5.5 s. A
machine that needs longer than that to answer never catches up while
the other side keeps sending: it answers attempts the sender has already
dropped, and the test wrote a datagram every millisecond, each of which
keeps a new attempt going. In the logs b answered `initiatorIndex`
values a had timed out 0.5 to 1 s before. An overloaded machine and a
short window, not a deadlock and not the `handshake-cache` patch.

Two explanations were wrong and cost an hour: that the patch takes its
locks in an order that can deadlock (the order is `hh` then `hm`
everywhere, upstream too), and that ended handshakes leave timers that
shorten later ones (a fresh instance has the same 1.3 s).

**The test** now stops sending for 3 s when a tunnel has not come back
in 3 s (then 9 s, 15 s …), and does not fail when there is no tunnel to
close. With that: 18 of 18 pass under the load that failed 6 of 6
(three rounds of six copies). With `handshake-cache.patch` reversed it still fails
with a data race, 3 of 3 on the Mac.

**Not shown:** the one failure in 35, "a has no tunnel to b": a tunnel
seen a moment before was gone. b had started handshakes of its own just
before; which packet removed a's tunnel is logged only at debug level.

**The window itself** is a product question: [[open-questions]].

### A UDP socket on a userspace network stops sending

A test written for the wrong explanation hung for ever in a UDP write.
Nebula's userspace service (`service/service.go`, upstream v1.11.2)
reads each outgoing packet from gVisor's channel endpoint and never
releases it. gVisor counts a packet against its socket's send buffer
until it is released, so a UDP socket takes about 340 kB and then every
write waits for ever (no deadline: for ever). TCP is not counted that
way. Nothing in the product sends UDP through the service today (the
mesh DNS listens on an OS socket); the tests do, and any future use
would have met it.

Fix: `patches/service-udp-send.patch`, one `packet.DecRef()` after the
bytes are copied. Test: `TestE2E_UDPKeepsSending` (`./internal/client`),
2000 datagrams of 1000 bytes; without the patch "datagram 343 was not
taken within 5 s".

A lesson for new tests: first run with `-v` and a short `-timeout`.
Three runs of ten minutes each went by before the hang was seen.

Review (two lenses, each finding checked by a second reader): the new
test let a socket pass that refused every write, so it now counts the
datagrams taken (about 1430 of 2000 on the Mac, 1590 on Linux, 1000 on
Windows; the rest report the peer's refusal; 343 without the patch) and
wants 600. One finding stands and is not changed: the inbound side of
the same file ([[open-questions]]).

Gates: `make patch-check` (14 patches, 36 files), `make vet` for three
systems, `make test-race` on the Mac; in the Linux VM the same packages
with `-race -p 1` and the kernel-TUN and the two new tests as root; in
the Windows VM the two tests. Installed for this: gcc and libc6-dev in
the Linux VM, Go 1.27.4 in the Windows VM.

## [2026-11-29] ingest | a removed member's credentials are refused; a handshake attempt lasts 5 s

Two decisions of the user, on branch `feat/membership-check-handshake-window`.

**1. What a removed member made stops working.** `Enroll`, `Poll` and
`DownloadBundle` ask whether the maker (`nodes.created_by`; for a device
code the one who approved it) is still the owner or a member
(`mayStillEnroll`, `internal/api/enroll.go`). A token is refused like a
wrong one (401), a bundle like a used one (404), a device code with 403
and the reason, which the agent shows. `Poll` checks before it claims the
code. Test: `TestE2E_RemovedMemberCredentials`; before the change all
three answered 200 and two nodes enrolled. What is left:
[[open-questions]].

**2. `handshakes.retries: 22`** (`nebulacfg.HandshakeRetries`). We set
`try_interval: 20ms` in April 2026 for faster first tunnels and left the
tries at 10, so an attempt lasted 1.1 s where upstream's settings give
5.5 s. 22 tries last 5.06 s; the first ten go out at the same times as
before, and a relay is asked for on every try as before. Written for new
enrollments, `hop-agent join` and the lighthouse; `ensureP2PConfig` adds
it to existing configs at the next start. Tests: `TestHandshakeWindow`
(`internal/client`), `TestLighthouseHandshakeWindow` (`internal/mesh`).

The lab, 10 tries against 22 (the 10-try binaries through
`HOP_NETLAB_BIN`):

- New `TestSlowLines` (two homes, 300 ms each way on each line): at 10
  tries "a cannot reach b over the mesh within 1m0s", at 22 the first
  answer after 2.4 s and direct.
- One full run each: all pass. Seven scenarios showed other numbers
  (`TestRouterReboot` direct after 2 s for 0 s, `TestTwoInOneHome`
  direct for relay, `TestBadLine` 2.08 s for 1.48 s), so those ran four
  more times at each setting: the same spread at both. `TestBadLine`'s
  longest silence 1.2 to 2.3 s at 10 and 1.2 to 2.0 s at 22;
  `TestTwoInOneHome` to the other home is relay or direct at both (it
  has no limit on that); `TestRouterReboot` direct after 0 to 2 s at
  both.
- `TestRoaming`, home to mobile, has its two values (3.8 s and 7.6 s,
  [[concepts/netlab]]): the long one in 8 of 13 runs at 10 tries and in
  8 of 13 at 22.

No limit of the lab was changed.

Review (ten readers, each finding checked by a second): `Poll` claimed
the code before the check, so a database error cost the machine its
code; moved. Four findings stand as written in [[open-questions]].

Pages touched: 3 updated (log, open-questions, concepts/netlab).

## [2026-11-29] ingest | the release gate found a data race in Nebula's rebind count

Before a release of main (PR 11 and 12 merged) `make preflight` failed
on the Mac: `TestE2E_UDPKeepsSending` passed (1463 of 2000 taken) but
the race detector reported a read in `sendNoMetrics` (inside.go) against
a write in `RebindUDPServer` (control.go). Nebula counts the rebinds in
`Interface.rebindCount`, an `int8`, so that each tunnel asks the
lighthouse again after one; the write is under the Control's state lock,
the read on every send is under nothing. Upstream v1.12.0 is the same.
The network of the dev Mac changed during the run and Nebula's own
network-change monitor rebound; the agent's watcher does the same on
every network change, so the product runs this too. What a wrong read
costs: one lighthouse query a packet early or late. Not from PR 11 or
12; the new test only sends long enough to meet it.

Test first: `TestE2E_RebindWhileSending` rebinds every tenth of 200
sends. Under `-race` it reported the same two lines on its first run.
Fix: patch `rebind-count` makes the count an `atomic.Int32`. The line it
changes in control.go was context of a hunk of `control-api`, which
gave up that one line so that each still applies without the other.
With the patch the new test and `TestE2E_UDPKeepsSending` passed 3 of 3
under `-race`.

A review of the fix (two readers) pointed at the other half: each
tunnel keeps the count it last saw in `HostInfo.lastRebindCount`, and
every sender to that host (the packet threads, the connection manager,
the path loop's probes, the handshake manager) read and wrote it with
nothing between them. The test got a second sender (`ProbeEndpoint`
from the test's own thread) and reported inside.go:396 against :400 on
its first run. The patch makes that field atomic too; 3 of 3 since.

The same day, on main before this fix: Linux VM as root (kernel-TUN
test 3 of 3, `internal/client`, `internal/mesh`, `internal/nebulacfg`)
and Windows VM (`go vet ./...`, and the client, mesh, selfupdate,
nebulacfg, e2etest, api and agent packages) passed.

Pages touched: 1 updated (log). Also `patches/README.md`, CLAUDE.md.

## [2026-11-29] ship | v0.11.33 released and running everywhere

`make release` after the gate: v0.11.33 (`230715e`), both release workflows green. Server: the Nomad job set to the tag, `/version` answers v0.11.33. `sudo hop-agent update` on the Mini and the MBP: v0.11.32 → v0.11.33, checksum verified, every network back with a valid cert, pings across the work and home networks 0 % loss. Not seen yet: a renewal on v0.11.33.

Docs: absolute paths of the development machines replaced with paths relative to the repo (`CLAUDE.md`, this log, two notes, two scripts' default key path, the comment in `.claude/settings.json`). The two entries in `CLAUDE.md` that still said "not released" name their release now (v0.11.29, v0.11.30), from the branch `docs/v0.11.30` that was never merged.

## [2026-11-30] verify | first renewals on v0.11.33: all five on time

The night after the update, read from both agents' logs at 08:05. Every network renewed at half the life of its cert, at the minute the agent had announced the evening before, and Nebula restarted with the new cert each time:

| machine | network | announced at 22:20 | renewed |
|---|---|---|---|
| Mini | work | in 4h30m | 02:51:16 |
| Mini | home | in 9h33m | 07:53:16 |
| MBP | home | in 2h24m | 00:45:44 |
| MBP | member-test | in 3h19m | 01:40:44 |
| MBP | work | in 6h29m | 04:49:44 |

All certs valid afterwards (16 to 24 h left). One night, two Macs; Linux and Windows have no long-running device yet.

## [2026-11-30] ingest | one "Add a device" panel for the dashboard

Found while the owner added a Mac: the Join tab and the Add Node dialog knew only the command-line agent, `/download` only the desktop app, and the login page showed a Mac command hard-coded to hopssh.com to every visitor. Inventory and design: `raw/install-ux/`. Now one module (`frontend/src/lib/add-device.ts`) holds every command and step, and one component (`add-device.svelte`) shows them: pick the system, then the kind. Desktop app first on macOS (the only system where it is a required release artifact), command line first on Linux and Windows (desktop there is "preview"); with a token only the command line. Commands use the server's own address. Windows gets PowerShell steps that keep the .exe in `%ProgramFiles%\hopssh`, because the service is registered at the path it is run from. `frontend/tests/add-device.test.mjs` also fails when a page spells out an install command of its own again. An independent review then found, among others: the install script was piped to `sh` everywhere though it is a bash script (now `bash`, also in README, `docs/enrollment.md` and the script's own usage text); the desktop steps did not say which server to choose in the app when it is self-hosted; an iPhone was taken for a Mac. Seen in a browser against a local server on all three systems; the Windows lines run in the Windows VM (see open-questions).

Pages touched: 1 updated (open-questions.md), 2 raw files added.

## [2026-11-30] ingest | desktop first run: "Remove old install" says what it removes

- The onboarding banner for a system install the app cannot attach to had one button that ran a full uninstall (`uninstall --purge --remove-binary`) at once. It now opens a second step with the list of what goes and "Remove it all" / "Keep it". Test: `onboarding_remove_old_install_says_what_goes_and_asks_twice` (`clients/desktop/src-tauri/src/lib.rs`).
- The prompt for background mode already recommended it in plain words; nothing changed there.
- When the banner shows: only when the app runs its own bundled agent, i.e. the system install wrote no mirror files for this user (installed over SSH with nobody at the console, by another macOS user, or half-written mirror). A CLI install done with sudo at the console is attached to, with no banner.
- Read from code, not run: the uninstall tells the server nothing, so the device stays in the dashboard as offline. Not seen in the running app (needs an admin prompt).

## [2026-11-30] ingest | Windows: one line in PowerShell installs hop-agent

`irm <endpoint>/install.ps1 | iex` in an elevated PowerShell (route `GET /install.ps1`, `generateWindowsInstallScript` in `internal/api/distribution.go`). It downloads `hop-agent-windows-<arch>.exe` and `SHA256SUMS`, refuses when the line is missing or the hash differs ("Nothing was installed."), puts the file at `%ProgramFiles%\hopssh\hop-agent.exe` (an old one is renamed to `.old` first and put back if the swap fails), adds the folder to the PATH of the machine, and restarts the `hop-agent` service when that service runs this file. `install.sh` run from Git Bash now points to it. `hop-agent uninstall --remove-binary` takes the PATH entry out again.

- The script never calls `exit`: under `| iex` that closes the user's window. It throws inside `& { try … catch … finally }`.
- The PATH is read unexpanded and written back with the kind it had (`REG_EXPAND_SZ` stays, `%SystemRoot%` entries stay). The first version used `SetEnvironmentVariable('Path', …)`, which expands every entry.
- 32-bit PowerShell sees `C:\Program Files (x86)` as ProgramFiles; the script reads `ProgramW6432` first.
- Run in the Windows 11 ARM64 VM (PowerShell 5.1, elevated): fresh install; second install while a hop-agent process holds the file; wrong checksum; no checksum line; SHA256SUMS missing; 32-bit PowerShell; a service that runs another file; a service on this file (restarted); uninstall (file and PATH entry gone, kind unchanged). Downloads came from the released v0.11.33 through a local proxy, because a dev server has no release to serve.
- Tests: `TestWindowsInstallScript_*`, `TestInstallScript_PointsWindowsToPowerShell` (`internal/api/distribution_test.go`), `TestPathWithoutEntry`, `TestUninstallRemovesInstallerPathEntry` (`internal/client/uninstall_test.go`). They scan the text of the script; none runs it.

## [2026-11-30] ingest | the install scripts refuse what they could not check

`install.sh` (the one the server sends and `scripts/install.sh`, attached to every release) installed the download when `SHA256SUMS` was missing, when it had no line for the file, and when the machine had neither `sha256sum` nor `shasum`; in the last case it printed "Checksum verified.". `install-mac.sh` checked nothing and copied the app into `/Applications` as root. Now all three stop unless the download matches a published checksum.

- One shell function, `verify_checksum`, word for word the same in both `install.sh` files (a test compares them). It matches the file name exactly; the old `grep` took the line of any name that contains it.
- The DMG gets its own file: `release-desktop.yml` writes `hopssh-macos-aarch64.dmg.sha256`, the server redirects `/download/desktop/hopssh-macos-aarch64.dmg.sha256` to it.
- **`install-mac.sh` mounted the DMG and then copied from `/Volumes/hopssh`.** When a volume of that name was already mounted (an older DMG opened by hand, or a detach that failed), macOS mounts the new one at `/Volumes/hopssh 1` and the script copied the app of the old one; its exit trap also unmounted the user's volume. Tried with two scratch images. Now it mounts at a directory of its own (`-mountpoint`).
- Tests (`internal/api/install_script_run_test.go`) run the scripts for real against a fake control plane, with `sudo`, `install` and `hdiutil` replaced by files that only note the call: seven kinds of `SHA256SUMS`, a hash tool that is missing, one that fails. Before the fix: 13 failures.
- Run by hand against the real release with the same fakes: both `install.sh` verify v0.11.33.
- **Rule:** a check that is skipped when its input is missing is not a check. And test a script by running it; the first version of these tests was the first time `install.sh` ran in a test at all, and it turned up the two entries below.
## [2026-12-01] ingest | install docs: the desktop app first, `--version` works, the release script finds the latest

- README ("Add devices") and `docs/enrollment.md` ("Which install") put the desktop app first for a computer someone sits at (a Mac with Apple Silicon: `install-mac.sh`) and the command-line agent for servers, machines without a screen and Intel Macs; Windows gets `irm <endpoint>/install.ps1 | iex`. Every `hop-agent enroll` line has `sudo` (Windows: an Administrator PowerShell). The port paragraph was wrong: further networks get 4243, 4244…, not port 0.
- The dashboard's Windows command line is the one `install.ps1` line; the x64/ARM64 picker is gone (the script picks the build, and a browser may run emulated and say x64 on an ARM64 machine). The background step names what the app shows: "Enable system-wide networking?" after joining, Settings → Run in the background later (a test reads both strings from the desktop app's source).
- `scripts/install.sh` (attached to every release) never found the latest version: it looked for `"tag_name":"`, GitHub writes `"tag_name": "`. Its usage lines named `get.hopssh.com`, which does not resolve, and `| sh`; its rate-limit hint named a `GITHUB_TOKEN` it never sends.
- The script the server sends printed `--version` and downloaded the latest. It now asks for `?version=`; the server takes only `vX.Y.Z` and answers 400 to anything else, an empty value included, rather than send the latest in its place. Both scripts stop at a malformed `--version` before any download.
- Tests went red on the old code first; seven planted bugs, each caught for the right reason. Run with macOS `sh` (bash 3.2 in POSIX mode) and bash. Not run on Linux: the Ubuntu VM did not come onto the network.
- **Rule:** a step that tells people what to click has to use the words on the screen; check them against the source of that screen, not against memory.

## [2026-12-01] review | PRs 15 to 18 reviewed, fixed and merged

Each PR was read by an independent reviewer and each finding checked by a second one. Every test added in the review was checked by planting the regression it is for in the production code and reading why the test fails.

- **#15, the "Add a device" panel:** a refused clipboard on `/download` showed "Copied!"; it now shows an error (`frontend/tests/download-page.test.mjs`). The version-drift hint names `sudo` and an Administrator PowerShell.
- **#16, "Remove old install":** "Keep it" takes the focus when the question opens. The source scan `onboarding_remove_old_install_says_what_goes_and_asks_twice` now fails when the command is invoked anywhere but in `runReset`, when `finally` can skip closing the question, or when the focus is not on "Keep it"; comments no longer make it fail.
- **#17, `install.ps1`, behaviour changed in review:** the file's line in `SHA256SUMS` must match exactly once, case-sensitively, or nothing is installed; the service is restarted only when it was running (a stopped one stays stopped, and the script prints the command to start it); a failure to add the folder to the Path is a warning and the install goes on; an empty machine Path gets no leading `;`. The source scans now fail for a restart in the wrong branch, a `break` in the checksum loop, `sc start` or `net start`, `Write-Error` in the Path catch, and `Kill` or `exit`.
- **#18, checksums:** the `install-mac.sh` run test runs on Linux CI too (shims for the macOS tools). The refusal of an empty `.sha256`, and of a `SHA256SUMS` with no line for the file while the hash tool fails, are pinned; the second used to pass with its check deleted. The 400 of `/download/desktop/` lists every asset.
- Merged as a stack (16 into 17 into 18); the wiki conflicts kept both sides. On 16 and 17 GitHub cancelled the macOS race job for lack of runners; on 18, whose tree holds all three, every job passed, macOS included. `go test ./internal/api` and the frontend tests pass on the result. Open items: open-questions, 2026-12-01.

Pages touched: 1 updated (open-questions.md).

## [2026-12-02] release | v0.11.34 (install plan, PRs 15 to 19) released and deployed

- Before the tag: `TestE2E_Upgrade` against v0.11.33, the version in production (PASS, 141 s). `make release` from a fresh worktree of `main` at b20009b ran the whole preflight (patches, vet ×3, sqlc, swagger, `go test ./...`, the race tests), all green. CI's Linux job had run the full suite, the kernel-TUN test as root included, on the same tree.
- The release was half published for about 43 minutes: GitHub cancelled the darwin/arm64 build for lack of a Mac runner, the job that uploads the agent and server binaries was skipped, and the desktop builds had already made v0.11.34 the latest release. Agent downloads from hopssh.com answered 404 until v0.11.33 was made the latest again. After a rerun the release has every file of v0.11.33 plus `hopssh-macos-aarch64.dmg.sha256`; `SHA256SUMS` and the `.sha256` match GitHub's digests. Details and fixes: open-questions, 2026-12-02.
- Deployed (Nomad job `hopssh: deploy v0.11.34`) 23:03Z; production reported v0.11.34 twenty seconds after the push. Checked on production: the Mac checksum file, `?version=` (a good one redirects to that release; a malformed or empty one gives 400), `install.ps1`, `install-mac.sh` checks the DMG. The Mac mini's heartbeat got one 404 while the container restarted and recovered 15 s later.

Pages touched: 1 updated (open-questions.md).

## [2026-12-02] fix | downloads go to the newest release that has the file

- **What v0.11.34 showed:** every download and `/version` followed GitHub's *latest* release, and a release is latest from its first upload on. The desktop build published v0.11.34 43 minutes before its binaries were up, and every agent download on hopssh.com answered 404 meanwhile (open-questions, 2026-12-02).
- **Server** (`internal/api/distribution.go`): the last ten releases are listed with their files (published only, newest by number, files in state `uploaded`; the list kept 60 s and revalidated with its ETag; a refused refresh keeps the last list). A binary goes to the newest release that has it and `SHA256SUMS`, the DMG with its `.sha256`, anything else with itself; `?version=` as before; none has it: 404 naming the file. `/version`: `version` is the newest with `SHA256SUMS`, `desktop` the newest with the Mac app, `current` the server's own. Phase CC's `max(current, latest)` is gone; the dashboard shows only `current`.
- **CI:** no upload sets a release latest (`make_latest: false`); `release.yml` uploads `SHA256SUMS` and `install.sh` after the binaries; both workflows end with `scripts/release-mark-latest.sh`, which makes the release latest when `SHA256SUMS`, `install.sh` and every file `SHA256SUMS` names are up and no newer release is latest. GitHub's latest is what the installs without a control plane use.
- **Agent** (`internal/selfupdate`): `hop-agent update` downloads the version it was offered or asked for (`?version=`; before, `--version` was ignored when there was an endpoint), and installs only a newer version than its own when both are versions. **Desktop app:** on a Mac the update check reads `desktop`, the release its Install gets.
- Tests: `TestDownloads_*`, `TestReleaseList_*`, `TestVersion_NamesTheMacAppSeparately`, `TestReleaseMarkLatest*` (the script against a fake `gh`, the `--jq` filters through the real jq), `TestReleaseWorkflows_*` (the workflows' steps), `TestIsUpdate`, `TestDownloadURLs_NameTheRelease`, and `remote_version_on_a_mac_is_the_app` in the desktop app. 20 planted bugs, each caught by the test meant for it, for the reason it states. Not run: the workflows themselves, until the next release.
- **Review (a workflow of finders, each finding checked by another agent; five checks did not run and were done by hand):** one real bug, fixed: `release-mark-latest.sh` took any failure to read GitHub's latest (a 502, a rate limit) for "no release is latest", so a rerun of an old release could move latest back; now only gh's `release not found` means none, anything else stops the run (test: the `HTTP 502` case in `TestReleaseMarkLatest_Failures`). The real `githubReleasesURL` was never used by a test; `TestReleaseList_AsksGitHubForSeveralReleases` sends it to the fake GitHub (4 planted bugs in the URL caught). `hop-agent` read `v0.11.09` as no version, while the server reads it as 9. The rest is left open (open-questions).
- **Rule:** "the latest release" is not a file. Resolve each download to a release that has it; let anything called latest move only when a release is complete.

Pages touched: 1 updated (open-questions.md).

## [2026-12-02] fix | the desktop update check is per platform

- `/version` `desktop` is now an object: per platform of the app (`macos-aarch64`, `windows-x86_64`, `windows-aarch64`, `linux-x86_64`, `linux-aarch64`, the `<os>-<arch>` of Rust's `std::env::consts`, as the stable installer names carry it), the newest release with every installer `/download` offers for it (`desktopPlatforms` in `distribution.go`). The app reads its own key; a platform no release has gets no offer. Before, only the Mac app read `desktop` (then a string, never released), and a Windows or Linux app offered an update whose installer had not been built.
- One missing installer (say the `.rpm`) holds its platform back: the app cannot tell which file its user picked.
- **Tests:** `TestVersion_NamesEachDesktopPlatformSeparately` (six cases), `TestVersion_EveryDesktopFileHasItsPlatform` (every uploaded file has one platform and is served), `remote_version_is_the_release_with_this_platforms_app`, `desktop_platform_names_this_build` (the app's key is one the server names). Planted: the server checking only a platform's first file (caught), the app falling back to `version` (caught).
- **Review, same day (two findings fixed):** `TestVersion_EveryDesktopFileHasItsPlatform` compared `desktopPlatforms` with a hand-written copy of the uploads, so a renamed or new upload in `release-desktop.yml` left it green. It now reads the upload steps of the workflow, per matrix entry, without the copies that have the version in the name and without bundles an entry does not build (`workflowDesktopFiles`); `desktopFiles()` must equal that list. Planted in the workflow: an AppImage built on Linux aarch64, setup.exe renamed; both caught. And before any list from GitHub `desktop` named this server's own version for every platform, so an app could be offered a release whose installer was never built; it now names no platform until a list comes (`TestReleaseList_WithoutAListUsesTheOwnVersion`; `version` and downloads still use the server's own version).

## [2026-12-02] fix | a node is written only when a device joins

- Add Node and a new bundle link wrote a node at once, with an address, and nothing removed it when no device came (open questions, 2026-12-02: node `44fef7eb` "pending" for days; deleted by hand the same day).
- Tokens and bundle links live in `enrollment_tokens` (migration 014). The node, its address and its cert are written in `NodeStore.CreateEnrolled`, in the transaction that uses the token, the bundle link or the device code; the token's id becomes the node's. A refused join (the CA check's 409, a full network) writes nothing and leaves the token usable. The migration carries over tokens still usable and deletes the rows no device ever got a cert for, with their held addresses.
- At most 20 unused tokens per network (`db.MaxOpenTokens`); Add Node, bundles and joins are limited to 30 a minute per account (`RateLimiter.LimitByUser`), from any address.
- `GET`/`DELETE /api/networks/{id}/enrollment-tokens`: the owner and admins see and revoke every unused token, a member their own; a revoke is audited. The dashboard's Join tab lists them with Revoke; Add Node shows no address; a node with a cert that never reported reads "not connected yet" and is never removed by hopssh.
- **Tests, red first:** `TestE2E_AddNodeMakesNoNode`, `TestE2E_RefusedJoinKeepsTheToken`, `TestE2E_BundleMakesNoNodeUntilFetched`, `TestE2E_EnrollmentTokens`, `TestE2E_TokenLimits` (real server), the store and migration tests in `internal/db`, and `frontend/tests/enrollment.test.mjs`. Fifteen planted bugs (twelve in the API, three in the dashboard's helper), each caught for the right reason. The first run of the plants had five that did not compile or did not match; a plant that does not build proves nothing, so they were rewritten and run again.
- **Rule:** a row that stands for something must be written when that thing exists. A row written in advance, for something that may never come, needs a sweep, an expiry and a label, and each of those can be wrong.
- **Review, same day (an independent pass; five findings fixed, six refuted):** migration 014 failed with a foreign-key error, and the server would not start, on a database that still held nodes or bundles of a deleted network (servers before v0.11.27 ran without foreign keys); such tokens are now dropped (`TestMigration014_RowsOfADeletedNetwork`). A downloaded bundle published no `node.enrolled`, so an open dashboard showed its node only at the first heartbeat (`TestE2E_BundleMakesNoNodeUntilFetched` now reads the live socket and the history; removing either wiring line in `cmd/server` is caught). On the page, an expired token stayed listed with Revoke, the 10 s poll and a late answer outlived a closed Add Node dialog, and a failed refresh emptied the list (`enrollment.test.mjs`). Each test failed first. One member filling the 20 slots is by design (open questions).
- **In the browser** (the branch's server and the dev dashboard): Add Node shows no address, the token is listed with Revoke and goes, a join appears live, the node reads "not connected yet", and the audit log has the token's creation, revoke and use. Through the vite proxy the live socket needs `--allowed-origins http://localhost:5173`: the server refuses another origin, as it should.

Pages touched: 1 updated (open-questions.md).

## [2026-12-02] test | the fixes of the past days, each guarded; CI runs every system we ship for

- **Audit** (a workflow, one agent at a time): 117 fixes of the past two weeks listed; for each one the bug was planted back and the tests run. 57 were caught, 12 got through, the rest could not be planted on a Mac (43 recorded with the reason, 17 needing another system). Patch 36 was checked by hand: without it its test fails 3 of 3, with it it passes.
- **The twelve, each with a test now** (commit "test: catch the twelve fixes…"), each test seen to fail on its plant for the reason it states: the path loop's recovered panic; `logging.level` in `nebulacfg.Logger`; at most 16 unexpired certs per node; `make patch-vendor` stopping at a patch whose apply fails after a clean dry run (the real Makefile, with a shim for `patch`); the firewall report in the warm-up heartbeat; uninstall's PATH entry on Windows; the network's own firewall preset through the real server (the first plant did not compile and proved nothing; planted again); the pin of gorilla/websocket (GO-2026-6278); three dashboard behaviours (the device page with several networks, Delete on a custom DNS record for admins only, the Windows hint in the version drift).
- **`npm test` ran five hand-listed files**; three test files written later never ran. `tests/run.mjs` runs every `*.test.mjs`.
- **Two Windows gaps found while writing the Windows job**, both red first: `isResourceBusy` knew only the Linux and macOS texts, so on Windows a network that did not shut down and still held its port never ended the process (Windows words WSAEADDRINUSE in the system's language; the code 10048 counts now). And nothing kept the split-DNS setup, which starts PowerShell, off the startup path (`TestSplitDNSSetupRunsBesideStartup`, from the source, as the tests run in userspace mode).
- **CI** (`ci.yml`, new `netlab.yml`): svelte-check for the dashboard and the desktop app (six errors fixed first, one a real bug: the desktop app's retry read a name that could be null by then); the desktop app's Rust tests on macOS; `go test ./...` on Windows; `internal/client`, `internal/api` and `cmd/agent` as root; the network lab for changes that can move a path, on main and weekly. `TestCIRunsEveryKindOfTest` (`internal/cigate`) fails when any of these jobs, the race jobs, the dashboard's tests or vet for Windows is dropped (nine plants, each caught for its own reason).
- **Known vulnerabilities** (`make vulncheck`, govulncheck v1.10.0 over the code we call): CI's build job runs it last, also after a failed test, and `make preflight` runs it, so the server release does too. With go1.26.0 it reports 38 vulnerabilities in the standard library and fails; with go1.26.11 and with go1.27.4 it finds none (CI takes the newest 1.26). A new advisory turns CI red with no change of ours: update the dependency, or Go.
- **The desktop release ran no test.** Its `preflight` job only looks for the signing secrets, and each installer carries a hop-agent built from the tag, so a tag whose tests failed still built installers, and `/version` offered them. `release-desktop.yml` now has the server release's `test` job (`make preflight` plus the kernel-TUN test), and every build job needs it (`TestDesktopReleaseRunsTheFullGate`, red first).
- **The first CI run failed `TestGorillaWebsocketMasksWithCryptoRand`**, one of the twelve: it read the test binary's build info, and Go 1.26, which CI and the releases build with, records no dependencies there (go1.26.11: 0; go1.27.4, this laptop's: 55). It had passed, and caught its plant, only under 1.27. It reads go.mod now (five plants, each caught). The shipped binaries were never affected: hop-server built with 1.26 carries the pinned commit.
- **Rule:** a fix is guarded when its bug, planted back, makes a test fail for the reason the test states. A test written beside a fix proves nothing until that is seen.
- **Rule:** run a new test under the Go that CI and the releases use (`GOTOOLCHAIN=go1.26.<n>`), not only the laptop's: `go 1.26.0` in go.mod lets a newer local Go build everything.
- **Review of this work, same day: eight gaps, all fixed.**
  - **The gate tests searched the workflows as text.** A gate step commented out, skipped with `if: false` or let through with `continue-on-error` passed them, and `needs: [attest]` passed for `test`. They parse the files now: a gate step must run whenever its job runs and stop it when it fails; a release build must name each test job in `needs`, with no `always()` or `failure()` in its `if:`; netlab's trigger paths must be the same for pushes and pull requests.
  - **`make vulncheck` checked Linux only**, as govulncheck sees the files of one GOOS (Windows has the service and wintun, macOS its own cert verifier). It runs for darwin, linux and windows now; all three are clean.
  - **Nothing audited the desktop app's Rust crates.** `make desktop-audit` (cargo-audit) runs in CI's desktop job and in the desktop release.
  - **Neither release ran the app's or the dashboard's own tests.** The desktop release has a `desktop-test` job (type check, Rust tests, audit) that every build needs; the server release runs the dashboard's `npm test` and `npm run check`.
  - `internal/cigate/makefile_test.go` runs `make` against a stand-in `go`: vet and vulncheck must run once per system, and each gate of `make preflight` must fail when its tool fails.
  - 31 mutations of the workflows and the Makefile were planted; each failed the tests for the reason they state, and the unmodified copy passed.
- **Cargo.lock is not committed**, so CI and a release take the newest versions the manifest allows, today cookie 0.18.3 and url 2.5.9, which have no advisory. A lock left on a laptop from before has cookie 0.18.2 (RUSTSEC-2026-0594) and url 2.5.8 (RUSTSEC-2026-0592); `make desktop-audit` fails on it until `cargo update`. For that reason it is not part of `make preflight`.
- **Under CI's Go, `make vulncheck` wants that Go first on PATH.** `GOTOOLCHAIN` alone does not do: govulncheck is then built with 1.26 while `go list` runs 1.27, and it refuses.
- **Rule:** a test of a configuration reads it the way the tool reads it, by parsing it, and does not search its text. A comment, `if: false` or `continue-on-error` leaves the text in place and drops the gate.

Pages touched: 1 updated (open-questions.md).

## [2026-12-02] test | the whole Go suite on a Mac in CI; install.ps1 run, not only read

- **CI's new `macos` job** runs `make setup` and `make test` on macos-latest with CI's Go. Until now the Mac ran only the race tests of the patched packages and the desktop app; the rest ran on macOS only in `make preflight` on a laptop, with the laptop's Go. First run green: queued 4 s, 15 min in all, the test step 14.5 min, `cmd/agent` the slowest package at 812 s (`make test` allows 30 min). `TestCIRunsEveryKindOfTest` requires it; seven plants (job renamed, moved to ubuntu, `continue-on-error`, `if: false`, the test step commented out, `make test-race` instead, the step behind an `if:`) each fail it for the reason it states.
- **`TestWindowsInstallScript_Runs`** (`internal/api/install_ps1_run_windows_test.go`) runs the generated `install.ps1` the way the dashboard tells users to, `irm … | iex` under Windows PowerShell, against an httptest control plane that serves a stand-in hop-agent.exe (a Go program that runs until its standard input closes, so a case can run it from the install path and hold the file, and it ends with the test even when the test is killed) and a SHA256SUMS. Program Files (`ProgramW6432`), the machine's environment key (sent to a key under HKCU; any other registry key fails the run), the service (`Get-CimInstance`) and its restart, start and stop are functions that shadow the cmdlets: a function wins over a cmdlet, and the script runs in the wrapper's scope. A run changes neither the machine's PATH nor a service.
  - It covers ARM64 and x64, an unsupported processor, every refused checksum (wrong, no line, the name in other letter case, two lines, no list, no build), a line in binary mode, the service running, stopped or of another file, a restart that fails, a PATH write that fails, no Path and an empty one, an update while the old build runs from the install path, and a swap that fails and is rolled back. In every case the window stays open, and nothing is installed when the script says so.
  - **Twenty-one behaviours planted back** on the Windows VM; each failed the test for its own reason, and the unmodified script passed. **Nine pass every text test**: the processor taken from the process instead of the machine, temporary files left, a made-up checksum list, an `.old` in use not noticed, a free `.old` from an earlier update not removed (the script then calls it in use and refuses every update), a service of another file restarted, the running .exe overwritten instead of renamed (Windows refuses: the test sees "hop-agent.exe is not the new build"), the folder added to the PATH twice, the PATH's REG_EXPAND_SZ kind lost.
  - It runs in CI's `windows` job, elevated there; under CI a missing PowerShell, Go or elevation fails it instead of skipping. On other systems the file is not built.
- **Review of the test, same day: six fixes.** The script's one write to the machine (clearing `HOPSSH_INSTALL_REFRESH`, through .NET) had no guard: the test now does not run where that variable exists, and fails if the machine's own Path differs after it. The stand-in slept for an hour, so a killed test left it running; it now ends when its standard input closes. The `Move-Item` stand-in took `-LiteralPath` where the script passes `-Path`. The x64 and binary-mode cases now also check that the install finished with no error. The server's address was written without the lock its handler reads it under. And no case had a free `.old` left by an earlier update: it has one now, and the plant that keeps such a file is caught only by it. Not covered: the elevation check (a .NET call no function can stand in for; the text test reads it).
- **Mac runners were short the same afternoon.** Two pushes a minute apart asked for six Mac jobs at once; four were "not acquired by Runner of type hosted even after multiple attempts" and cancelled after about 15 min, with GitHub's notice of capacity constraints on macOS arm64. A lone rerun of the desktop job waited 15 min and was cancelled the same way. The first run's three Mac jobs had runners in 4 s. The new job makes each run ask for three Mac jobs instead of two. On Windows the test shows in the time of `internal/api`: 6.5 s before it, 16.0 s with it.
- **Rule:** a test that runs a shell script stands in for the machine at the script's own calls (the cmdlets it uses, the environment variable it reads for Program Files) and lets everything else run as served. A copy of the script edited for the test proves nothing about the one users get.

Pages touched: 1 updated (open-questions.md).

## [2026-12-02] ci | CI in parts; the Mac jobs on main; a release checks CI instead of testing again

- **Measured** (40 CI runs of the day, job times from the API): the `build` job took 18.4 min (median), 13.6 of them in `make test`; `macos` 15.7, the Mac race job 13.6, Windows 11.6, the root jobs about 10.5, the Linux race job 10.7. Each release ran `make preflight` before building anything: 26.8 min in `release.yml`, and the desktop release had a second copy. The lab took 20 min (`TestIdle` 348 s, `TestOneWayDirect` 305 s).
- **Why the tests are slow on one machine:** `e2etest.takeTurn` is a lock for the whole machine (the lighthouse ports are fixed), so the end-to-end tests of `cmd/agent` (610 s alone) and `internal/api` (160 s alone) run one after the other, and `internal/client` (553 s) runs its tests one at a time. A laptop ran the three packages in 12 min 52 s at 28 % of one core: waiting, not work. `TestE2E_APIDocs`'s 280 s was its wait for the lock.
- **Mac runners:** 14 of the day's 42 Mac jobs never got one (cancelled after about 15 min, GitHub's notice of capacity constraints on macOS arm64); the others waited up to 24 min.
- **Changes** (branch `ci/faster`):
  - A newer commit on a pull request cancels the older run (`concurrency`, in `ci.yml`, `macos.yml` and `netlab.yml`). Runs on main get a group each and are never cancelled.
  - The Go tests, the Linux race tests, Windows and the root run go in three parts on three runners: the tests named in `TEST_PART1`, those in `TEST_PART2` (and not the first), and the rest (`make test PART=n`, `make test-flags`). A test in neither list is in part 3, so a new test is never left out. The lists hold the long end-to-end tests; by the laptop's numbers a part waits about 4 to 4.5 min for the server and spends about 3 in `internal/client`. `build` became `checks` (vet, patches, sqlc, swagger, frontend, the kernel-TUN test, vulncheck); `cross-compile` became `build-linux`, one job for both architectures.
  - The Mac jobs (race, `make test`, the desktop app) moved to `macos.yml`: on every commit of main, weekly, by hand, and for a pull request that changes what only a Mac builds or runs (`*_darwin*.go`, `clipboard.go`, the darwin and read-loop patches, `go.mod`, the desktop app, `distribution.go`, which the app's Rust tests read).
  - The lab runs in three parts as well (`make netlab PART=n`, `NETLAB_PART1`/`2`).
  - A release checks that CI and `macos.yml` passed on its commit of main (`scripts/ci-passed.sh`: the newest run of each that is not a pull request's must be completed and green) and runs vulncheck, instead of running the tests a second time; `make release` checks it before it tags. The desktop release audits the Rust crates in its own job.
- **Tests:** `internal/cigate/parts_test.go`. The three parts together are the whole suite, with exactly the flags each part gets; a part that does not exist stops make; every name in a list is a test, and none is in both lists; every file only a Mac builds (found with `go/build`'s `MatchFile` for darwin and linux) is in `macos.yml`'s paths; `make release` checks CI first; `ci-passed.sh` against a stand-in `gh` (10 cases: failed, cancelled, still running, no run, no workflow, only a pull request's run, the newest failed, failed then green on a rerun, a newer pull-request run). `TestCIRunsEveryKindOfTest` requires all three parts of each split job. **26 plants**, each failing the tests for the reason they state (the first run let one through, the root job dropping its part's flags; its check is exact now). actionlint finds nothing in the five workflows.
- **First run on GitHub (PR 24):** CI 7 min 12 s from the first job to the last, against 18 before. Test parts 5.3 to 6.2 min, race 4.3, Windows 4.4 to 5.5, root 5.1 to 5.8; the lab's parts 6.9 to 7.8 min (20 before). The longest job was `checks` at 7.2 min, 71 s of it the two Linux builds, so they went back to a job of their own (`build-linux`).
- **Review, same day (a reviewer and a skeptic per finding): one gap, fixed.** `macos.yml`'s paths had only what builds on a Mac alone. What builds everywhere but is tested only on a Mac was missing: `internal/client/local_api.go` (a test of the desktop app reads it; `detectParallelInstall` is tested on darwin only), `internal/client/uninstall.go` (its darwin targets) and the darwin branch of `scripts/install.sh`. A change to them was green on the pull request and would have been red on main. They are in the paths now, with the test files. `TestMacJobsRunForWhatOnlyAMacTests` finds the files the app's tests read outside the app (paths built from `CARGO_MANIFEST_DIR`) and every Go test file that asks `runtime.GOOS` for darwin; each must be listed with what it tests there, and all of it must be in the paths. Also: `ci-passed.sh` now says which workflow's reply it could not read, instead of stopping at jq's error (it already refused). Seven more plants, each caught for its reason.
- **Rule:** a suite split across machines needs a test that the parts add up to the whole: a part list is easy to edit and a test left out of every part runs nowhere, silently. Split by name lists with a remainder part (`-run`/`-skip`), never by listing every test.

Pages touched: 3 updated (open-questions.md, concepts/netlab.md, concepts/e2e-tests.md).

## [2026-12-03] ci | make release runs no test of its own

- **Decided by the owner:** `make release` no longer runs `make preflight`. It checks that CI and `macos.yml` passed on the commit of main (`make ci-passed`), refuses a dirty tree, and tags. CI on main runs everything preflight does (patches, vet on three systems, sqlc, swagger, vulncheck, the tests and the race tests), on Linux, Windows and a Mac, with the Go the releases are built with; on the laptop preflight took about 30 minutes, with the laptop's Go (1.27 here, 1.26 in CI). `make preflight` stays, for a run on a laptop before pushing.
- **The gate on the real API** (merge of PR 24, 7d4d61c): `scripts/ci-passed.sh` refused while `macos.yml` still ran, and passed once it finished.
- **Test:** `TestReleaseNeedsCI` now requires `ci-passed` as the only prerequisite of `release`; red against the old Makefile ("depends on [ci-passed preflight]").

Pages touched: 1 updated (open-questions.md).

## [2026-12-03] release | review before v0.11.35: install-mac.sh kept from taking the agent back

- **The review** of everything merged since v0.11.34 (workflow `wf_5318a175-914`, not kept: enrollment, distribution, dashboard and desktop UI, the release gate; each finding re-read by a second agent told to refute it) found one blocker. Downloads go to the newest release that has the file since 2026-12-02, so while a release's macOS build is still uploading, or after it failed, `/download/desktop/hopssh-macos-aarch64.dmg` is the release before. With "Run in the background" on, `install-mac.sh` copies the app's hop-agent over `/usr/local/bin/hop-agent` and restarts the service; a service `sudo hop-agent update` had moved to the new release went back one. Before 2026-12-02 the same run failed at the download (404), before anything changed.
- **Fix:** the script asks both binaries for their version and keeps the service when the app's is the older release tag; anything that is not a tag (a dev build) is replaced as before. Downloads keep their fallback: the browser link and a first install still work while a release is half up.
- **Test:** `TestMacInstallScript_NeverTakesTheServiceBack` runs the script for real under bash with its fixed paths (`/Applications/hopssh.app`, the LaunchDaemon's plist, `/usr/local/bin/hop-agent`, `/usr/bin/ditto`) pointed into its own directory; it refuses to run if one is left, and its `sudo` fails for any path outside. Red against the old script for the three cases where the app is older (replaced and restarted), green after. Plants: comparing as text fails "older by number" both ways; swapped arguments fail five cases. Passes under macOS's bash 3.2, which `curl … | bash` runs there.
- **Also checked:** the upgrade test from v0.11.34 to 7a72102 passed (137 s); GitHub's list of releases carries all 35 assets of v0.11.34. The rest of the findings, none blocking: open-questions, 2026-12-03.
- **The review of that fix** (workflow `wf_656ca6f4-0b3`, not kept) found nothing that blocked it, and one older bug in the same script, fixed with it: `sudo -v` was followed by the loop that keeps sudo's credentials fresh, then by `mktemp`, then by the trap that ends the loop; a failed `mktemp` ended the script and left the loop running, outside it, for good. The files are now made before the loop starts. `TestMacInstallScript_LeavesNoSudoLoopBehind` runs the script in its own process group with a `mktemp` that fails: red before (1 call to `sudo -n`, then 5 a second later), green after. Also: the first test refuses a temporary directory whose path the shell would split, its `sudo` stand-in no longer runs `launchctl`, and an app whose agent is not a release replaces the service, as before (pinned). The same review found the desktop app's "Run in the background" can copy an older agent over a newer service (pre-existing; open-questions).

Pages touched: 1 updated (open-questions.md).

## [2026-12-03] release | v0.11.35 (PRs 20 to 26) released

- **Before the tag:** the review of everything since v0.11.34 and its one fix (PR 26, the entries above); `TestE2E_Upgrade` from v0.11.34 to 7a72102 (PASS, 137 s; PR 26 changed only the Mac install script after it). `make release` at 043795a ran no test of its own: `scripts/ci-passed.sh` found `ci.yml` and `macos.yml` passed on that commit, after one rerun of the Mac race job (two timing tests, open-questions 2026-12-03).
- **First real run** of both workflows' `gate` jobs and of the desktop release's `desktop-audit`: all green. Release 47069881799 (Go files, image) and 47069881732 (apps) completed with every job, and "Make it the latest release" made v0.11.35 GitHub's latest once all was up. No Mac job was cancelled this time.
- **Checked:** 35 assets, the same names as v0.11.34, all `uploaded`; the 12 binaries match `SHA256SUMS` and GitHub's digests, the DMG its `.sha256`. `ghcr.io/trustos/hopssh:v0.11.35` and `:latest` hold amd64 and arm64. Production (still v0.11.34) names v0.11.35 in `/version` and redirects downloads to it.
- Not deployed yet.

Pages touched: 1 updated (open-questions.md).

## [2026-12-03] fix | desktop "Run in the background" no longer takes the service back a release

- **The bug** (pre-existing; found by the review of PR 26): `build_convert_script` copied the app's bundled hop-agent over `/usr/local/bin/hop-agent` with no comparison. Turning the toggle off removes that binary, so the usual off-then-on was safe; but an app that had lost its link to a running service (no status, so the toggle showed Off), turned on again, copied its agent over one `hop-agent update` had moved ahead. While a release's macOS build is uploading, or after it failed, the DMG is the release before.
- **The fix** (`clients/desktop/src-tauri/src/lib.rs`): `convert_script` asks both binaries `hop-agent version` before the admin prompt, each with 5 s at most (it runs on the main thread), and leaves out the `cp` when both are releases and the app's is the older one. Same rule as `install-mac.sh`: `vX.Y.Z` compared by number; a dev build, an agent that can't be run or doesn't answer, and no service binary are not compared, and the app's agent goes in. The service's own agent then runs `install --migrate-from`. Still one `do shell script`, so one prompt.
- **Tests:** `convert_never_takes_the_service_agent_back` runs the script builder against stand-in agents (shell scripts that print `hop-agent vX.Y.Z (abc1234)`, as the real one does) in nine cases; red before the fix ("app older": copied). `agent_version_gives_up_on_an_agent_that_hangs`. Planted: a text comparison fails "older/newer by number"; swapped arguments fail the five ordered cases; keeping what can't be compared fails the dev-build and no-binary cases; no time limit makes the hang test take 30 s.
- **The review of the fix** (one reader, given the code, not the conclusion) found nothing blocking; applied: the script is now built before the bundled agent is stopped, so a slow answer never leaves the app without an agent for longer; rows for versions that are not exact tags (`v0.11.36-2-g`, `v0.11.36.1`, `v0.11.35-dirty`, `v0.11`), which a parser that also split on `-` and allowed a fourth number passed before (planted: three rows fail); the tripwire the doc comment named but that never existed, `convert_command_stops_bundled_first_then_admin_prompt` (script built, then the child stopped, then the prompt; the service's agent is `/usr/local/bin/hop-agent`; planted, each order and the path fail at their own assert); and a counter in the tests' temporary directories (on macOS the clock's nanoseconds come in whole microseconds, so two parallel tests could get one directory). It also found an older bug, recorded: a cancelled admin prompt leaves the app without its agent (open-questions).

Pages touched: 1 updated (open-questions.md).

## [2026-12-03] fix | desktop: a cancelled admin prompt no longer leaves the app without its agent

- **The bug** (pre-existing; found by the review of the fix above): "Run in the background" stops the app's bundled hop-agent before the admin prompt. When the prompt was cancelled, or the install failed, `convert_to_system_service` returned the error and nothing started the agent again (`spawn_and_watch` ran only at launch and after turning the toggle off): the device stayed off the network until the app was quit and opened again.
- **The fix:** on an error from `run_osascript` the app clears the old endpoint, runs `spawn_and_watch` (which attaches to a service instead, if one is installed after all), and returns the error. After a successful install the service holds the ports, so the later "didn't come up within 5 s" error starts nothing.
- **Test:** `convert_starts_the_bundled_agent_again_when_the_prompt_fails`, a tripwire on the source (the command needs a Tauri app handle): no early return between the stop and the wait for the service; on an error from the prompt, start, then return; no start after a successful install. Red before (`run_osascript(&script)?;`). Planted, each failing at its own assert: back to `?`; no start; the error returned before the start; a start after a successful install.

Pages touched: 1 updated (open-questions.md).

## [2026-12-08] deploy | v0.11.35 on hopssh.com

- On the user's word. The Nomad job's image tag moved to `v0.11.35` (oci_nomad_cluster 222f9fe); the deploy run (48006504947) succeeded.
- **Checked:** `/version` names v0.11.35 for the server and for every desktop platform; `/healthz` answers 200.
- Agents still update only by `sudo hop-agent update` on each machine.

Pages touched: none.

## [2026-12-08] feat | status: Connected means "reaches the lighthouse"; every device in one list; the lighthouse out of the lists

Decision: [[decisions/desktop-status-and-device-list]].

- **Agent** (`internal/client/reach.go`): one loop per network, every 2 s. The lighthouse is reached when something came from it within 30 s (patch 34's counters; a new tunnel to it counts); after 10 s of quiet it is asked with Nebula's test packet. Online devices with no tunnel are tried again (15 s, doubling to 5 min). Each change is logged once, in the app's words. `/local/status`: `connected` = certificate valid, watcher alive, lighthouse reached (the heartbeat term is gone), plus `lighthouse: {state, since, lastHeard}`; the peer counts leave the lighthouse out. `/local/peers`: `devices` with `state` (connected, connecting, unreachable, offline), `reason`, `tries`, `lastConnectedAt`. The loop is watched by the watcher watchdog.
- **Server:** the heartbeat carries `lighthouse: {state, since}`; migration 015 keeps it with the peer counts (a beat with peers and no word clears it: an older agent). A device is "degraded" (amber) only on its own fresh report (2 min) that it can't reach the lighthouse; the old rule (no peers) is gone. The network answer has `lighthouse: {state, error}`: failed (with why), starting, idle, running, no-devices, no-link (every online device says it can't reach it). The lighthouse row's status follows it.
- **Dashboard:** the dot's word and hover (since when, what it means), the header's lighthouse line, no P2P/Mixed badge, a Physical IP column (sortable), the topology coloured by status, edges to the lighthouse only from devices that reach it.
- **Desktop window:** one line per network, the device list from `devices` (three dots, the reason on hover, a sort menu), no tiles, no counts, no footer; the tray icon and tooltip from the same words; Connect/Disconnect follows whether the network runs (a network without its lighthouse can still be disconnected).
- **Tests:** `reach_test.go` (9), `TestE2E_ReachTheLighthouse` (real Nebula: reached, stays reached idle, lost when the lighthouse goes), `TestE2E_LighthouseReport` (the real server, every state of the header and the dot), `TestRecordHeartbeat_LighthouseComesWithThePeers`, `TestLighthouseState`; `frontend/tests/node-status.test.mjs`, `desktop-status.test.mjs`. 30 bugs planted in the Go code, each caught by a failing test for its own reason: two missed at first (a new tunnel with nothing received yet; a tunnel to a device the server calls offline) and four only broke the build; tests and plants fixed, re-run, read.

Pages touched: 3 updated (decisions/desktop-status-and-device-list.md, open-questions.md, log.md).

## [2026-12-08] fix | the device-list review; the desktop shell merged (PR 28)

Decision: [[decisions/desktop-status-and-device-list]].

- **Review of `feat/device-lists`** (two axes, each finding checked by a second reader): 13 confirmed, all fixed, each with a test that failed first.
  - *Wire:* the lighthouse word is `{state, for}`, seconds in the state by the device's wall clock; the server dates it (now − `for`, at most 30 days). A time on the device's clock had put a wrong clock into the dashboard's "since". A `lighthouse` of the wrong type is no report; the heartbeat is stored (it was a 400). The peer list is sent even when empty, so a device whose only tunnel is the lighthouse no longer keeps its old list on the server.
  - *Server:* proxy activity and renewal no longer erase a heartbeat waiting for the flush (`RecordLiveness`); `GET /api/networks/{id}` answers 500 when it can't list the nodes (the header said "no devices online"); the heartbeat answer gives each device's physical IP.
  - *Agent:* `/local/peers` converts the server's times to this device's clock with the offset from the answer's Date header, and passes the physical IP on.
  - *Dashboard:* "Hide offline" and "Clean up" counted different things with one number (now `offlineCount` by the page's dot, `prunableCount` by the server's status); hidden devices lost their DNS names; a stale "Can't reach lighthouse" stayed amber in an open tab (now green after 2 min, as on the server).
  - *Desktop:* "Reconnecting…" while the lighthouse is reached but the connection is not up (it said "Click Connect" beside a Disconnect button); a network with an error no longer counts as connected in the tray; a network switched off says so before any error from its peers.
  - *Switched off:* a network the user disconnected kept counting as one that should be connected once it carried an old error: its certificate runs out a day later (nothing renews it while off), and the last boot error survived Disconnect. The tray icon then showed "partly connected" beside it. The agent's status now says `switchedOff` (from Disconnect until Connect) and Disconnect drops the boot error; the window says "Not connected" for it, shows no error box, and the tray leaves it out (`shouldRun`). Found by the review of the tray change below.
  - `TestE2E_Lifecycle/control_plane_crash` read Connected right after a restart, before the reach loop's first result; it now waits for it, and checks that without the control plane the agent says "unreachable" and keeps its network.
  - *CI's first run* found two more races in the tests, not in the code: `TestE2E_Lifecycle` read Connected once right after the second agent joined (it now waits up to 30 s for both to reach the lighthouse), and `TestE2E_LighthouseReport` compared two device lists read a moment apart, with a heartbeat flush between them (it now compares only when the first list did not change in between). Shown with a 6 s pause planted between the reads: the old check failed, the new one passed.
- **PR 28 merged** (`feat/desktop-shell`, d9fb191): the Dock icon only while the window is open ("Keep hopssh in the Dock", off); on Windows and Linux closing hides to the tray, and a left click on the Windows tray opens the window; one instance on Windows and Linux; updates checked against the enrolled control plane; "Keep connected in the background" everywhere (app, dashboard, docs). CI runs the desktop job on Ubuntu and Windows; its first runs failed on a working directory and a dashboard test of the old name, both fixed before the merge.
- **Checked:** before the merge, API E2E 43/43, client E2E 25/25, race ×15 and ×20 on the new heartbeat tests; on the merged tree (main brought no Go change but a CI-workflow test), Go vet and unit tests, the dashboard's 13 test files, svelte-check (both apps), cargo 88 passed.

Pages touched: 3 updated (decisions/desktop-status-and-device-list.md, open-questions.md, log.md).

## [2026-12-08] feat | status lines in the tray menu; a notification when a network is down for a minute, and back

Decision: [[decisions/desktop-status-and-device-list]] (section "Tray menu and notifications").

- **Tray menu:** one disabled line per network at the top, in the window's words (`trayMenuLines`; the tooltip is built from the same lines). Rust: `build_tray_menu` (launch and every change), `set_tray_status_lines`, which rebuilds only when a line changed.
- **Notifications:** `tauri-plugin-notification`; `notificationsFor` decides, on every status report: one note when a network that should be connected has been down for a minute, one when it is back after that note; not for a network the user switched off; a gap of more than 30 s between reports restarts the minute.
- **Found in passing:** "Copy diagnostic info" (Settings → About) failed on every click since v0.10.99: its command asked for `State<AppState>`, the app manages `Arc<AppState>`, and Tauri refuses a command whose state is not managed. Fixed; `commands_ask_for_the_managed_state` reads every command's state type.
- **Tests:** in `desktop-status.test.mjs`: the lines, the minute, once, back only after a note, switched off, an error counts, sleep, no word, waiting states, the tray with a dead agent, the notifier; Rust `tray_menu_starts_with_the_status_lines`, `notifications_and_tray_lines_are_wired`. Fifteen planted bugs, each caught by its own test once two tests were fixed: both read `lib.rs` including their own strings (a removed plugin init passed), and the setup check matched the same call in `set_tray_status_lines`.
- **Review** (three readers, each finding checked by a skeptic; 8 confirmed, 11 refuted), fixed:
  - The tray (icon, tooltip and the new lines) kept the last report when the agent stopped answering: the offline paths never updated it. Now one `trayView` drives all three, on reports and on every failed try: "Connecting…" for 10 s, then "hopssh isn't running", as the window says. The icon and tooltip had the gap before this change.
  - A network switched off with an old error got notes: fixed with `switchedOff` (see the entry above).
  - A note said "is not connected" while the window said "Connecting…": "Connecting…" and "Reconnecting…" now hold the count, neither down nor up.
  - Tests: the notifier (`notify.ts`: permission once, at the first note; a refusal holds; a failing OS) runs with fakes; the Rust checks count only live calls, read the menu order from its item list, and accept no other state type for a command.
- **Second review** (on PR 30, after PR 29 merged; three readers, two skeptics per finding; 12 findings, 7 upheld by both), fixed, each with a test that failed first:
  - A watchdog restart forgot a network's outage: for a moment it does not run and has no error, and the rule dropped it as if switched off. "Connected again" was lost, and a failed restart sent "not connected" twice for one outage. Now only `switchedOff` drops a network; one that does not run, with no error, holds the count.
  - The tray turned to "hopssh isn't running" 5 to 8 s after the window: it looked only at the failed tries, which come at 0, 0.5, 1.5, 3.5, 7.5, 15.5 s. `makeTraySync` (`tray.ts`) sets a timer for the 10 s mark; a report cancels it. Tested with a fake clock.
  - A network named `constructor` (the agent allows it) never got a note: the watch was a plain object keyed by name. No prototype now, and the read checks own keys.
  - Tests that a regression would have passed: the dedupe check stood before `set_menu` but did not check the `return`; two checks matched commented-out code; the store's calls were only counted; the `.manage` call was unchecked; the 30 s gap was tested only at 8 h (and built from the constant, so a changed constant moved the test with it); the wait branch after a gap was untested. Each now fails on its planted bug: 9 JS and 6 Rust plants, each read.
  - A check of that fix (two readers, a skeptic each) found two more, fixed the same way: the hold had no end, so with an agent before v0.11.36 (no `switchedOff`) a network the user disconnected kept its old outage, and a reconnect an hour later sent "connected again" for nothing, "not connected" at once, or nothing for a new outage; the hold now ends after a minute. And the tray's timer, after the clock was set back more than 24.8 days, got a delay past 2^31 ms and fired every millisecond; it is capped at 10 s. 5 more plants, each read.
  - Not changed here (pre-existing, filed in open-questions): a frozen agent that accepts the connection and never answers leaves the window and the tray on the last report; a network whose restart after a renewal failed shows "Not connected" with no error while the agent retries.
- **Not run:** a notification on a real desktop (macOS ad-hoc signed app, Windows, Linux); the menu rebuild on Windows and Linux.

Pages touched: 3 updated (decisions/desktop-status-and-device-list.md, open-questions.md, log.md).

## [2026-12-08] fix | Windows: closing a UDP socket while it sends (vendor patch `windows-rio-close`)

- **Found:** CI's `windows (3)` on PR 30 panicked in `internal/mesh`: `nil pointer dereference` at `udp.(*RIOConn).WriteTo` (`udp_rio_windows.go:301`), from a lighthouse answering a host update just as its network closed. A crash of the process, not of a test: on a server it ends every network.
- **Cause** (upstream Nebula v1.11.2; v1.12.0 and master the same on 2026-12-08): `WriteTo` and `receive` check `isOpen` once on the way in and then use the socket and the rings without a lock against `Close`, which frees them (`CloseAndZero`: buffers freed, pointer zeroed). A send that had passed the check wrote through a zeroed or freed ring. The file says it is inspired by wireguard-go's `bind_windows.go`, which guards this with an `RWMutex`; Nebula's copy left it out.
- **Fix** (`patches/windows-rio-close.patch`): an `RWMutex` on `RIOConn`. `WriteTo` and `receive` hold it for reading; `WriteTo` checks `isOpen` again once it has the ring (while it waited, `Close` may have woken the sender before it, and nothing would wake it). `Close` wakes whoever waits for a completion, then takes the lock before it frees the socket and the rings (still the socket first).
- **Tests** (in the patch, Windows only; CI's `windows` job runs `github.com/slackhq/nebula/udp` in each part, without `-race`; `TestCIRunsEveryKindOfTest` fails if it goes):
  - `TestRIOCloseWhileSending`: two senders and a reader, closed 300 times. Red on upstream's code 3 of 3 runs, three ways: a nil pointer in `WriteTo` (the CI panic), one in `ListenOut`, and `cq is corrupt` in `ListenOut` (rounds 17 to 128).
  - It caught only one of five planted bugs every time: without the read-lock in the reader 1 of 3, without the lock in `Close`, the second check or the senders' read-lock 0 of 3. Once `WriteTo` checks again after the ring's lock, the window left is too narrow for a loop to hit.
  - So `TestRIOCloseWaitsForUsers`: the test holds a ring's lock itself, so a send or a receive waits at a known point while `Close` runs. Each of the five plants fails it 3 of 3, each with its own message ("Close returned while a WriteTo was inside", "… while a receive was inside", "a WriteTo that waited … `<nil>`, want net.ErrClosed", "Close did not return in 5 s").
- **Review** (two readers, a skeptic per finding; 4 upheld, 1 refuted), fixed, each red first:
  - The new wait made an old loop matter: `receive` goes round again for each datagram too big for a slot without checking `isOpen`, and `Close` now waits for it, so a stream of them faster than the loop drains would hold `Close` (and Nebula's `Stop`, which holds its lock across it). It checks before going round now, as wireguard-go does. Test: 100 oversized datagrams and one that fits, queued while `Close` begins; before the fix the reader went on to the small one (3 of 3).
  - Close's wake-up of a sender waiting for a completion had no test (the ring is rarely full): a subtest marks the ring full with nothing in flight. And the wait for a reader in `GetQueuedCompletionStatus` was a 20 ms sleep, which a slow runner could beat: both now read the goroutine's stack until it shows the wait. (The first version of that check searched by function and found a goroutine left waiting by an earlier failed run: three plants passed 1 run in 3. It follows the goroutine by number now.)
  - With RIO unavailable on the runner, every test would have skipped and the step passed: on a CI runner (`CI` set) the test fails instead.
  - Refuted as a defect, though its gap was real and is covered above: a reader's claim that the tx wake-up's missing test meant a hang (the wake-up is there). Its other half, the re-check after the tx wait, is upstream's code.
- **Checked:** both tests 10 runs of 10 in a Windows 11 ARM64 VM; eight plants (the five above, each wake-up alone, the check before a retry), each failing `TestRIOCloseWaitsForUsers` 3 of 3; `make vendor` + `make patch-check` (16 patches); build and vet for macOS, Windows and Linux; `make test-race` on the Mac (the Windows file is not compiled there); `TestCIRunsEveryKindOfTest` fails when the CI step goes.
- **Not covered:** `LocalAddr` reads the socket handle without the lock (after `Close` it gets an error; a reused handle number could give another socket's address); x64 Windows only through CI.

Pages touched: 1 updated (log.md); patches/README.md and CLAUDE.md (Vendor Patch).

## [2026-12-08] feat | Signed releases: `hop-agent update` and `hop-server update` check `SHA256SUMS.minisig`

- **Decided** (the owner, the same day): a release key for hop-agent and hop-server, a second key for the desktop updater; no Authenticode, GPG or license file for now. Page: [[decisions/update-signing]].
- **Built (this change, the release key):**
  - `internal/selfupdate/minisign.go`: a minisign verifier (Ed25519 over BLAKE2b-512, the trusted comment signed too) on the vendored `golang.org/x/crypto`. Keys are `internal/selfupdate/keys/*.pub`, compiled in; several may be there, for a change of key.
  - `Apply` installs only a release tag (`vX.Y.Z`) whose `SHA256SUMS.minisig` a compiled-in key accepts with the comment `hopssh <tag> SHA256SUMS`, and whose binary has the hash the signed file lists. The signature comes from the control plane (`GET /download/SHA256SUMS.minisig?version=`, a new public route, served from the newest release that has it), or from GitHub when the control plane is older (it answers 400 there) or down.
  - `release.yml`: a `sign` job (environment `release-signing`, `permissions: {}`, nothing checked out) writes and signs `SHA256SUMS` with minisign from Ubuntu's archive. The `release` job runs `go run ./scripts/verify-release dist "$TAG"` (`selfupdate.CheckReleaseDir`: signed for this tag with a key in the repository, every `hop-*` listed, every listed file there with its hash) before it uploads anything, then uploads binaries, signature, checksums. `release-mark-latest.sh` requires the signature.
  - `scripts/release-keys.sh`: the owner makes both key pairs (`minisign -G -E`, with a password), the environment limited to tags `v*`, and its four secrets; it copies the public halves into the repository.
- **Tests:** 17 ways a signature is refused (each against signatures made by the real minisign 2.0, which also checks ours); 13 release directories for `CheckReleaseDir`; 12 new cases in `TestE2E_Update` (the built binary updating itself from a test control plane: another key, another release, another file, other checksums, the version changed after signing, the legacy kind, no signature, a control plane without the route or down, a dev version, a build without keys); the route in `TestE2E_Access` / `TestE2E_Audit` and its own test; `TestReleaseWorkflows_ChecksumsSignedApart` reads the workflow (one job has the key, in the environment, no permissions, only artifact actions, the comment from `selfupdate.ChecksumsComment`, the check before the first upload, the upload order).
- **Plants** (rule 12): 18, each read. 17 caught for the right reason. One, dropping the check of the algorithm byte, was missed: a legacy signature then fails the hash check anyway, so nothing changes. Its harmful form (a legacy signature checked over the raw file and accepted) fails three tests.
- **Checked by hand:** in the Ubuntu 26.10 VM, the sign step with minisign 0.12 (right password signs, a wrong one stops with exit 2, an empty secret stops with the error); `CheckReleaseDir` accepts what it signed and refuses another tag and another key; `GOFLAGS=-mod=mod go run ./scripts/verify-release` without `vendor/` leaves `go.sum` alone. The key script, with a fake `gh` and `expect`, on macOS bash 3.2: keys made, environment and tag rule, four secrets, and a key it made signs what its public half accepts.
- **Not covered:** the workflow runs only on a tag, so its first real run is the next release, which fails until the keys exist (`release-keys.sh`, then commit `hopssh-release.pub`). Agents up to v0.11.35 install the first signed release without checking it. The desktop half is next.
- **Review** (four readers, a skeptic per reader's findings; 8 of 18 findings upheld), fixed:
  - **Nothing gated the key but the tag pattern.** `main` has no branch protection and the repository no ruleset, and the tagged commit defines the workflow that runs, gate and sign job included. So a stolen token with `contents: write` could push a commit to main and a tag `v*`, and get its code signed (or print the key). `release-keys.sh` now makes the owner the environment's required reviewer (each release waits for an approval) and adds a ruleset that lets only admins create, move or delete tags `v*`. It does both before it makes a key, and stops if the reviewer did not take. Dry runs with a fake `gh`: both request bodies are valid JSON; a non-admin and a missing reviewer stop it with no key made.
  - **Every job could write the release** (the workflow's `contents: write`), including those that run npm and third-party actions. The default is now read; only the uploading job writes. `TestReleaseWorkflows_OnlyTheUploaderWrites` (red first: the release job had no write of its own).
  - **The workflow test missed ways around it:** a job-level `env` with the key, `continue-on-error` or `if` on the signing or checking steps, `|| true` after the check, a run step besides minisign in the job with the key. The test now reads whole jobs and the workflow's env, and checks all of these. 10 plants, each caught with its own message.
  - **The no-key case in `TestE2E_Update` would have passed for another reason** once a key is committed ("does not trust"). It now gets an empty key set itself; and each of the 20 failing cases must print its own reason. With a key in `keys/`, the old form fails on that check.
  - **The decision overstated what signing covers:** a compromised build or dependency is signed like any other release; a control plane picks which newer release it offers. Both are listed under Not covered now, with first installs from GitHub.
  - Refuted or out of scope, left: the binary is downloaded unbounded before its check (unchanged, the check still refuses it); `/version` ignoring the signature (needs a release edited by hand); `--version` installing an older signed release (an operator's choice, now in the decision).

Pages touched: 1 created (decisions/update-signing.md), 4 updated (decisions/client-macos-architecture.md, open-questions.md, index.md, log.md); CLAUDE.md (Deployment).

## [2026-12-08] feat | Signed desktop updates, through the control plane

- **Built (the desktop key of [[decisions/update-signing]]):**
  - The control plane: `GET /desktop/update?target=&arch=&bundle=&current=` (public, like `/version`). It offers the newest release that has the platform's update and its `.sig`, if that is newer than `current`, with a URL on the control plane and the signature it read from the release. 404 for a platform no release builds an update for, 400 for a bad version, 204 for nothing newer, 502 when the `.sig` cannot be read or is not a minisign signature (kept per release and file; a failure is tried again after a minute). `/download/desktop/` serves `hopssh-macos-aarch64.app.tar.gz` too.
  - `release-desktop.yml`: the builds hand their files on as artifacts and no longer write the release. `sign-desktop` (environment `release-signing`, `permissions: {}`) signs each update a build made, with the comment `timestamp:…\tfile:…\tversion:X.Y.Z`. `publish-desktop` checks each `.sig` against `clients/desktop/src-tauri/updater.pub` (`scripts/verify-desktop-release`, on the minisign code of `internal/selfupdate`) before it uploads, and uploads the `.sig` files last. Each build sets the app's version from the tag (`clients/desktop/scripts/set-version.mjs`); it was 0.1.0 in every build.
  - The app: `build.rs` compiles in `updater.pub`; the updater has no endpoints of its own and `requireSignedVersion`; the JS side has no updater permission. Settings → Install asks the app, which asks `/desktop/update` on the control plane it is enrolled with (https only), installs through the plugin, and on macOS refreshes the background service's hop-agent with one admin prompt. When the check fails (an older control plane, plain http) Install runs the control plane's installer as before.
- **Tests:** `internal/api/desktop_update_test.go` (each answer above, the cache, the URL per endpoint), `TestReleaseWorkflows_DesktopUpdatesSignedApart` and `_DesktopBuildsHaveTheTagsVersion` (who holds the key and who writes; the files signed are exactly those the route offers and the builds make; check before upload; `.sig` last), `TestReleaseWorkflows_OnlyTheUploaderWrites` for both workflows, `internal/selfupdate/desktop_test.go` (the comment, a wrong file, version or key, a directory with a stray or missing file), `TestDesktopSetVersion`, and Rust tripwires for the app's side.
- **Plants** (rule 12), each read: the route 14, 13 caught; the one missed takes away one of two size limits, either of which is enough (both away is caught). The workflow 20 of 20. The verifier and the version script 10, 9 caught; the one missed (no trim of the `.sig`) changes nothing, Go's base64 skips line ends.
- **Checked by hand:** a signature by minisign 2.0 passes `verify-desktop-release`, and fails for another tag. The sign step itself, with minisign 0.12 in the Ubuntu VM: what it writes passes the Go check, real tabs in the comment.
- **Not covered:** the workflow runs only on a tag, so its first run is the next release, and that has no desktop files until the owner has run `scripts/release-keys.sh` and `updater.pub` is committed. The plugin's install was not run on any system here (no app was installed on this Mac). A Windows or Linux build that fails (they may) leaves its platform without an update in that release.
- **Review** (four readers, a skeptic for each finding; 9 of 19 upheld), fixed, each with a test made red first and its fix undone once more (rule 12):
  - **`mark-latest` could not write** once the workflow's default became read: `gh release edit --latest` would fail with 403, and a release whose desktop run finished last would never become GitHub's latest. It has `contents: write` now; `TestReleaseWorkflows_OnlyTheUploaderWrites` requires write for the job that runs the script, and that it runs nothing else.
  - **Install fell back to the unsigned installer** when the control plane offered no signed update (204) or the check failed: whoever can drop or spoil a release's `.sig` would get a file installed that nothing signs. An app that takes signed updates now says why and offers the download page. Rust answers a failed signed check as `error`, not Err, so the WebView knows which case it is.
  - **The banner and Settings followed different checks:** Check for updates did not ask for a signed update, so Settings could promise Terminal and do the other; the banner's Install could fail on an update a later check had replaced, in silence, and dismiss itself. One function (`checkSignedUpdate`) records every answer; the banner keeps itself and shows the error.
  - **The server:** a `.sig` was kept for the process's life (a release uploaded again would be refused by every app until a restart); the lock was held while GitHub was asked; a `.sig` wrapped over lines passed (the plugin's base64 refuses it after the download; the upload check too); build metadata in `current` was read as an older version.
  - **Plants for these fixes:** 17, each read. 16 caught at once. One got through: a second line that sets `signed` to false when the check errs, which brings the installer script back. The tripwire now scans the whole frontend for assignments of `updateState.signed` and allows one, from the check's `inApp`. The earlier miss "no trim of the `.sig`" is caught now (a trailing newline no longer passes the one-line check without it).
  - Refuted, left: the sign jobs do wait for every build (`needs`); a failed macOS build withholding the other installers is by design; the build jobs could already write the release before; a Windows service runs another copy of hop-agent than the one the installer replaces.

Pages touched: 6 updated (decisions/update-signing.md, decisions/client-windows-linux-architecture.md, decisions/desktop-status-and-device-list.md, open-questions.md, index.md, log.md); CLAUDE.md (Deployment), clients/desktop/SIGNING.md.

## [2026-12-08] ops | The release keys are made

- The owner ran `scripts/release-keys.sh`: the environment `release-signing` (only tags `v*`, the owner the only approver), the ruleset "hopssh release tags" (only admins create, move or delete a tag `v*`), the four secrets, and both public halves: `internal/selfupdate/keys/hopssh-release.pub` (key `B3837AFFD39ACFB7`) and `clients/desktop/src-tauri/updater.pub` (key `06D6C9F2A7BF9477`). Checked afterwards by name only (secret values cannot be read back): reviewers, branch policy, secret names, ruleset; both keys Ed25519; `TestDesktopKeyIsNotAReleaseKey` runs and passes; the desktop build compiles in exactly `updater.pub`.
- **Decided** (the owner): the keys stay in GitHub's environment secrets with an offline copy, not in a store of our own (Consul, Vault). Reasons: [[decisions/update-signing]], "The keys: who makes and holds them".
- **Not checked:** that the passwords in the secrets open the keys. The first release's sign jobs show it; a wrong one fails the job before anything is uploaded (`gh secret set … --env release-signing` again, then rerun).

Pages touched: 3 updated (decisions/update-signing.md, open-questions.md, log.md).

## [2026-12-09] fix | release-keys.sh: keys kept in the owner's vault; the vault login

- **What changed:** the script makes both keys with passwords generated by `bw generate` (40 letters and digits), saves each to the owner's Bitwarden-compatible vault (Bitwarden or a self-hosted Vaultwarden) as an item that holds the password and the key file, reads it back, and only then writes GitHub. Missing tools are installed with Homebrew after one question. `--replace` makes new keys while no release is signed with the current ones; the hand-made keys of 2026-12-08 are replaced that way.
- **The owner's first real run** stopped three times, each a fault of the script, now fixed:
  - The vault's two-step login is a passkey. `bw` cannot do WebAuthn and says only "No providers available for this client." The script now asks how to log in: email and master password, or the vault's personal API key (Account settings > Security > Keys > View API key), which skips two-step login (Vaultwarden: `src/api/identity.rs`, client_credentials). The script reads the client_secret itself without echo, because `bw login --apikey`'s own prompt echoes it, and gives it to `bw` only through `BW_CLIENTID`/`BW_CLIENTSECRET` for that one call.
  - The server prompt showed its default in brackets, and a stray `]` was accepted and handed to `bw config server`. Only `https://host[:port][/path]` is accepted now, asked again up to three times.
  - A login that gave no session went on to make keys. Now no key is made unless `bw` gave a session and `bw status` says unlocked on the chosen server.
- **Found in review** (three agents, then 12 planted bugs, 11 caught first and the 12th by a test on a pseudo-terminal): a second Ctrl-C could cut the logout short; closing the terminal or Ctrl-\ skipped the clean-up (Ctrl-\ left both key files in the temporary folder); a Ctrl-C while a secret was being set threw the vault items away although GitHub may have the secret; a null serverUrl (bw's US cloud) accepted the EU address. All fixed.
- **bw 2026.11.1 facts** (read in its `bw.js`): prompts and errors go to stderr, `--raw` puts only the session on stdout; `bw logout` when nobody is logged in prints "You are not logged in." and exits 1, so cleanup logs out only a login that completed; after an API-key login the vault is locked, and `bw unlock --raw` gives the session; `bw logout` removes the stored API key, `bw lock` does not.
- **Tests:** `internal/api/release_keys_test.go` (fake gh, bw and brew; the real minisign and jq; the client_secret checked on a pseudo-terminal). They pass on macOS (`/bin/bash` 3.2) and in the Ubuntu VM (bash 5.3, minisign 0.12).
- **Not checked:** a real login to the owner's vault; the owner's next run is the first.

Pages touched: 1 updated (log.md).

## [2026-12-09] ops | The release keys are made again, kept in the owner's vault

- The owner ran `scripts/release-keys.sh --replace`, logging in to their Vaultwarden with its personal API key. New keys: release `786F3336BF270377` (`internal/selfupdate/keys/hopssh-release.pub`), desktop `EA658F5187F071EB` (`clients/desktop/src-tauri/updater.pub`), both Ed25519. Their secret halves and generated passwords are items in the owner's vault and the four secrets of `release-signing` (set 2026-12-09 17:55Z). They replace the keys of 2026-12-08 (`B3837AFFD39ACFB7`, `06D6C9F2A7BF9477`), which signed no release; their files are to be deleted by the owner.
- **Seen on the way:** a paste of the `client_id` that carried a line break, followed by Enter, gave an empty `client_secret`, and the script stopped ("the API key needs a client_id and a client_secret") before calling bw; the next run passed.
- **Checked afterwards:** secret names and dates, both `.pub` files (113 bytes, `Ed` keys), the vault logged out (`bw status`: unauthenticated). **Not checked:** that the passwords in the secrets open the keys; the script signed and verified with each key before saving it, and the first release's sign jobs show it.

Pages touched: 2 updated (decisions/update-signing.md, log.md).

## [2026-12-10] fix | every copy into /usr/local/bin re-signs the agent (PR 38)

- The MBP post-update incident: the system agent was killed by AMFI at every start (exit 69, `OS_REASON_CODESIGNING`) because the desktop app's convert step copies the bundled agent with plain `cp`, which drops the ad-hoc signature's validity. Full post-mortem: [[incidents/2026-12-10-mbp-amfi-signature-lost-on-copy]]. Fixed by hand on both Macs the same day; PR 38 fixes every copy path in code: `lib.rs` convert + service-refresh scripts, the install-script refresh in `distribution.go`, a best-effort darwin re-sign in `selfupdate.Apply`, and `dev-deploy.sh` on both sides. Tripwire tests pin copy → sign → spawn ordering in each generator.
- CI note: the Windows `TestHoldWritesSilence` flake (2.367 s vs the 2.2 s window) and the macOS `TestE2E_FirewallDelivery` flake (the open-flow echo under its 2 s deadline on a loaded runner) both passed on rerun; neither touches code PR 38 changes.

Pages touched: 2 updated (index.md, log.md), 1 added (incidents/2026-12-10-mbp-amfi-signature-lost-on-copy.md).

## [2026-12-10] audit | the past few days' changes are covered, with two gaps closed

- A coverage audit of PRs 31 to 38 (update signing, the release pipeline, the CI merge, the AMFI re-sign) found the invariants held and named the gaps. The signing and release axes were already locked: `TestE2E_Update` (20 cases) fails when `verifyRelease` stops checking the signature, `TestDesktopKeyIsNotAReleaseKey` and `internal/api/desktop_update_test.go` hold the two keys apart, and `internal/release/*_test.go` covers the release command's own steps.
- **Gap closed — the macOS re-sign after an update had no test.** `TestE2E_Update` runs `Apply` for real, but its "new binary" is text, so `codesign` refuses it and only the warning prints: deleting the whole darwin block left `go test ./internal/selfupdate/` green. `internal/selfupdate/resign_test.go` now reads the source and pins the re-sign's presence, its place after `replaceBinary`, its `runtime.GOOS == "darwin"` guard, and that a failure warns instead of failing the update; `TestAdHocSignsABinary` runs the command line against a real file. Three planted regressions (block deleted, block moved before the replace, failure turned into an error) each fail the test, read for the reason.
- **Gap closed — two CI invariants of the merged Mac job were unpinned.** `internal/cigate/workflow_test.go::TestMacJobRunsBothSuitesInOneRun` requires the race step's `if:` to carry `!cancelled()` and the job's `timeout-minutes` to stay at 90 or more. The first version of the test asked whether the step runs whenever the job does, and a step with **no** `if:` answers yes, so deleting the line passed; the test now asks for the condition itself. Both regressions fail it.
- **Left open, ranked:** `scripts/dev-deploy.sh` re-signs on both sides and no test reads the file (developer-only); the bundled agent inside the `.app` is not re-signed after an in-app update (the bundle is signed at build time); the failure branches are silent by design and nothing records that. The compiled-in key fingerprints are not pinned — `parsePublicKey` ignores the header comment, so a `.pub` replaced by another valid key passes every test and is caught at the next release, not silently.
- **Local gate:** `go test -mod=vendor ./internal/selfupdate/ ./internal/api/... ./internal/cigate/ ./internal/release/...` all ok; `cargo test` in `clients/desktop/src-tauri` 112 passed.

Pages touched: 2 updated (log.md, incidents/2026-12-10-mbp-amfi-signature-lost-on-copy.md).

## [2026-12-14] ci | the release-keys tests in their own Mac job (perf/darwin-keys)

The 14 `TestReleaseKeys_*` tests were most of the darwin job's time (467 s of its step on a `macos-latest` runner, run 49292849310). They leave `MAC_PR_TESTS` for `MAC_KEYS_TESTS` (`make test-darwin-keys`), in a job of their own, `darwin-keys` in `ci.yml`, behind a path gate `keys` (`scripts/ci-changes.sh`: `scripts/release-keys.sh`, `internal/api/release_keys_test.go`, `go.mod`, `go.sum` (the pinned pty the interrupt tests drive), the Makefile, `ci.yml`; true on push as on the other gates). `darwin` keeps the rest of the Mac tests of `internal/api` and `internal/selfupdate` and no longer installs minisign, which none of them uses. `pr-gate` needs the new job. The Linux shards still run all 14 on every pull request (shard 5, which installs minisign). The desktop key `updater.pub` left the Mac gate: no Mac test of a pull request reads it (the release-keys tests run in a checkout of their own, and `TestDesktopKeys` runs on Linux and, on push and nightly, on a Mac); the desktop job takes it.

Guards (`internal/cigate`): the path-gate cases now expect `keys`; `TestKeysGateFollowsWhatTheKeysTestsRead` checks the gate against the paths the tests reach; `TestMacJobsAreFew` counts the Mac jobs by matrix (a pull request at most four, a push five with `macos.yml`, the nightly four); `TestPROnlyJobsFitTheRunnerCap` counts Linux and Windows jobs against 20, since the five macOS slots have their own check (an assumption, not measured: open-questions.md); `TestEveryGateIsWired` checks each gate a job reads is an output of `changes` and printed by the script; `TestMacKeysTestsAreTheReleaseKeysTests`, `TestMacKeysTargetRunsItsTests` and `TestMinisignIsInstalledWhereTheKeysRun`. Five new guard tests are in shard 6 of `scripts/linux-shards.txt`.

Measured locally, Apple M5 Max, 18 cores, wall time: before the split `make test-darwin PKGS='./internal/api ./internal/selfupdate'` 145 s; after it, `darwin` 21.5 s and `make test-darwin-keys` 124 s. On a runner the keys job is estimated at about 400 s (the runner ratio 3.2). Not run on CI yet.

Pages touched: 3 updated (log.md, open-questions.md, development.md, the CI section).

## [2026-12-14] ci | a push to main starts no Mac job; the keys gate drops the Makefile and ci.yml (perf/darwin-keys)

The first push run of `ci.yml` on main (run 49297829566, commit 7ff6f72) passed every job but `darwin`. That job never got a macOS runner: queued 13:31 to 13:48 UTC, no step run, cancelled. `pr-gate` failed, so the run was red, on a commit whose tests had passed; only one or two Mac jobs ran at a time on the account then. The release gate needs that push run green, so Mac capacity must not decide it. `scripts/ci-changes.sh` now answers `mac=false`, `keys=false` and `desktop=false` on any event that is not a pull request, and `netlab=true` as before; the Mac jobs' `if:` conditions are unchanged, and a skipped job passes `pr-gate`. Mac coverage on main: `macos.yml` runs the whole Go suite on each push (the release-keys tests included), and `nightly.yml` the rest each night. The desktop app's Mac tests (`desktop-mac`) now run on a pull request only, and nothing else runs them; `open-questions.md` has it.

The keys gate: `keys_globs` loses `Makefile` and `.github/workflows/ci.yml`. A pull request that edits CI files or the Makefile no longer pays the keys job (about 7 minutes on a runner, estimated); Linux shard 5 runs the 14 release-keys tests on every pull request. The script, the test, `go.mod` and `go.sum` stay in the gate.

Guards (`internal/cigate`): `TestPushStartsNoMacJob` is new (shard 3 of `scripts/linux-shards.txt`, the least measured time) and expects no Mac job of `ci.yml` on a push; it failed on the previous script. `TestCIChangesFollowTheFiles` expects the push answers above, and `false` for keys on a change to the Makefile or the workflow. `TestMacJobsAreFew` counts macos.yml's job alone for a push, and `TestKeysGateFollowsWhatTheKeysTestsRead` no longer requires the Makefile or the workflow. Not checked on CI yet: the first push run after this merges is the check that the skipped jobs pass `pr-gate`.

Pages touched: 2 updated (log.md, open-questions.md). Outside the wiki: `docs/development.md`, `.github/workflows/ci.yml`, `scripts/ci-changes.sh`, `scripts/ci-passed.sh`, `scripts/linux-shards.txt`, `internal/cigate`.

## [2026-12-14] ci | review of perf/darwin-keys: the desktop app's Mac tests in the nightly; two gate faults (perf/darwin-keys)

Three faults found by review of the branch; each was reproduced on HEAD first.

- **The desktop app's Mac tests ran on no push and no nightly.** The push run had run `desktop-mac` until the push change, and nothing else ran the app's Mac-only Rust. `nightly.yml`'s `mac-race` job now runs the same steps as `desktop-mac` after the race detector, on the same runner, so the nightly still starts four Mac jobs. Its timeout is 135 minutes (the race suite's 90 and the app's 45). `TestDesktopMacTestsRunEachNight` keeps the steps equal. Not measured on a runner. This closes the open item on the desktop app's Mac tests, and supersedes the note on it in the entry above.
- **`TestEveryGateIsWired` passed with a gate's pull-request line deleted.** The push branch prints the same name as a literal (`echo "keys=false"`), and the check searched for `echo "keys="`. It now searches for `echo "<gate>=$(flag`, the form only the pull-request branch has; the deletion fails it.
- **A file that defines a `MAC_PR_TESTS` test was not in the darwin gate.** `TestE2E_LighthouseAnswers` is in `internal/client/path_question_test.go`, which `mac_globs` did not take, so a pull request that changed only that file started no Mac job. The file is in `mac_globs` now. `TestMacPRTestFilesTakeTheDarwinGate` (new) checks every name of `MAC_PR_TESTS`. The fault predates the branch.

Pages touched: 3 updated (log.md, open-questions.md: the desktop item is closed, development.md: the nightly bullet). Outside the wiki: `.github/workflows/ci.yml`, `nightly.yml`, `scripts/ci-changes.sh`, `scripts/ci-passed.sh`, `scripts/linux-shards.txt`, `internal/cigate`.

## [2026-12-14] change | the heartbeat interval is declared by the server

The answer to a heartbeat now carries `next`, the seconds until the device's next beat. The server reads it from `HOPSSH_HEARTBEAT_NEXT` (default 60, the product's value, unchanged; an invalid value stops the server at start, as `--quic-port` does). The agent keeps it within 5 to 75 s. Two beats at 75 s with the ±10 % jitter are 165 s, and `last_seen_at` is written up to 5 s after a beat arrives: 170 s against the 180 s stale threshold (80 s would reach 181 s, so the ceiling is 75). The agent decodes `next` on its own, so a value that is not a number costs nothing else in the answer. Old agents ignore the field and keep 60 s. The e2e harness and the lab's `hop-server` set 5 s, because the long tests wait for beats. Red first, on temporary stubs for the new functions with the loop unchanged: the loop test's second beat did not come within its 15 s bound, and the clamp and answer tests failed. HEAD's answer has no `next`, so a HEAD agent keeps 60 s; that case was read from the code, not run as a red. Measured on this Mac, HEAD against the branch, the five long `cmd/agent` tests: `TestE2E_DeletedPeer` 92.0 s to 37.9 s, `TestE2E_FirewallApplied` 127.3 s to 10.5 s, `TestE2E_BlockIncoming` 184.8 s to 18.0 s, `TestE2E_ExitNode_InApp` 186.4 s to 65.6 s, `TestE2E_SubnetRoutes_InApp` 172.6 s to 65.8 s; the five together 763.5 s to 198.0 s. The product default stays 60 s. Open for the owner: whether an operator may set the interval (today only the environment and the flag, and only the test harnesses set it), whether the per-IP agent limiter should be keyed by node before any shorter default, and whether the ceiling is 79 s (see the flush lag above).

The full lab on this branch (`make netlab` in the podman VM, 2026-12-14, about 11 minutes of wall time): 34 of 34 top-level tests PASS, 0 FAIL. The longest: TestIdle 347 s, TestOneWayLAN 343 s (both subtests), TestOneWayDirect 306 s, TestSameProvider 188 s; the rest under 135 s. The Linux durations of cmd/agent, internal/api, internal/client, internal/e2etest and internal/cigate were measured again in the VM (`go test -json`, 2026-12-14, `linux-test-durations-2026-12-14-heartbeat-next.tsv`), and `scripts/linux-shards.txt` was regenerated from them: the model predicts the slowest shard at 211 s (shard 1, TestE2E_Blocklist alone, 150 s measured) and the others at 184 s. The part split of the lab is unchanged. Part 1 holds the three longest tests (TestIdle 347 s, TestOneWayLAN 343 s, TestOneWayDirect 306 s) and runs on push and nightly only; the pull-request parts 2 and 3 are about 190 s and about 150 s (estimated from these times, build included). Moving TestOneWayLAN into a pull-request part would raise that part's wall to about 345 s.

Pages touched: log.md, open-questions.md; decisions/exit-nodes.md; concepts/e2e-tests.md, concepts/netlab.md, concepts/firewall-rules.md, concepts/deleted-devices.md; features.md, architecture.md, CHANGELOG.md.

## [2026-12-14] correct | macos.yml runs by hand since 8c63136; the 2026-12-14 CI entry said it ran on each push

The 2026-12-14 `ci` entry ("a push to main starts no Mac job") says that `macos.yml` runs the whole Go suite on each push. That held until commit 8c63136 ("macos: the Mac suite runs by hand, not on each push to main") removed the `push` trigger: `macos.yml` now has `workflow_dispatch` only. The Mac coverage on main is now: a push starts the Mac build of `build-main.yml` (`build-mac`), which builds the Go binaries and the desktop app and runs no test; `macos.yml` runs the whole suite when started by hand; and `nightly.yml`, each night at 03:20 UTC, runs the suite in three parts (`mac-test`), then the race detector with the desktop app's Mac tests (`mac-race`). A release needs the newest nightly result green and finished within 24 hours (`scripts/ci-passed.sh`). That ci entry stays as history, since this log is append-only.

Pages touched: log.md (open-questions.md, development.md and CLAUDE.md already say "by hand").

## [2026-12-15] change | macOS: a new choice of an exit node is tried before it stands

With Tailscale's DNS on, an exit node left a Mac with no name resolution although the tunnel worked. The agent refuses such a choice, or takes it back when names don't resolve; a choice that stood already is never undone (fail closed). The refresh of the host routes no longer races the teardown (3 of 3 runs of the new test failed before the fix), and follows the network that uses the exit.

Pages touched: log.md, open-questions.md, decisions/exit-nodes.md; CHANGELOG.md. Outside the wiki: `internal/client`, `clients/desktop`, `scripts/linux-shards.txt`, `Makefile`.

## [2026-12-15] change | macOS: an exit node works beside another VPN's DNS

The agent keeps a resolver of its own, for every name, before Tailscale's (`internal/scdns`). The check before and after a new choice goes by the order macOS asks in, not by the order `scutil --dns` lists, and no longer passes when another VPN's resolver answered. DNS servers someone sets while an exit is in use are kept when it is turned off; before, they were overwritten with the ones from before the exit.

Pages touched: log.md, open-questions.md, decisions/exit-nodes.md; CHANGELOG.md. Outside the wiki: `internal/scdns`, `internal/client`, `Makefile`, `ci.yml`, `scripts/`.

## [2026-12-29] change | a device that moves gets its direct path back, and a relay is always set up

Two devices behind one router asked for the same outside port, a lost mapping was never withdrawn, and a lost relay request left a pair without any connection. Causes, tests and fixes: [[incidents/2026-12-29-relayed-after-leaving-home]]. The macOS service's log is rotated, the server logs refused devices, and `hop-agent status` shows the outside port.

Pages touched: incidents/2026-12-29-relayed-after-leaving-home.md (new), index.md, log.md, concepts/netlab.md, concepts/macos-system-mode.md; features.md, enrollment.md, CHANGELOG.md, specs/direct-paths-and-port-mapping.md. Outside the wiki: `internal/portmap`, `internal/client`, `internal/api`, `internal/netlab`, `patches/relays.patch`, `scripts/linux-shards.txt`, `Makefile`.
