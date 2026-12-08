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
9. **Update signing** (the desktop updater's placeholder key): to be investigated before deciding. *Decided and built 2026-12-08: [[update-signing]].*

Where the research's design differed from these (it would have removed the Dock setting and the tray's About), the user's decision stands.

## How "reaches the lighthouse" is decided

Not from traffic alone: on a quiet network Nebula may send the lighthouse nothing that it answers. The agent's reach loop (`internal/client/reach.go`, every 2 s) counts what arrives from the lighthouse (patch 34; a new tunnel to it counts too); after 10 s of quiet it asks with Nebula's own test packet, which the lighthouse answers. Nothing heard for 30 s: "can't reach the lighthouse". "Connecting" covers the first 60 s after a connect. The heartbeat carries the state and how long it has lasted, in seconds by the device's wall clock (`lighthouse: {state, for}`), never a time on the device's clock: a device whose clock is wrong would date it wrongly. The server dates it on its own clock (now minus `for`, at most 30 days) and keeps it with the peer counts (migration 015); a field of the wrong type is no report and the heartbeat is still stored. A renewal or a proxy request does not erase a heartbeat waiting to be written (`RecordLiveness`). The dashboard's dot is amber only on a fresh report (2 min) that says unreachable; the page applies the same two minutes, so a tab left open turns an old amber to green.

The dashboard's network header says what the server knows of the lighthouse: failed to start (with the reason), starting, idle (it starts when a device checks in), running, or running but no online device reaches it (then check its UDP port).

What "Can't reach the lighthouse" means, and what the copy may claim: tunnels that are already direct keep working; new connections and the relay need the lighthouse.

## Device states

- **Connected:** a tunnel from this device, direct or relayed. A live tunnel wins over the server's "offline".
- **Online, not reachable:** the server says online, there is no tunnel, and the agent tried. The agent retries such devices (with backoff, never the lighthouse), so the state means a real attempt failed. Hover: the reason ("Not connected yet", "Last connected 4 min ago").
- **Offline:** the server says offline and there is no tunnel. The row says "Last seen 3 h ago".

The desktop list comes from the agent's `/local/peers` `devices`; the server's times in it (last seen, joined) are converted to this device's clock with the offset from the heartbeat answer's Date header, so "last seen 3 h ago" is right on a device whose clock is off. The physical IP (where the device last checked in from) comes with them.

On the dashboard, "Hide offline" hides by the page's own dot, which turns grey up to 30 s before the server's sweeper marks the device offline; "Clean up" counts and removes what the server has marked offline. The DNS tab keeps the names of hidden devices.

Sorting by status ranks online and offline only: a device that loses the lighthouse, or a tunnel, keeps its place; a row moves when its device goes online or offline.

## Tray menu and notifications

The tray menu opens with one disabled line per network, in the window's words ("home: Connected", "work: Can't reach the lighthouse"); with no report yet it says "Connecting…". Linux trays show no tooltip, so there the menu is the only place the status shows without the window. The window sends the lines with every report (every 5 s); the menu is rebuilt only when a line changes, since a rebuild can close a menu that is open.

The app posts an OS notification when a network that should be connected (it runs, or it has an error) has been down for a minute, and again when it is connected after that note (`notificationsFor` in `device-status.ts`). A network the user switched off is not down; a drop under a minute is not news; a silence of more than 30 s between reports (the computer slept, the agent restarted) starts the minute again, so waking up does not bring a note about the night. The rule runs on each report, so it needs no timer of its own in a hidden window. A note follows the window's colours: amber or grey for a minute is down; "Connecting…" and "Reconnecting…" hold the count; a network the user switched off is left out, even with an old error. No word from the agent is not a drop: the window shows that itself, and so does the tray, which says "hopssh isn't running" after 10 s without the agent, as the window does. The failed tries to reach the agent come on a backoff (0.5 s doubling to 10 s), so the tray does not wait for the next one: a timer looks again at the 10 s mark (`makeTraySync`, `tray.ts`). A network that does not run, has no error and was not switched off holds the count for up to a minute: the agent is restarting it (a watchdog restart, a reload). Longer, it counts as off and its outage is forgotten: an agent before v0.11.36 does not say `switchedOff`, so there a network the user disconnected looks the same. The tray's look is never more than 10 s away (a clock set back weeks would otherwise give a delay past 2^31 ms, which a timer fires at once, again and again).

## Status

Accepted. Order and offline roster: 071f633; dashboard sort and drill-down without the lighthouse: 74cef7e; topology layout and hub: f8e7fa9. The lighthouse check, the Connected rule, the device states, the server's record of the lighthouse, the dashboard's dot, header, Physical IP column and topology colours, and the desktop window (one line per network, the device list from `devices`): `feat/device-lists`, after 4c7c136, with the fixes from its review. The Dock, the tray and closing on Windows and Linux (decisions 6 to 8): PR 28, merged 2026-12-08. The tray's status lines and the notifications: `feat/tray-status`. Decision 9 is open. Windows and Linux desktop behaviour is built and compiled in CI, not yet run on a real desktop.
