# hopssh wiki — index

> **Read [SCHEMA.md](SCHEMA.md) before maintaining or extending this wiki.** It's the operating manual. Wiki bootstrapped via the [dev-wiki framework](https://github.com/trustos/dev-wiki) (vendored — see `docs/wiki/.framework-version`).

## Page types in use

Karpathy's gist enumerates 6 canonical page types (summary, entity, concept, comparison, synthesis, overview). For a code project we use seven (4 carried + 3 dev-domain additions):

| Our type | Maps to gist type(s) | Examples |
|---|---|---|
| `entity` | entity | machines, networks, services |
| `concept` | concept, overview | architectural ideas (sleep-wake, watchdog) |
| `decision` (ADR) | (new — dev-domain) | why we chose Y over Z |
| `incident` | (new — dev-domain) | forensic post-mortems |
| `phase` | synthesis + summary, dated | per-phase post-mortems with shipped version |
| `benchmark` | comparison + summary | perf baselines, regression markers |
| `runbook` | (new — dev-domain) | symptom → action operational wisdom |

Per-source `summary` pages (Karpathy's pattern for an article-research wiki) don't fit because our raw sources are forensic dumps and code commits — synthesis happens at the incident or phase level, not per-document.

## Entities

Real-world things — machines, networks, services, accounts.

- [[entities/mbp]] — yavors-macbook-pro (M-series, lid-closed laptop, primary sleep/wake test subject)
- [[entities/mac-mini]] — tenevis-mac-mini-2 (always-on, home network, behind UPnP-capable TP-Link router with stable public IP `46.10.240.91`)
- [[entities/hopssh-cloud]] — control plane on Oracle Cloud (arm64), Nomad-deployed, Traefik-fronted, hopssh.com

## Concepts

Architectural ideas the code embodies but doesn't explain.

- [[concepts/sleep-wake]] — what survives sleep on macOS, what doesn't, why
- [[concepts/cert-renewal]] — 24h cert lifecycle, fixed renewal instant, Phase HH pre-start renewal + recovery loop
- [[concepts/watchdog]] — Phase P2 stuck-data-plane watchdog, restartFn, forensic dumps
- [[concepts/e2e-tests]] — the real server and the real agent under test: how to run it, what is covered, what is not, pinned gaps. **Read before changing a route, a permission, renewal or the database.**
- [[concepts/netlab]] — the real server and root agents behind simulated routers, carriers, relays and bad lines: one command, what it found, what it can't show. **Read before touching paths, relays, roaming or the Nebula patches.**
- [[concepts/loss-on-a-limited-line]] — the retransmits of a short upload are TCP finding the line's speed, the same without the tunnel; an early signal from the delay was tried and removed. **Read before trying to make the tunnel lose fewer packets.**
- [[concepts/defender-filter-on-the-mbp]] — open: hop's download to the MBP was 25 to 68 Mbit/s for six hours while Defender's filter handled every packet of ours; what is ruled out, a bigger send buffer makes it worse, how to see the state
- [[concepts/macos-udp-send]] — batched sends on macOS; why packets waited or were dropped until patch 28. **Read before touching the Darwin UDP patches.**
- [[concepts/firewall-rules]] — rules between devices set in the dashboard (phase 1 built 2026-11-27: stored, edited, audited; devices don't apply them yet), sent in the heartbeat, loaded by Nebula's in-place reload; what the agent always keeps; what the others do; seven things found on the way. **Read before changing the `firewall:` block or adding rules.**
- [[concepts/deleted-devices]] — a deleted device's certs are refused at once by the lighthouse and within one heartbeat by every device (`pki.blocklist`, built 2026-11-28, not released): what the server records, what the heartbeat carries, how the device applies and keeps it, what is not covered. **Read before changing what is in the heartbeat answer or how a device's config is loaded.**
- [[concepts/macos-system-mode]] — bundled gvisor vs LaunchDaemon kernel-utun, mirror-token + mirror-port handoff
- [[concepts/desktop-client]] — Tauri 2 + Svelte 5 macOS app: shipped capabilities (Phase V→DD), 22 commands, forward gaps
- [[concepts/client-strategy]] — unified Tauri 2 delivery across iOS/Android/macOS/Windows/Linux: shared Svelte UI + gomobile core. **Substrate built (Phase NN, 2026-05-09)** — `internal/client/` extracted from `cmd/agent/`; iOS + Android substrate-ready (gomobile binding pending NN+1).

## Decisions (ADRs)

Why we chose Y over Z. Status: proposed / accepted / superseded.

- [[decisions/phase-s-renewal-ticker]] — `time.NewTicker(60s)` over `time.After(longSleep)` for cert renewal across macOS sleep (accepted, shipped v0.10.82)
- [[decisions/client-macos-architecture]] — macOS Tauri shell + sidecar `hop-agent` (accepted, shipped Phase V→DD = v0.10.96)
- [[decisions/client-windows-linux-architecture]] — Windows + Linux desktop delta on top of macOS baseline (proposed, agent-side ready)
- [[decisions/client-ios-architecture]] — iOS Tauri main app + Network Extension + gomobile xcframework (proposed, substrate built Phase NN)
- [[decisions/client-android-architecture]] — Android Tauri + VpnService foreground + gomobile aar (proposed, substrate built Phase NN)
- [[decisions/firewall-rule-sets]] — a network allows what is always kept, its preset, its own rules and the rule sets its owner attaches; versions with `If-Match` (412 when stale); who may change and attach (accepted 2026-11-27, phase 1 built)
- [[decisions/desktop-status-and-device-list]] — a network is Connected when it reaches its lighthouse; three device dots; one stable order everywhere; no counts; the lighthouse in no device list (accepted 2026-12-08)
- [[decisions/update-signing]] — releases sign `SHA256SUMS` with a release key (minisign) that `hop-agent update` / `hop-server update` check, compiled in; the desktop updater gets its own key (`/desktop/update`, `sign-desktop`); the keys need the owner's approval per release (accepted and built 2026-12-08)
- [[decisions/exit-nodes]] — an admin offers a node (its cert gets 0/0, it masquerades); a device sends everything through it with two half routes, its own UDP kept outside the tunnel; fails closed; kernel TUN, IPv4, Linux and macOS (proposed 2026-12-13)
- [[decisions/subnet-routes]] — an admin approves a node's IPv4 ranges (its cert carries them); every kernel-TUN node routes them through it, skipping its own LAN; one gateway per range; on the exit-node plumbing (accepted 2026-12-13)

## Incidents

Forensic post-mortems of specific failure events.

- [[incidents/2026-05-02-mbp-watchdog-deploy-bounce]] — work-network watchdog tripped during v0.10.84 control-plane rollout; auto-recovered (resolved)
- [[incidents/2026-05-07-mbp-watcher-wedge]] — watchNetworkChanges deadlocked in vendor Nebula call; third watchdog class added in Phase DD (v0.10.96, resolved)
- [[incidents/2026-05-09-linux-desktop-stuck-onboarding]] — Linux .deb fresh-install panic: nil c.runCtx in startInstance because Start was skipped on no-enrollments branch; two-layer fix in v0.11.19 (resolved)
- [[incidents/2026-11-18-mbp-all-certs-expired]] — every network "certificate expired" + "no live instance", never recovers. Main cause: agents since v0.10.82 never renewed *before* expiry. Plus: recovery died with the failed instance, watchdog restarts were no-ops, closing an in-app network could end the agent, macOS held back or dropped packets, **the server deleted every machine that was off for a week**, no SQLite setting was in effect. Fixed in v0.11.27; the server has it, the devices don't yet. **Read before touching renewal, watchdogs, rate limits or connect/disconnect.**
- [[incidents/2026-11-26-mbp-send-stuck-in-kernel]] — one UDP send on macOS did not return for four minutes: it held the send lock, so the network could neither send nor be closed. Fixed in v0.11.30: a send may wait 1 s; a socket that takes nothing for 5 s is replaced; a network that will not shut down ends the agent at once.
- [[incidents/2026-12-14-mbp-agent-copied-over-while-running]] — after the in-app update to v0.11.37 the system agent was refused at every start: the v0.11.36 app copied it over the running file, and the kernel kept the old signature. Fixed by a new file renamed into place, and a repair at launch.
- [[incidents/2026-12-15-release-upload-skipped]] — release v0.11.39: release.yml passed, but its upload job was skipped (a job with no `if:` after a skipped promotion build), so no Go file went up; the tool waited 5 minutes. Fixed on fix/release-upload-skipped (not yet on main)
- [[incidents/2026-12-10-mbp-amfi-signature-lost-on-copy]] — after the .app update the system agent died at every start (exit 69, OS_REASON_CODESIGNING): a copy drops the ad-hoc signature. Fixed in PR 38: every copy into /usr/local/bin is followed by `codesign --force --sign -` before the spawn. **Read before touching any script that copies a macOS binary.**
- [[incidents/2026-12-29-relayed-after-leaving-home]] — a laptop that left home stayed on the relay: both devices used one outside port, the router kept the old flow on its old target, and a lost relay request left no connection at all. Fixed on fix/port-moves-between-devices

## Evaluations

- `raw/evaluation/2026-11-23-code-and-ssh-review.md` — code health, security, the SSH path; ranked gaps
- `raw/evaluation/2026-11-23-p2p-ssh-competitors.md` — what Tailscale, NetBird, ZeroTier and others ship for SSH; where a small product can win
- `raw/competitor-ux/2026-12-08-status-and-device-list.md` — how Tailscale, ZeroTier, NetBird and others show status, devices, the coordination server and the tray; a design and its critique
- `raw/nebula-upgrade/2026-11-18-upstream-survey.md` — Nebula v1.10.3 → v1.11.2 / v1.12.0

## Phases

Per-phase shipped state, post-mortems, what was learned.

- [[phases/phase-ledger]] — single-page canonical table mapping every phase letter → version → commit → 1-line summary → status (live / superseded). Built 2026-05-09 from `git log` + cross-referenced with CLAUDE.md Discovery Log.
- [[phases/phase-s]] — renewal loop survives macOS deep-sleep (v0.10.82, 2026-05-02)
- [[phases/phase-t]] — dashboard table column toggles + RTT replaces dead Handshake (v0.10.83 + v0.10.84, 2026-05-02 → 2026-05-03)
- [[phases/phase-nn]] — `internal/client/` substrate extraction (v0.11.5, 2026-05-09) — unblocks iOS + Android via gomobile

## Benchmarks

Empirical perf snapshots, baselines for regression comparison.

- [[benchmarks/cellular-baseline]] — Yettel BG cellular cold-start direct-P2P (placeholder; populate next session)

## Runbooks

Symptom → action operational wisdom.

- [[runbooks/mesh-dead-kickstart]] — kick the LaunchDaemon when the mesh appears dead but the agent is running
- [[runbooks/refresh-system-mode-binary]] — Phase J workaround: manually refresh `/usr/local/bin/hop-agent` from the .app
- [[runbooks/release-v0.11.27]] — release v0.11.27: the order, the checks, going back, and enrolling every device again
- [[runbooks/notarization-pipeline]] — macOS Developer ID + notarytool + stapler pipeline (planning; blocked on Apple Developer Program enrollment)

## How this maps to existing files

| Topic | Wiki page (TL;DR) | Long-form reference |
|---|---|---|
| Sleep/wake architecture | [[concepts/sleep-wake]] | `docs/sleep-wake-plan.md` |
| macOS HP screen-sharing | (skipped — too niche for wiki) | `docs/macos-hp-screen-sharing-fix.md` |
| Architecture overview | (skipped — covered by code) | `docs/architecture.md` |
| Multi-network design | (TBD) | `docs/multi-network-per-agent-plan.md` |
| Performance work | (skipped) | `docs/performance.md`, `spike/` |

The wiki doesn't replace `docs/`. Wiki pages link out to the long-form docs where they exist.

## Output formats supported

Karpathy's gist enumerates these as first-class outputs the LLM can produce on query:

- **Markdown** (default — files in this wiki, comparison tables inline)
- **Marp slide decks** (markdown → presentation; Obsidian Marp plugin renders inline)
- **matplotlib charts** (Python; data extracted from wiki tables)
- **Obsidian Canvas** (`.canvas` files; visual concept maps)

All optional. The wiki's primary surface is markdown; the rest are on-demand.

## Scaling note

The current wiki is 13 pages, ~1000 lines. The LLM can navigate this directly via `index.md` + backlinks. Karpathy's gist mentions [`qmd`](https://github.com/karpathy/qmd) as a BM25/vector hybrid local search MCP server for when the wiki grows large. **Defer until ~100 pages** — earlier than that, indexed search is overkill versus reading the index + walking links.
