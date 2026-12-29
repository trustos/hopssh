# hopssh — Feature Inventory

*What ships today. No planned features — only what works in the current release.*

---

## Mesh Networking

- **Per-network Nebula overlay** — Each network gets its own Nebula instance with an isolated CA (Curve25519). Networks are cryptographically separated.
- **Persistent lighthouse per network** — Control plane runs an embedded Nebula lighthouse on a dedicated UDP port per network. No customer-hosted infrastructure needed.
- **Persistent relay per network** — Bundled into the lighthouse. Relay is blind (cannot decrypt traffic).
- **Automatic PKI** — CA auto-generated at network creation (10-year validity). Node certificates issued on enrollment.
- **Short-lived certificates** — Node certs expire in 24 hours, auto-renewed by the agent before expiry with jitter.
- **Per-network subnet allocation** — Each network gets a unique /24 subnet. Node IPs allocated via MAX (monotonically increasing).
- **Idle network reaper** — Unused Nebula instances are stopped automatically to conserve resources.
- **Userspace Nebula** — Runs in userspace via gvisor netstack. No kernel TUN device required (optional kernel mode available).
- **Multi-network per agent (v0.10+)** — A single `hop-agent` process joins N networks simultaneously with independent Nebula instances, certs, heartbeats, and split-DNS domains per network. ZeroTier-style "one daemon, many overlays". Cross-network isolation is cryptographic (each network has its own CA). Each enrollment binds Nebula to a unique UDP listen port (4242, 4243, …) so multi-network hosts don't race for the same port.
- **NAT-PMP + UPnP-IGD + PCP port mapping (v0.10.3+/v0.10.4+/v0.10.5+)** — On startup and after a change of network, each enrollment asks the local home router to forward a public UDP port of its own (20000-59999, computed from the node ID) to its Nebula listen port. Tries NAT-PMP (RFC 6886), PCP (RFC 6887), and UPnP-IGD in parallel; first successful response wins. Coverage: NAT-PMP catches Apple-AirPort-style and modern TP-Link/miniupnpd routers; PCP catches newer FiOS-issued and modern Linksys; UPnP catches the much larger pool of consumer routers (Netgear, ASUS, Linksys, Verizon FiOS, ISP-supplied boxes — most home networks deployed since 2005). Combined coverage approaches 100% of consumer routers that allow ANY port-mapping protocol. The resulting `public_ip:public_port` is injected into the lighthouse's `advertise_addrs` (vendor patch 11). Peers — including those behind random-port symmetric CGNAT (cellular) — reach this node directly instead of falling back to relay. Verified end-to-end: cellular-CGNAT MacBook ↔ home-router Mac mini achieves 35-43 ms direct P2P RTT (was 200+ ms via relay).
- **Subnet routes** — An admin approves a node as the gateway of one or more IPv4 networks it is on (its LAN, a cloud VPC) in the dashboard (`PUT /api/networks/{id}/nodes/{nid}/routes`). The node's certificate then carries those networks, its firewall lets the mesh in to them and it masquerades what it forwards; every other node on a kernel TUN (Linux, macOS) routes them through it. Linux and macOS, kernel TUN, IPv4. Decision: `docs/wiki/decisions/subnet-routes.md`.
- **Peer relay (v0.10.5+)** — Designate any node as a relay via the `relay` capability (dashboard toggle: `PUT /api/networks/{id}/nodes/{nid}/capabilities` with `"relay"` in the list). Other agents auto-discover relay-capable peers via the heartbeat response and add them to their `relay.relays` list, so they can use a nearby user-contributed relay (e.g. an EU-based home Mac mini) instead of always going through the central Oracle Cloud lighthouse-relay. Cuts intra-region RTT dramatically and removes the lighthouse as a capacity SPOF. Capability changes take effect on next agent restart or cert renewal (24 h cycle).
- **Birthday-paradox burst-probe primitive (v0.10.5+)** — `internal/burstsock` package implements the simultaneous-burst NAT-traversal technique Tailscale's magicsock uses for the bidirectional symmetric-CGNAT case (both peers cellular). Pool of N source sockets × K candidate destination ports per cycle gives ~63 % collision probability at N=K=256 (sqrt(65536)) per the birthday paradox. Pacing-aware to stay under typical 100 pps carrier rate-limits. Ships as a building block; full Nebula handshake-manager integration (lighthouse-coordinated burst trigger via a new proto message) deferred to a later release that needs a Nebula vendor patch.
- **Persistent peer-endpoint cache (v0.10.20, Phase A1)** — Each enrollment writes the most recent peer endpoints learned via heartbeat to disk (`<configDir>/<instance>/peers.json`, schema v1, 24 h TTL, atomic write). Loaded at agent startup BEFORE the first handshake fires, so the first attempt goes direct instead of racing relay-vs-direct. Eliminated the cellular cold-start `s05` cwnd collapse (pre-A1: 87.6 → 22.0 → 26.1 → 51.6 Mb/s; post-A1: 40-50 Mb/s flat). Combined with a 1-byte UDP-hello probe (Phase A2) that opens cellular CGNAT outbound flow + populates kernel ARP/route cache.
- **Per-peer EWMA RTT observability (v0.10.21, Phase B-lite)** — `cmd/agent/path_quality.go` probes each direct peer's mesh listener (TCP-connect to `:41820`) every 10 s and tracks an exponentially-weighted moving average (α=0.3). Surfaces in `PeerDetail.RTTms` via the existing heartbeat → server → dashboard pipeline. Logs a single warning when 3 consecutive samples land >50 ms above the EWMA baseline. Pure observability — no auto-swap of `CurrentRemote`. Cost: one TCP-SYN per direct peer per 10 s.
- **HTTPS-distributed peer endpoints (v0.10.22, Phase G)** — Agent reports its own observed reachable endpoints (NAT-PMP public + physical-egress-interface IP paired with listen port) in every heartbeat POST. Server caches per-node with 15-min TTL and merges them into `peerEndpoints` responses to OTHER agents. Independent of UDP-to-lighthouse propagation — works even when carrier blocks UDP entirely. Closes the "cellular peer goes silent at idle" gap. Verified by `scripts/cellular_idle_test.sh`: 17 endpoint pushes during 17-min idle window; mesh recovers without manual restart. Restricted to physical-egress interface in v0.10.25 to avoid advertising overlay/VPN-tap addresses (ZeroTier, Tailscale, Cloudflare WARP).
- **Cert-renewal lifecycle hardening (v0.10.26)** — `reloadNebula` restructured to try-then-swap (only kill watcher + old svc AFTER new svc starts successfully) plus retry-with-backoff goroutine (5 s → 30 m × 4 cap, max 10 attempts) so transient failures self-recover without operator intervention. `watchNetworkChanges` gained `defer recover()`, startup log, and periodic alive log every ~16 min for fast post-deploy verification. Boot-time duplicate-listen-port self-heal added (`HealDuplicateListenPorts`) so any future regression OR manual edit producing duplicates recovers on next process start. See `docs/sleep-wake-plan.md` for full diagnosis of the cascading bug this addressed.

## Node Enrollment

- **Device flow (RFC 8628)** — Agent requests a device code, user authorizes in the browser by entering the code and selecting a network. Safest option: no token touches the device.
- **Token-based** — Admin generates a one-time enrollment token (10-minute TTL) from the dashboard. Agent consumes it to join.
- **Bundle-based (offline)** — Admin pre-generates a tarball with CA cert, node cert, key, and config. Single-use download token, 15-minute expiry. For air-gapped environments.
- **Client join** — Authenticated user enrolls their own device (laptop/phone) into a network directly from the API.

## Web Terminal

- **Browser-based PTY** — Full interactive terminal session via WebSocket. xterm-256color, resize support, binary control frames.
- **Through the mesh** — Browser connects to the control plane over HTTPS, control plane reaches the agent through the Nebula mesh. End-to-end encrypted.
- **Per-node capability toggle** — Terminal access can be enabled/disabled per node from the dashboard.
- **Audit logged** — Every shell connection is recorded in the audit log with user, node, and timestamp.

## Port Forwarding & HTTP Proxy

- **TCP port forwarding** — Start a local TCP listener that tunnels through the mesh to a remote node port. Tracks active connections.
- **Browser HTTP proxy** — Access any web service running on a mesh node directly from the dashboard. No VPN client needed.
- **WebSocket proxy support** — Proxied connections support WebSocket upgrade for real-time apps.
- **Service Worker URL rewriting** — Proxy injects a Service Worker to rewrite URLs and force credentials for proxied web apps.
- **Per-node capability toggle** — Port forwarding and proxy can be enabled/disabled per node.

## Node Management

- **Health checks** — Agent reports hostname, OS, architecture, and uptime. Control plane tracks online/offline status via heartbeats (every 60 s by default, plus out-of-cycle on detected wake/addr-change).
- **Node rename** — Rename a node from the dashboard. DNS records update automatically.
- **Node delete** — Remove a node and its certificates.
- **Capability control** — Toggle terminal, health, and forward capabilities per node from the dashboard.
- **Connection type per node** — Colored badge (P2P / Mixed / Relayed) next to each node's status. Agent reports peer counts (direct vs relay-routed) via heartbeat; server derives the `connectivity` string. Tooltip shows counts + "reported X min ago." Counts dedupe by peer mesh IP and prefer the *direct* path when both direct and relay sessions coexist (v0.10.6+) so transient mid-transition states don't render as permanent "Mixed".
- **Real-time status** — Node online/offline transitions pushed via WebSocket. Dashboard also derives offline status client-side from `lastSeenAt + 180 s` stale threshold — an open tab flips a node to "offline" within <1 s of the threshold crossing without waiting for the next poll.
- **Proxy traffic = liveness** — Successful shell / exec / port-forward / HTTP-proxy interactions refresh the node's `last_seen_at` (30 s per-node throttle). A node whose outbound heartbeat is broken stays marked online as long as user traffic reaches it.
- **Offline UI cues** — Terminal pane shows a red banner + tab dot when its session's node is offline OR the WebSocket is reconnecting/failed. Port-forward rows show a "node offline" pill + muted styling when the target is stale.
- **Node type** — Unified model. All nodes are equal — no server/client distinction. Capabilities determine what each node can do.

## DNS

- **Auto-generated hostnames** — Every node gets `{hostname}.{domain}` resolving to its Nebula IP. Updated on rename.
- **Custom DNS records** — Create arbitrary `{name}.{domain}` → IP mappings per network from the dashboard.
- **User-defined domains** — Each network chooses its own domain (`.hop`, `.prod`, `.lab`, `.zero`, etc.).
- **Per-network DNS server** — Dedicated DNS resolver per network, bound on its own port.

## Teams & Sharing

- **Network sharing** — Share a network with other users. Shared users see the network in their dashboard.
- **Role-based access** — Two roles: `admin` (full control) and `member` (view + use). Network creators are admins.
- **Invite links** — Admins generate invite codes with configurable max uses, expiry, and role assignment.
- **Accept invite page** — Public page showing network name, role, and expiry. Requires authentication to accept.
- **Member management** — Admins can list and remove members from a network.

## Audit Logging

- **Tracked actions** — Registration, login, shell connect, command execution, port-forward start, node delete, and other security-significant operations.
- **Enriched entries** — Each entry includes user name/email, node hostname, network endpoint, and action details.
- **Per-user audit log** — View all your actions across all networks.
- **Per-network audit log** — Admins see all member actions within a network.
- **Batched writes** — Audit log writes are batched to reduce SQLite contention under load.

## Authentication & Security

- **Email/password registration** — Bcrypt hashed (min 8, max 72 characters).
- **Session-based auth** — 64-char hex tokens (crypto/rand), 30-day TTL, HttpOnly cookies with Secure flag.
- **Bearer token auth** — Agents authenticate with encrypted tokens verified via constant-time comparison.
- **Rate limiting** — Public endpoints limited to 10 req/min with 20-burst.
- **CORS** — Same-origin default, configurable via `--allowed-origins`.
- **WebSocket origin validation** — Same-origin check with explicit allowlist.
- **AES-256-GCM encryption at rest** — Agent tokens and sensitive data encrypted in the database.
- **No stored SSH keys** — Control plane never holds SSH keys, cloud credentials, or server passwords.
- **HTTPS enforcement** — Bundle downloads refuse plain HTTP. Secure cookies when behind HTTPS.
- **Enrollment token security** — SHA-256 hashed at rest, single-use, 10-minute TTL, consumed atomically.

## Agent (`hop-agent`)

- **`enroll`** — Join a network (4 modes: device flow, token, stdin, bundle). Flags: `--endpoint`, `--name`, `--tun-mode`, `--no-service`, `--force`, `--config-dir`. Can be run multiple times to join additional networks; rejects same-network duplicates by `(endpoint, CA fingerprint)`.
- **`serve`** — Run the agent service. Loops over all enrollments; one Nebula instance per network bound to its own mesh listener on port 41820.
- **`leave`** — Remove one enrollment (`--network <name>`). Cleans up the subdir, platform DNS registration, and registry entry; restarts the service if other enrollments remain.
- **`install`** — Install as a system service (systemd on Linux, launchd on macOS, Windows SCM on Windows — LocalSystem with auto-restart). Idempotent: re-running restarts the existing service. On macOS it also writes a newsyslog rule for the system service's log (`/etc/newsyslog.d/com.hopssh.agent.conf`: 50 MB, 3 old files kept), unless the log has one already; an updated agent writes it when it starts.
- **`uninstall`** — Remove the system service, and on macOS the log rotation rule if hop-agent wrote it.
- **`status`** — List all enrollments with Nebula IP, cert expiry, groups, endpoint, node ID, TUN mode. Optional `--network <name>` filter.
- **`info`** — Show hostname, DNS name, OS/arch, node ID, endpoint, config location.
- **`update`** — Check for and install updates (from GitHub releases or control plane).
- **`restart`** — Restart the agent service.
- **`stop`** — Stop the agent service.
- **`version`** — Show version and build info.
- **`help`** — Show help.
- **Per-enrollment config layout** — `<configDir>/<enrollment-name>/` holds each membership's cert, key, token, Nebula yaml, DNS config. Top-level `enrollments.json` indexes them. Pre-v0.10 flat layouts auto-migrate on first launch.
- **Non-root support** — Runs in user-level config with userspace TUN mode. No root required.
- **Platform DNS configuration** — Auto-configures split DNS per network: one `/etc/resolver/<domain>` file per domain on macOS; per-link DNS on each instance's Nebula interface (`hop-<name>`) on Linux, with a merged `/etc/systemd/resolved.conf.d/hopssh.conf` fallback; one loopback DNS proxy per enrollment on Windows (`127.53.0.1`, `127.53.0.2`, …) with one NRPT rule per domain.

## Server (`hop-server`)

- **Single binary** — API, web UI, SQLite, lighthouse, relay, and DNS all in one process.
- **Embedded web UI** — Svelte 5 SPA built into the Go binary. No separate frontend server.
- **SQLite database** — Pure Go (no CGO), WAL mode, lock retry with escalating backoff. 20 read connections, 1 write connection.
- **Flags** — `--addr`, `--data`, `--endpoint`, `--lighthouse-host`, `--trusted-proxy`, `--allowed-origins`, `--heartbeat-next`.
- **Environment variables** — `HOPSSH_ADDR`, `HOPSSH_DATA`, `HOPSSH_ENDPOINT`, `HOPSSH_LIGHTHOUSE_HOST`, `HOPSSH_TRUSTED_PROXY`, `HOPSSH_ALLOWED_ORIGINS`, `HOPSSH_ENCRYPTION_KEY`, `HOPSSH_HEARTBEAT_NEXT`.
- **Heartbeat interval** — `--heartbeat-next` (env `HOPSSH_HEARTBEAT_NEXT`): the seconds between a device's heartbeats, from 5 to 75; unset or empty is 60, the default. Below 60 each device beats more often, and the server's per-IP limit for agents (600 a minute, shared with certificate renewals) caps how many agents behind one address it serves; the server logs a warning at start. An invalid value stops the server.
- **Refused devices in the log** — A refused heartbeat or renewal is logged with the start of the node ID, the caller's address and the reason (`no token`, `unknown node`, `wrong token`): `[heartbeat] refused: node 3f2b8c1e from 203.0.113.5: unknown node`. At most one line per node in 10 minutes, and at most 100 lines in all, 20 for one address; a later line says how many were left out.
- **`install`** — Install as a system service (systemd/launchd).
- **`uninstall`** — Remove the system service.
- **`update`** — Self-update from GitHub releases.
- **`healthz`** — Health probe (exits 0 if running, 1 if down). Used by container orchestrators.

## Desktop Client (macOS)

- **Tauri 2 menubar app (v0.10.38+)** — Native macOS app bundling the existing `hop-agent` binary as a sidecar. Pure menubar UX: left and right click both open the tray menu (`show_menu_on_left_click(true)`), window appears on `.app` launch and on Dock-icon click via `RunEvent::Reopen`. Tray icon swaps between connected (filled dots + lines), relay (mixed), and disconnected (hollow rings) — pure template-mode rendering, auto-flips for dark/light menubar. Tray menu: Show hopssh / Add a network / Check for updates / About / Quit.
- **Onboarding & enrollment** — Device-flow enrollment with pre-filled endpoint URL, progress ladder, and port-conflict detection. Live runtime add/remove of mesh instances (no agent restart) backed by `/local/connect` + `/local/disconnect` (v0.10.34).
- **"Keep connected in the background" toggle** — Settings toggle silently converts between user-mode bundled agent (gvisor netstack, no admin prompt) and LaunchDaemon system-mode agent (kernel utun, root). Behind the scenes: `--migrate-from` subcommand atomically relocates `enrollments.json` + per-enrollment subdirs from user configDir to `/etc/hop-agent`; the LaunchDaemon spawns a system agent that mirrors `system-local-api-{token,port}` files to the user's home (mode 0600/0644) so the `.app` can attach without root. ONE `osascript with administrator privileges` prompt per direction. Auto-detects the upgrade and reports runtime TUN mode in `/local/status` (commit 286356e).
- **System-mode upsell CTA** — Non-blocking card surfaces in the connected view when bundled-mode users have ≥1 active network; explains the limitation (`ping` / `ssh` from Terminal don't reach mesh IPs without system-mode) and the value prop. Dismissible for 7 days; self-hides on enable. Mirrors the Onboarding-time post-enrollment prompt for users who declined initially.
- **Per-peer enrichment** — Peers list shows each peer's hostname as the primary label (mesh IP secondary), and renders auto-generated DNS hostnames + custom DNS records. The agent caches name + DNS data from heartbeat responses and serves it via `/local/peers`; the dashboard already had this through the control plane (commit 1892725).
- **Settings → Danger zone** — Three-tier destructive flow: Sign out of all networks (reversible) / Reset hopssh (purge configs, keep binary) / Uninstall hopssh (purge + remove binary). Each row two-stage confirm. ONE admin prompt per destructive action; logs preserved by default.
- **Manual "Check for updates"** — Settings panel with current-version display + manual update check against `hopssh.com/version`. Tray menu also exposes "Check for updates…" which routes to Settings with auto-fire on mount.
- **Stuck-data-plane watchdog UI** — Banner appears when peers go silent for ≥3 cycles (~4.5 min); auto-recovery restarts the Nebula instance and writes a forensic goroutine dump to `<configDir>/<name>/stuck-state-<timestamp>.txt`. Banner clears when health is restored (commit 01812f3).
- **Agent attached via local API** — Bundled child writes `LOCAL_API host=… port=… token=…` on stdout; system mode mirrors token + port files to the user's home dir. JS layer caches the endpoint and invalidates on `agent-ready` Tauri event (Phase D fix in c2e566f).
- **"Hide hopssh from the Dock" toggle (Phase N)** — Settings → Preferences toggle that flips the macOS activation policy between `.regular` (default — Dock icon, Cmd-Tab entry, full app behavior) and `.accessory` (menubar-only — no Dock icon, hidden from Cmd-Tab, NSStatusItem still rendered). Persisted to `~/Library/Application Support/hopssh/desktop-prefs.json`. Demotion fires on `WindowEvent::CloseRequested` (so the user finishes their current interaction before the Dock icon disappears); restoration fires on `RunEvent::Reopen` (Dock-click while running) and `show_main_window` (tray "Show hopssh" menu item). Apple HIG explicitly endorses this for VPN/network utilities; the runtime-toggle pattern matches Slack, 1Password 7, and Hammerspoon.
- **Clipboard sync (Phase L)** — Per-(device, network) opt-in via Settings → Networks → "Clipboard sync". Off by default. The agent POSTs each fresh text clip to `/api/clipboard/announce` and polls `/api/clipboard/poll` every 2s for clips from other peers in the same network. Text only, 256 KB cap, 120s server-side TTL, in memory only (the control plane can read the text for those 120 s). Hash-based loop break + 1.5s suppression window prevents the receive→write→watch→rebroadcast loop. Per platform, as built:
  - **macOS** (no cgo needed): expected to work in the user's session. The tests run there, and a user's own `hop-agent` is expected to as well; the bundled agent is not run yet. It reads the clipboard with `/usr/bin/pbpaste` once a second and writes with `pbcopy`. The reads are shared, so the agent starts one short process a second however many networks watch; the library it replaces read a change counter in-process, which cost far less. A copy of the same text twice in a row is sent once. Rich text is not synced: a clip that starts with an RTF or PostScript header is neither sent nor written, and a pasteboard with rich text and no plain text sends nothing (`pbpaste` returns the rich text then). Not verified: the system-mode LaunchDaemon (root) reaching the logged-in user's clipboard; the agent logs that it runs as root.
  - **Windows**: no board, so the sync is off in every Windows build. The `golang.design/x/clipboard` board was taken out: nothing filters password-manager copies on Windows, and the board has not run on a Windows machine. A Windows board comes back only with a filter for those copies and a run on Windows.
  - **Linux and other systems**: no clipboard sync. The agent logs "unsupported without a display tool" and runs nothing; X11 and Wayland are not wired in, so headless servers stay off.
  - **Password-manager copies are not filtered** on macOS, the only platform with a board. Password managers that mark a concealed copy (the `org.nspasteboard.ConcealedType` type) are not checked for it; the agent sends that copy like any other text. Keep the sync off on a device where those copies must not leave it.
- **UI honesty + watchdog (Phase P, v0.10.79)** — `enrollmentStatus.Connected` derived from `certValid && (peers > 0 || recentHeartbeat)` instead of the prior `ctrl != nil`. Renewal-goroutine silent-death watchdog stamps `lastRenewalActivityAt` at every observable point and writes a forensic dump if silent past `renewCertDuration / 4`.
- **Sleep-wake survival (Phase S, v0.10.82)** — Cert renewal loop uses `time.NewTicker(60s)` re-reading wall-clock NotAfter on every tick instead of `time.After(longSleep)`. Survives macOS Clamshell-Sleep / DarkWake cycles where Go's monotonic clock freezes. Tested via SIGSTOP/SIGCONT sub-process pattern.
- **Nodes table polish (Phase T, v0.10.83)** — Dashboard's Nodes table gets per-column toggles (show/hide OS / Client / RTT / etc), and the "Handshake" column (always-blank for Nebula's vendored runtime) is replaced with the agent-measured EWMA RTT.
- **Member-role enrollment fix (Phase V, v0.10.85)** — Member users (non-admin) can now enroll devices into networks they've been invited to. Pre-fix: `POST /api/device/authorize` returned HTTP 404 because `CanAccessNetwork` was owner-only.
- **State-endpoint TCP probe (Phase X, v0.10.89)** — Desktop client validates the cached system-mode endpoint via 200ms TCP probe before reuse. Recovers automatically from `launchctl kickstart` / dev-deploy / daemon flap that rotates the loopback port + token. SSE-failure path proactively triggers `retry_attach_system_agent` so the .app self-heals in ~5s without user action.
- **Autostart on macOS login (Phase Y, v0.10.90)** — `tauri-plugin-autostart` writes `~/Library/LaunchAgents/com.hopssh.desktop.plist` with `--start-minimized`. Settings → Preferences toggle "Open hopssh on login". First system-mode opt-in flips this ON automatically (with `start_at_login_explicit` sentinel preserving subsequent user overrides).
- **System-mode chown self-heal (Phase Z, v0.10.91)** — System-mode mirror files at `~/Library/Application Support/hopssh/system-local-api-{port,token}` are re-chowned every 30s via `runMirrorChownSelfHeal` if they end up root-owned (boot-before-login race where `/dev/console` is root-owned). The .app reads them via the user; this self-heal makes the boot-time race structurally recoverable.
- **Uninstall hygiene (Phase AA, v0.10.92)** — Settings → Danger zone → Uninstall now also removes the Phase Y autostart LaunchAgent + flushes SystemUIServer + ControlCenter to clear NSStatusItem ghosts. `tauri-plugin-autostart::disable()` is called BEFORE the privileged uninstall script (so launchd unloads the plist before the file is deleted).
- **UX copy audit (Phase BB, v0.10.93)** — 28 protocol-jargon strings rewritten across Settings/Onboarding/Connected/Disconnected.svelte. "mesh"→"network", "data-plane"→"connection", "hop-agent"→"command-line tool". "Hide hopssh from the Dock" → affirmative "Show hopssh in Dock" (Apple HIG; Slack/1Password/Discord pattern), with the UI inverting the underlying `hide_from_dock` pref via a `showInDock` `$derived`. Tripwire test source-scans every Svelte file's body for forbidden tokens.
- **`/version` names releases that can be installed (after v0.11.34)** — `version` is the newest release whose binaries and `SHA256SUMS` are all up (what `hop-agent update` and `hop-server update` install, never older than the running binary); `desktop`, per platform of the app (`macos-aarch64`, `windows-x86_64`, `linux-aarch64`, …), the newest release with every installer for it (on a Mac what Install gets; elsewhere what `/download` offers), which is what each app's update check reads; `current` the control plane's own version, which the dashboard shows. From Phase CC (v0.10.95) to v0.11.34 it reported `max(current, GitHub's latest)`, which named releases whose binaries were not up yet.
- **Watcher-watchdog (Phase DD, v0.10.96)** — Third independent watchdog in the agent (alongside renewal + data-plane). `runWatcherWatchdog` stamps `lastWatcherActivityAt` at the top of every `watchNetworkChanges` tick body; fires CRITICAL + forensic dump + `restartFn` after 3 min of silence. Catches vendor-Nebula deadlocks in `RebindUDPServer` / `CloseAllTunnels` (`defer recover()` only catches panics, not deadlocks). Hard 5s timeouts wrap the two vendor calls so the watcher self-recovers without needing the watchdog to fire in the common case.
- **Polish bundle (Phase EE, v0.10.97)** — `desktop-prefs.json` corruption logging (was silently eating JSON parse failures); device-identity hostname affordance in Connected hero (via new `LocalStatus.Hostname` field); disabled-button tooltips on the connect/disconnect button; onboarding error specificity (no more generic "Couldn't connect" fallback when agent provides a real reason); post-uninstall blocking view + 5s auto-quit countdown.
- **Activity tab (Phase FF, v0.10.98)** — New top-level Activity tab in the desktop client surfaces the buffered SSE event stream (capped at 200) with filters: All / Connection / Networks / Recovery. Severity dots (info/warn/error) for at-a-glance scan; plain-English summaries; footer points to Settings → About → View agent logs for forensic depth.
- **Diagnostics tools (Phase GG, v0.10.99)** — Settings → About gets two new buttons. "View agent logs" opens Console.app pointing at `/var/log/hop-agent.log` (system mode) or just opens Console.app (bundled mode). "Copy diagnostic info" formats version + commit + os/arch + hostname + per-enrollment summary into a paste-friendly plain-text block on the clipboard for support tickets.
- **DNS records read-only view (Phase HH, v0.11.0)** — New "DNS records" section in Connected.svelte flattens `peer.dnsHostname` + `peer.customDnsNames` (already in agent's heartbeat-fed peer data) into a sorted list with "custom" badges. Read-only — "Manage in dashboard ↗" link bridges to the web UI for create/delete (write needs server-side admin auth refactor).
- **In-app Terminal via dashboard webview (Phase II.3, v0.11.3)** — Per-peer "Terminal" button opens the dashboard's xterm.js terminal page (`/terminal/{networkId}/{nodeId}?h=<hostname>`) in a NEW Tauri webview window. Cookie storage shared across Tauri webviews — first open prompts dashboard login; subsequent opens reuse the persisted session. New Tauri command `open_terminal_webview` (cross-platform, UUID-shape input validation, dedup by label per peer). Server-side change: heartbeat response now carries top-level `networkId` + per-peer `nodeId` (both `omitempty`, backwards-compatible).
- **Lighthouse special-case + OS icons (Phase II.2 → II.4, v0.11.2 → v0.11.4)** — Peers list visually identifies infrastructure (lighthouse) vs operable peer machines. Lighthouse rows show the label "Lighthouse" + no Terminal button (no shell to attach to). Each peer row shows an OS brand-mark icon (Apple / Tux silhouette / Windows panes) with hover tooltip showing the OS name. Dashboard uses shadcn Tooltip primitive (already-installed: bits-ui + lucide-svelte + the existing tooltip component). Desktop client uses the same SVG paths inlined with native HTML `title=` attribute (no shadcn dep on the desktop side). Saves ~30-33px column width per row vs the prior text labels; matches the device-list pattern of Tailscale / Slack / 1Password.

## Server (`hop-server`)

- **Single binary** — API, web UI, SQLite, lighthouse, relay, and DNS all in one process.
- **Embedded web UI** — Svelte 5 SPA built into the Go binary. No separate frontend server.
- **SQLite database** — Pure Go (no CGO), WAL mode, lock retry with escalating backoff. 20 read connections, 1 write connection.
- **Flags** — `--addr`, `--data`, `--endpoint`, `--lighthouse-host`, `--trusted-proxy`, `--allowed-origins`, `--heartbeat-next`.
- **Environment variables** — `HOPSSH_ADDR`, `HOPSSH_DATA`, `HOPSSH_ENDPOINT`, `HOPSSH_LIGHTHOUSE_HOST`, `HOPSSH_TRUSTED_PROXY`, `HOPSSH_ALLOWED_ORIGINS`, `HOPSSH_ENCRYPTION_KEY`, `HOPSSH_NODE_PRUNE_AGE_HOURS` (delete nodes that have been offline this long; default: keep them), `HOPSSH_HEARTBEAT_NEXT`.
- **Heartbeat interval** — `--heartbeat-next` (env `HOPSSH_HEARTBEAT_NEXT`): the seconds between a device's heartbeats, from 5 to 75; unset or empty is 60, the default. Below 60 each device beats more often, and the server's per-IP limit for agents (600 a minute, shared with certificate renewals) caps how many agents behind one address it serves; the server logs a warning at start. An invalid value stops the server.
- **`install`** — Install as a system service (systemd/launchd).
- **`uninstall`** — Remove the system service.
- **`update`** — Self-update from GitHub releases.
- **`healthz`** — Health probe (exits 0 if running, 1 if down). Used by container orchestrators.

## Distribution & Updates

- **Dynamic install script** — `GET /install.sh` serves a shell script with the control plane endpoint pre-baked. It checks every download against the release's `SHA256SUMS` and installs nothing that does not match; `--version vX.Y.Z` installs that release (`/download/…?version=vX.Y.Z`).
- **Windows one-liner** — `irm <endpoint>/install.ps1 | iex` (PowerShell as Administrator) picks the x64 or ARM64 build, checks it against `SHA256SUMS`, installs it into `Program Files\hopssh`, adds it to the PATH and restarts a running service of that file. `hop-agent uninstall --remove-binary` takes the PATH entry out again.
- **Curl-pipeable macOS desktop installer** — `curl https://hopssh.com/install-mac.sh | bash` installs the Tauri `.app` from a `curl`-fetched DMG. Bypasses macOS Sequoia/Tahoe Gatekeeper because curl-downloaded files have no `com.apple.quarantine` xattr (only browsers attach it). Apple Silicon only. Checks the DMG against its published `hopssh-macos-aarch64.dmg.sha256` before mounting it, installs via `ditto --noextattr` (strips any xattrs), strips quarantine defensively. On reinstall, also flushes `SystemUIServer` + `ControlCenter` to clear NSStatusItem ghosts left by the prior process's tray icon (commit 9be6929).
- **DMG fallback installer** — `appdmg`-built DMG with green-arrow background and "Drag to Applications" hint. Exposed at `/download/desktop/hopssh-macos-aarch64.dmg`. Manual unblock paths documented at `/download` (Terminal `xattr -cr`, System Settings → "Open Anyway", right-click → Open for older macOS).
- **`/download` page** — Tabs ("Recommended (one command)" / "Manual (download DMG)") with copy-to-clipboard, arch-specific buttons, and three labeled unblock paths with Sequoia/Tahoe applicability notes (commit 459aa9f).
- **Self-update** — Both agent and server can update themselves. Downloads from GitHub or control plane, verifies SHA256. Manual "Check for updates" surface in the Tauri desktop client (Settings + tray menu).
- **Cross-platform releases** — GitHub Actions builds for Linux (amd64, arm64), macOS (amd64, arm64), Windows (amd64, arm64). Desktop `.app` built by `release-desktop.yml` with both ad-hoc-signed (default) and signed+notarized paths (activates when 5 Apple Developer secrets are populated — see `clients/desktop/SIGNING.md`).
- **GitHub Releases** — Version endpoint (`GET /version`) and download redirects (`GET /download/{binary}`), each to the newest release that has the file. GitHub's latest release, which the installs without a control plane use, moves only once a release's Go files are all up (`scripts/release-mark-latest.sh`).
- **SHA256 checksums** — Published with every release for verification.

## Deployment

- **Docker** — Multi-stage distroless build (gcr.io/distroless/base-debian12:nonroot). Multi-arch (linux/amd64, linux/arm64).
- **Docker Compose** — Local dev setup with mapped ports and volume mount.
- **systemd** — Unit file generation for Linux (agent and server).
- **launchd** — Plist generation for macOS (agent and server).
- **Windows service (SCM)** — `hop-agent install` on Windows registers as a proper Service Control Manager service (LocalSystem, auto-restart recovery, auto-start at boot). Graceful shutdown wired through Stop/Shutdown control codes; logs written to `%ProgramData%\hopssh\hop-agent.log`. Self-update uses rename-swap to replace the running .exe + `sc.exe stop/start` to apply.
- **Non-root agent** — Userspace TUN mode, user-level config directory.
- **Container health check** — `hop-server healthz` every 10 seconds.
- **Port ranges** — TCP 9473 (API/web), UDP 42001-42100 (Nebula per network), UDP 15300-15400 (DNS per network).

## Real-time Events & Activity Log

- **WebSocket event stream** — Per-network WebSocket endpoint pushes events as they happen.
- **Event types** — `node.enrolled`, `node.status`, `node.renamed`, `node.deleted`, `node.capabilities`, `dns.changed`, `member.changed`.
- **Dashboard integration** — Frontend receives events and updates the UI in real-time without polling.
- **Persistent activity log** (v0.9.14) — Every event is also persisted to the `network_events` table so the Activity tab survives page refresh and supports post-hoc debugging. `GET /api/networks/{id}/events/history?since=&type=&limit=` returns latest-first with time-range, type, and pagination (`Load older` cursor).
- **Transition-only `node.status` persistence** — A 30 s background sweeper flips stale → offline and logs exactly one transition event; heartbeats do NOT generate one row per beat. Write rate stays flat regardless of fleet size.
- **Activity tab UI** — shadcn `ui/table/*` + TanStack data-table with sortable columns, type filter pills (All / Status / Enrollment / DNS / Members / Rename / Capability / Delete), free-text search, and time range (24 h / 7 d / 30 d / all).

## Network Visibility

- **Per-node P2P / relay badge** (v0.9.10) — Colored badge per node (Direct / Mixed / Relayed / Idle) derived from agent-reported peer counts in the heartbeat. #1 cross-competitor pain — no competitor surfaces this in the dashboard.
- **Per-peer drill-down** (v0.9.13) — Click a node row to expand an inline table showing every peer with its own direct/relayed classification, mesh IP, and remote address. Asymmetric views (A says direct, B says relayed) render as two rows — genuine diagnostic signal for one-sided hole-punch.
- **Network topology diagram** (v0.9.13, v0.9.14 fixes) — cytoscape + fcose force-directed graph. Nodes colored by status; edges colored by reported connection type. Lighthouses distinguished as diamonds. Pan / zoom / dragged positions preserved across live updates; Recenter button snaps back to fit-all.

## Dashboard Freshness

- **60 s heartbeat + 180 s stale threshold** (v0.9.11) — node flips online / offline within 3 min of a real state change. Wake events on the agent fire a single out-of-cycle heartbeat so dashboards see wake-from-sleep transitions in <5 s.
- **Client-side offline derivation** (v0.9.12) — dashboard derives effective status from `lastSeenAt + 180 s`, so an already-open tab flips a node to "offline" ≤1 s after the threshold crosses without waiting for polling.
- **Proxy traffic as liveness signal** (v0.9.12) — every successful shell / exec / port-forward / health proxy round-trip refreshes `last_seen_at` (throttled 30 s per node). Covers the case where the agent is serving mesh traffic but its heartbeat channel is broken.
- **Responsive tables** (v0.9.14) — Nodes, Peers, DNS, Members, Audit, and Activity tables all use shadcn primitives with breakpoint-driven column hiding (no horizontal scroll at any viewport width).
- **Version visibility** (v0.9.15) — Control plane version shown in the sidebar footer (fetched from `GET /version`); each node's self-reported `hop-agent` version shown in the Nodes table Version column. Drift between control plane and agent is highlighted in amber — makes it obvious when a rollout hasn't propagated or a self-update is stuck.

## Performance & Optimization

- **macOS batch UDP syscalls (`sendmsg_x`/`recvmsg_x`)** — pure Go, no CGO. Batches 32-128 packets per syscall on macOS via private XNU syscalls. Tunnel efficiency 17% → 35-53% of raw WiFi. No other VPN uses these. (Vendor patches 04-08.)
- **macOS TUN batch reads** — `recvmsg_x` on the `utun` device for inbound batching. Companion to batch UDP. (Vendor patch 06.)
- **macOS control-lane priority queue** — 2-lane send queue: Nebula control packets (handshake, lighthouse, test, close) ahead of data. Preserves within-flow ordering for data. (Vendor patches 09-10.)
- **TUN read buffer caching (macOS)** — eliminates per-packet `make([]byte, len+4)` allocation (~9KB/packet). (Vendor patch 03.)
- **AES-GCM cipher default** — exploits Apple Silicon / x86 AES-NI hardware instructions (single-cycle). Faster than ChaCha20-Poly1305 on modern hardware.
- **Tunnel pre-warming** — agent blocks on startup until all peer Noise handshakes complete, ensuring tunnels are ready on first connection.
- **GOGC=400** — reduces Go GC pause frequency 4×, eliminates 100ms latency spikes from garbage collection.
- **pprof endpoint** — built-in CPU/memory profiling at `/debug/pprof/*` behind bearer token auth.

## API

- **REST API** — Full CRUD for networks, nodes, DNS records, members, invites, port forwards, and audit logs.
- **Swagger documentation** — OpenAPI spec served at `/swagger/*`.
- **Heartbeat batching** — Agent heartbeats are batched to reduce database write contention at scale.
- **Audit log batching** — Audit writes are batched for the same reason.
- **MaxBytesReader** — All request bodies are size-limited (1 MB default).

## CI/CD

- **GitHub Actions CI** — Build, vet, test on every push and PR.
- **Cross-compilation** — Linux amd64 + arm64 builds as CI artifacts.
- **Patch verification** — CI checks if the Nebula vendor patch is still needed.
- **Release automation** — Tag-triggered workflow: build 6 platform binaries + multi-arch Docker image + GitHub Release with checksums.
- **Makefile** — `setup`, `build`, `build-all`, `build-linux`, `frontend`, `vet`, `test`, `release`, `patch-vendor`.
