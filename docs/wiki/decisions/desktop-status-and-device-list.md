---
type: decision
title: One status per network, every device in one stable list, the lighthouse out of the device lists
status: accepted
last_compiled: 2026-12-08
sources:
  - raw/competitor-ux/2026-12-08-status-and-device-list.md
  - internal/client/peerstate.go
  - internal/client/local_api.go
  - internal/api/renew.go
  - frontend/src/lib/device-order.ts
  - frontend/src/lib/topology-layout.ts
---

# One status per network, every device in one stable list, the lighthouse out of the device lists

**TL;DR.** A network is **Connected** when its certificate is valid and this device reaches the lighthouse. Each device has one of three dots: **Connected** (with "direct" or "relayed"), **Online, not reachable** (the reason on hover and in the log) or **Offline** ("Last seen …"). The lighthouse is not a device: it is in no list and no count. Every list keeps one order (online first, then name), lists the offline devices and can be sorted by any column. Counts like "2 of 3 connected", "N peers" and "agent online" go: the list already says it.

## Context

The user reported, 2026-12-08: the desktop peer list reorders every few seconds; the lighthouse is listed as a peer; the window says "connected" in several places that mean different things (next to the network name, in the footer, "agent online", "N peers"). Causes:

- Nebula's `ListHostmapHosts` ranges a Go map, so every call returns peers in a random order. It fed `/local/peers` and the heartbeat's peer list. Fixed in 071f633 (sorted by address).
- The lighthouse is in the hostmap like any peer, and nothing filtered it: every count included it, so a device alone in its network read "1 peer, direct", and the dashboard's "degraded" (no peers) could never fire.
- `connected` in `/local/status` was `certValid && watcherAlive && (peers > 0 || heartbeat within 3 min)`: a heartbeat (HTTPS to the control plane) alone painted Connected, and the lighthouse alone counted as a peer.

A research pass over Tailscale, ZeroTier, NetBird, Twingate, Cloudflare One, Defguard, Headplane, Netmaker and WireGuard (raw notes, with sources checked: [[../raw/competitor-ux/2026-12-08-status-and-device-list]]) found the barebones pattern: one state per network, per-device state on the device row, the reason on hover, no summary counts.

## Decisions (the user's, 2026-12-08)

1. **Order:** online first, then name, everywhere (agent, desktop, dashboard). Every column sortable: name, IP address, OS, architecture, version, joined, last seen, physical IP. Offline devices are listed.
2. **Connected** = certificate valid and this device reaches its lighthouse. No heartbeat term. Counts exclude the lighthouse.
3. **Device dot:** three states with the actual failure on hover and in the log; nothing more in the row.
4. **Dashboard:** the lighthouse's real state in the network header (it was a constant "online"); the lighthouse leaves the device tables; the topology keeps it as the hub. A device's dot on the dashboard is the device's own report (the browser is not on the network): green, online and reaching its lighthouse; amber, online but not reaching it; grey, offline.
5. **Window:** no tiles and no counts; one line per network.
6. **macOS Dock:** the Dock icon only while the window is open; the setting "Keep hopssh in the Dock" (off).
7. **Windows and Linux:** closing hides to the tray; "Exit hopssh" quits. Windows: a left click on the tray opens the window, a right click the menu. Linux with no tray: closing quits, and the app says why once.
8. **Background mode** has one name: "Keep connected in the background".
9. **Update signing** (the desktop updater's placeholder key): to be investigated before deciding.

Where the research's design differed from these (it would have removed the Dock setting and the tray's About), the user's decision stands.

## How "reaches the lighthouse" is decided

Not from traffic: on a quiet network Nebula may send the lighthouse nothing that it answers. The agent asks it every 15 s (a TCP dial to its address on the agent port; nothing listens there, so a refusal is an answer, as the keepalive already treats it) and also counts packets received from it (patch 34). "Connecting" covers the first 60 s after a connect.

What "Can't reach the lighthouse" means, and what the copy may claim: tunnels that are already direct keep working; new connections and the relay need the lighthouse.

## Device states

- **Connected:** a tunnel from this device, direct or relayed. A live tunnel wins over the server's "offline".
- **Online, not reachable:** the server says online, there is no tunnel, and the agent tried. The agent retries such devices (with backoff, never the lighthouse), so the state means a real attempt failed. Hover: the reason ("Not connected yet", "Last connected 4 min ago").
- **Offline:** the server says offline and there is no tunnel. The row says "Last seen 3 h ago".

A row moves only when its device goes online or offline and stays so for 60 s; a dot changing never moves a row.

## Status

Accepted. Order and offline roster: 071f633; dashboard sort and drill-down without the lighthouse: 74cef7e; topology layout and hub: f8e7fa9. The rest is being built (agent, server and dashboard; then the desktop window; the Dock and tray in a separate change).
