---
type: entity
title: hopssh.com control plane (cloud)
status: current
last_compiled: 2026-12-14
sources:
  - CLAUDE.md (Discovery Log)
  - oci_nomad_cluster/jobs/hopssh.nomad.hcl
  - .github/workflows/release.yml
  - .claude/skills/release/SKILL.md
  - internal/release (the order of make release)
  - internal/api/distribution.go (what /version and /desktop/update name)
---

# hopssh.com control plane

## TL;DR

Single Go binary (`hop-server`) deployed on Oracle Cloud arm64 worker, fronted by Traefik at `hopssh.com`. Nomad-orchestrated; `make release` names the new image tag in `oci_nomad_cluster`, and that repository's `hopssh.yml` deploys it on the self-hosted GitHub Actions runner on the same worker. Lighthouse + relay UDP per-network on ports 42001–42100. Heartbeats land on TCP 9473 behind HTTPS.

## Endpoints

- **HTTPS (API + dashboard)**: `https://hopssh.com` → Traefik → container port 9473
- **Lighthouse / relay UDP**: `132.145.232.64:42001` (home), `:42002` (work). Per-network instances of vendored Nebula, each with its own CA + cert pool.
- **Version probe**: `GET https://hopssh.com/version` → `{"current":"vX.Y.Z","version":"vX.Y.Z","desktop":{"macos-aarch64":"vX.Y.Z", …}}`. `current` is what the process runs. `version` is the newest release whose Go binaries are all up (`hop-agent update` installs it). `desktop` names, per platform, the newest release with that platform's installers. Used to verify deploys.

## Deploy flow

`make release` does it (`.claude/skills/release/SKILL.md`, steps 4 to 7). The owner's manual tag push is not the usual path.

1. The tag `vX.Y.Z` makes its Go files: `release.yml` builds them, or promotes the build of main, pushes `ghcr.io/trustos/hopssh:vX.Y.Z`, uploads the binaries and signs `SHA256SUMS`. GitHub's latest moves to the tag once those files are up.
2. Once the Go files are verified and the tag is latest, `make release` names the tag in `jobs/hopssh.nomad.hcl` of `oci_nomad_cluster` and pushes that to its main.
3. `hopssh.yml` in `oci_nomad_cluster` runs on the self-hosted runner on the Nomad worker, not on a GitHub-hosted one. Its deploys queue in a concurrency group, and it pulls the image before `nomad job run` (oci_nomad_cluster PR 24). The Deploy step took 24 s on v0.11.38 (17–27 s in 11 of the last 12 deploys, 2026-12-14).
4. `make release` counts the deploy as done when that run passed and `/version` names the tag. It does not wait for `release-desktop.yml`: the desktop part is checked after the deploy.

Until `release-desktop.yml` has uploaded the tag's installers, hopssh.com offers the previous release's apps: `/version` `desktop` names the previous release, `/download/desktop/…` redirects to the newest release that has the file, and `/desktop/update` offers nothing newer than the previous release's update. The Go files are already the tag's.

## Side effects of deploys (worth knowing)

- During the swap, the Nebula instances bounce. **Agents see `Close tunnel received, tearing down. certName=hopssh-server` for the lighthouse vpnAddrs**.
- Heartbeat 404s appear briefly mid-rollout (Traefik routes mid-update).
- **The Phase P2 [[../concepts/watchdog]] correctly fires** if a per-network keepalive sees 3 consecutive stuck cycles (~270s) of probe failures. This happened on 2026-05-02 v0.10.84 deploy → forensic dump on the [[mbp]]. Functionally correct (auto-recovered) but noisy.

## Settings worth knowing

- Runs **v0.11.38** (checked with `GET /version` on 2026-12-14: `current` and every `desktop` platform name it). Earlier, v0.11.27 from 2026-11-24, with 5 lighthouses and WAL mode; not checked again.
- `HOPSSH_NODE_PRUNE_AGE_HOURS=0` since 2026-11-24: without it v0.11.26 deletes devices that were silent for 7 days. Keep it for as long as a v0.11.26 image may run.
- v0.11.27 logs nothing while pruning is off; it logs `[sweep] deleting nodes …` when it is on.
- The data is on a local ext4 disk of the one worker (checked 2026-11-24), so WAL is safe.

## Cluster notes

- **arm64**, Nomad + Docker, distroless image.
- **No SSH access** — Oracle's NSG blocks 22 to the worker. Operate via Nomad UI / runner / `nomad alloc exec`.
- **GitHub Action runner** lives on the same VM; that's the only privileged surface. PAT in env, never in-repo.

## Backlinks

- [[mbp]], [[mac-mini]] — heartbeat / lighthouse clients
- [[../concepts/watchdog]] — interaction with deploy bounces
