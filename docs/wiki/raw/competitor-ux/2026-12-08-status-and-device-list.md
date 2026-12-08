# Competitor UX research: status, devices, lighthouse, tray (2026-12-08)

Raw output of a research workflow: three researchers (Tailscale; ZeroTier and NetBird; other tools), a source check of each, a synthesized design and a critique of it. Kept as evidence for `decisions/desktop-status-and-device-list.md`. The user's decisions override the design where they differ (see that page).

## Design (synthesis)

### principles

- One fact, one place: each state appears once per surface and nothing restates it. No N-of-M tiles, no peer counts in the footer, hero or enrollment card, no 'agent online' label, no aggregate header pill that repeats the tray tooltip or the network rows.
- Connected means the data path works from this device: the lighthouse is reached and the certificate is valid (decision 4). A heartbeat alone never shows Connected. The evidence pattern is a status that disagrees with the data path: Tailscale issues 19981 and 22198 (checker-confirmed) and Twingate KB 7737674798 (checker-confirmed, Connected while resources stop answering).
- One vocabulary across window, tray, dashboard, notifications, CLI and logs. The column and menu label say 'IP address', not 'mesh IP' (the Phase BB copy rule bans 'mesh' in UI copy; the user's term stays in internal docs). No protocol words in copy: mesh, hop-agent, TUN, P2P, data-plane, system-wide.
- The lighthouse is infrastructure, not a device: it is in no device list, no count and no tray row. On the desktop its state is the network state; on the dashboard it is a header signal with its own exact words.
- Stable order: online first, then name, by default. Rows never move on a poll. A row moves only when its device crosses the online/offline line and the new state has held for 60 s. Connected and Online-not-reachable flips change the dot in place and never move a row.
- Every visible column is sortable (decision 1): one Sort menu on the desktop, a header click on the dashboard, and one comparator shared by the agent, CLI and dashboard so every surface agrees on order.
- Failures are logged once per transition, with the same reason the hover shows, never once per poll. Only network drops, network recoveries and certificate expiry reach the OS as notifications.
- The window is the complete surface and the tray is a shortcut. Nothing exists only in the tray.
- Barebones means deleting any control that changes no outcome: the macOS Dock toggle (decision 7 fixes the behaviour), tray About, tray Add a network, tray Start on login, and the relay tray glyph (path is per device, not per machine).
- Say only what the agent can observe. Reasons name observable facts (lighthouse not reached, last connected N minutes ago, certificate expired). The agent cannot yet tell a peer that rejects this device's certificate from a handshake timeout, so the UI does not guess.

### status_model

Words are exact and identical on every surface.

DEVICE DOT (desktop device rows and dashboard device rows). The user's three states, decision 6:
- Connected (filled green). Desktop tooltip: 'Connected from here, direct' or 'Connected from here, relayed'. Path is a column word, not a fourth state. Dashboard tooltip: 'Connected. Reported 40 s ago.' (a browser is not on the mesh, so the dashboard shows the device's own report; see open decision 3).
- Online, not reachable (hollow amber ring). The control plane says online (heartbeat within the 180 s stale threshold) but there is no tunnel from here. Tooltip, one of these exact strings:
  'Not connected yet. Retrying.' (no tunnel to this device since the agent started)
  'Not connected. Last connected 4 min ago. Retrying.' (age from a per-peer last-connected stamp the agent must start keeping)
  'Can't reach the lighthouse. Devices can't be reached until it connects.' (network-level; shown on every such row while this device is not connected)
- Offline (grey). Tooltip: 'Offline. Last seen 3 h ago.' from the control plane's status and lastSeenAt.

NETWORK STATE (desktop network card, one per enrollment):
- Connected: lighthouse reached from this device (direct or relayed) and certificate valid.
- Connecting: the first 60 s after Connect or a network change.
- Not connected (amber): lighthouse not reached for more than 60 s. Reason line: 'Can't reach the lighthouse. Retrying.' plus 'Last connected 4 min ago.' when known.
- Certificate expired (red): 'Certificate expired. Renew to reconnect.' with a Renew button that calls Client.ForceRenew (internal/client/api.go:334).
- Disconnected (grey): turned off by the user. Never counts as needing attention.
- Agent down: the existing full-window screen, title 'hopssh isn't running'.

TRAY GLYPH AND TOOLTIP (aggregate over the networks the user wants on). Three shape glyphs, pure black with alpha for macOS template mode (discovery-log rule). Today's set is connected, relay, disconnected; the relay glyph goes because path is per device.
- All connected: solid glyph. Tooltip 'hopssh: connected'.
- Needs attention: solid glyph with a corner dot. Any wanted network is Not connected or Certificate expired. Tooltip 'hopssh: “home” is not connected', or 'hopssh: 2 networks need attention'.
- Not connected: outline glyph. No wanted network connected, or agent down. Tooltip 'hopssh: not connected'.

DROPPED, because each repeats another status: the footer 'N peers' and 'agent online' label (StatusBar.svelte); direct and relay counts in the desktop hero and enrollment cards; the enrollment 'connected' pill, which reads connected with zero peers while the tray reads disconnected for the same state (Connected.svelte:119-131 against stores.svelte.ts:44-56); 'Networking: system-wide / in-app' (a setting, moves to Settings > About; 'system-wide' also means kernel TUN, a different thing); the 'mesh DNS:' label (a property: 'Names end in .home' in network detail); the tray relay glyph; the dashboard lighthouse 'online' constant; the dashboard 'Peers (N)' count on node rows; any aggregate status pill in the window header (tray tooltip and network rows carry it).

### lighthouse_signal

DESKTOP. The network card is the lighthouse signal. A network is Connected exactly when this device reaches the lighthouse and the certificate is valid (decision 4), so there is no separate lighthouse row and no lighthouse count anywhere: not in the footer, the hero, the enrollment card, the tray tooltip, the tray glyph, or copy-diagnostic 'peers=N'. Today the lighthouse is counted as a peer everywhere (peerstate.go has no lighthouse filter); that changes. The card shows the lighthouse line only when not connected: 'Can't reach the lighthouse. Retrying.' It is silent while Connected and while the user has the network off. The agent-down screen replaces it when the agent is down.

REACHED (agent side, no server change). The Nebula hostmap entry for the lighthouse VPN address (found with readLighthouseAddrs, internal/client/keepalive.go:445-478) has a direct remote or a relay, and inbound packets arrived within the last 2 minutes. The hostmap has no timestamps, so the agent samples ReceivedDirect and ReceivedRelayed (patch 34) every 10 s and records the last time either one grew. Caveats: the keepalives and path-quality probes skip the lighthouse today, and the warm-up log prints 'lighthouse ready' whatever the dial result (lifecycle.go:39-46). Prove the rule on an idle tunnel in the netlab (docs/wiki/concepts/netlab.md) before the UI ships. The HTTPS heartbeat does not count; it is a different transport.

DASHBOARD HEADER (replaces the constant 'online' at internal/api/networks.go:340-349). Read the in-process instance without starting it (NetworkManager.instances; GetInstance restarts an absent one, so it must not be used for a status read). Exact words, first match wins:
- 'Lighthouse failed to start' (red). Tooltip: the start error. Keep the last error in memory; today it is only a log line (networks.go:144-148).
- 'Lighthouse starting' (grey, transient).
- 'Lighthouse idle, starts when a device checks in' (grey). The reaper stops it after 2 h with no device seen (network_manager.go:430-437); the next heartbeat restarts it (renew.go:438-441). This is normal, not a fault.
- 'Lighthouse running, no devices online' (grey).
- 'Lighthouse running, no device reports a link' (amber). Tooltip: 'No device has reported a link to the lighthouse in the last 3 minutes.'
- 'Lighthouse running' (green): at least one device reported a link to it in the last 3 minutes.
The link report is the node.peers entry whose address is the lighthouse address (the .1 address, internal/pki/subnet.go:33-35) together with nodes.peers_reported_at (nodes.sql:14). No migration needed.

SILENCE. Desktop: silent while Connected, while the network is off, and while the agent is down (that screen replaces it). Dashboard: never silent; every network has a lighthouse, and an idle one says so in words.

### device_list

ROW, desktop: [dot] [OS icon with tooltip] Name in bold, then the IP address in grey monospace. At the right: the path word for Connected rows ('direct' or 'relayed'), or 'Last seen 3 h ago' for Offline rows. No third line. Offline devices are listed in the same list, after the online ones (decision 2). This device is not a row: a line above the list reads 'This device: <name> (<IP address>)', and clicking it copies the IP.

ROW, dashboard: Status | Name | IP address | OS | Version | Architecture | Joined | Last seen | Physical IP ('-' until the server stores it). The lighthouse is excluded.

DRILL-DOWN, dashboard: clicking a device opens its peers with the header 'Seen from <name>'. Each peer has the same dot states and columns, as that device reports them. This is the only place pair-level states appear on the dashboard.

CLI: there is no peers command today (cli_help.go:19-40; cli_status.go prints no peers). Add 'hop-agent peers' with the same columns, the same default order, '--sort name|ip|joined|seen|version|os|arch' with '--desc', and '--json' for scripts. Its words match the UI. The mobile Peers() call is a stub (internal/client/api.go:324-331); when it is built it uses the same comparator.

DATA. The heartbeat peerInfo already carries, for every device including offline ones, name, OS, status (online or offline), lastSeenAt, createdAt (join time), arch and version (internal/api/renew.go:399-475). The desktop can therefore list offline devices and sort by all of these with no server change. Tunnel state comes from the agent's hostmap. Physical IP is not in peerInfo: the self-reported endpoints are held in memory for 15 min (selfEndpointCache, renew.go:79). It needs a stored field (open decision 10).

DEFAULT SORT, one comparator used by the agent's collectPeerState (so desktop, CLI and heartbeat agree) and by the dashboard: (1) online (Connected and Online, not reachable) before Offline; (2) name, case-insensitive; (3) IP address as the unique final tie-break (idx_nodes_nebula_ip). Joined sorts by created_at then id, because created_at is whole seconds with no tie-break (nodes.sql:15).

REORDER RULE. A row moves only when its device crosses the online/offline line and the new state has held for 60 s. Dot changes never move a row. No re-sort while the pointer is over the list or a menu is open. On the dashboard, node.status WebSocket messages patch the row; today the network page reloads on every message (+page.svelte:310-318, 328-329), which reorders the node list about N times a minute.

SORT CONTROL. Desktop: a Sort button in the list header. Menu items: Online first, then name (default, checked), Name, IP address, Joined, Last seen, Version, OS, Architecture, Physical IP (when stored). Each ascending or descending. The choice is saved in desktop-prefs.json. Dashboard: every column header is a sort button with aria-sort; a click cycles ascending, descending, default. The choice lives in the URL query so a view can be linked.

SEARCH. Desktop: one field, shown only above 8 devices, matching name, IP address, OS and version. Dashboard: one search box (same fields) and one segmented filter: All, Connected, Online but not reachable, Offline. It is a filter, not a count tile.

HOVER. The exact strings in status_model, shown after 300 ms on the dot or the row.

KEYS. The desktop list is rendered without a key (Connected.svelte:339). Key rows by vpnAddr, as the dashboard drill-down already does (+page.svelte:1122).

### tray_menu

macOS (Title Case; Quit with the standard shortcut):
1. Open hopssh. Shows the window and the Dock icon. This is the one entry point for every show path.
2. This device: <hostname> (<IP address>). Click copies the IP and posts 'Copied <IP>', as the Tailscale Linux tray does.
3. Separator.
4. One row per network, sorted by name: '<network> — Connected', '<network> — Not connected', '<network> — Certificate expired', '<network> — Disconnected'. Clicking opens the window on that network. Capped at 10 rows; beyond that one row 'All networks…' opens the window. No device rows and no lighthouse row.
5. Separator.
6. Settings…
7. Check for Updates… (queries the control plane the app is connected to, not a fixed host).
8. Separator.
9. Quit hopssh (⌘Q).
Removed: About hopssh (the native app menu has About, and Settings > About has the content; today's item shows the window and never opens About, lib.rs:1659, App.svelte:27-37); Add a network… (it is in the window's navigation); Start on login (Settings only).

Windows and Linux (sentence case; 'Exit' is the word Microsoft's notification-area guidance uses):
1. Open hopssh (the default item, bold on Windows).
2. This device: <hostname> (<IP address>). Click copies the IP.
3. Separator.
4. Network rows as on macOS.
5. Separator.
6. Settings
7. Check for updates
8. Separator.
9. Exit hopssh

TOOLTIP (all platforms): one line from status_model, e.g. 'hopssh: connected'.

CLICKS. macOS: a click on the menu bar item opens the menu (left and right both). Windows: left-click opens the window and right-click opens the menu (Microsoft: a left single-click should display whatever the user most likely wants; checker-confirmed quote). Linux: the tray library emits no click events (Tauri docs), so the menu is the only tray interaction; 'Open hopssh' is first.

TODAY'S BUGS TO FIX IN THIS PASS. The Show, Add and Check items call a show closure that does not restore the macOS Regular policy, so with the Dock icon off the window opens with no Dock icon (lib.rs:1694-1702). The Settings copy 'Click the menubar icon to open the window' is false: clicks open the menu (Settings.svelte:594-596 and the comment at :162).

### lifecycle_per_os

MACOS.
- Dock: the Dock icon appears only while the main window is shown. Mechanism: a runtime activation-policy switch (Regular while the window is shown, Accessory when hidden), not LSUIElement. Phase N chose the runtime switch; its commit message says a compile-time LSUIElement breaks RunEvent::Reopen (tauri#8204). The accepted ADR (docs/wiki/decisions/client-macos-architecture.md:121 and :250) still says LSUIElement=1 and needs a superseding note. Every show path goes through one show_main_window() that sets Regular: tray Open, Reopen, Settings. The 'Show hopssh in Dock' toggle goes (open decision 1).
- Close: the red X and Cmd-W hide the main window only; the app stays in the menu bar. The close handler is global (lib.rs:1738-1755) and so also catches the Terminal windows (labelled terminal-<nodeId>). Scope the handler to the main window label, so closing a Terminal window neither hides the main window nor drops the Dock icon while the main window is open.
- Reopen: the Dock icon is gone while the window is hidden, so the reopen path is a Finder or Launchpad launch of the running app, which fires RunEvent::Reopen (lib.rs:1773-1775, checker-confirmed); Reopen shows the window.
- Launch: a login-item start is hidden (--start-minimized) and shows only the menu bar icon. A normal start shows the window and the Dock icon. Not verified: whether the Dock icon flashes before setup() hides it (checker: not traced); test on a Mac.
- Quit: 'Quit hopssh' (⌘Q) quits the app and stops the bundled agent (lib.rs:45-57). A background service, if installed ('Keep connected in the background', a LaunchDaemon), keeps the network up. No quit confirmation.
- Login item: Settings toggle 'Open at login' (Apple's Login Items term; outside knowledge, not fetched). Not in the tray.
- Background mode: one name, 'Keep connected in the background', replacing the four names in use today ('Run in the background', 'Enable system-wide networking', 'system (background)', 'bundled (.app)').
- Updates: Check for Updates… asks the control plane the app is connected to. Install runs that control plane's own script, curl <control-plane>/install-mac.sh | bash in Terminal (the control plane generates it, internal/api/distribution.go). This replaces the fixed https://hopssh.com at lib.rs:269 and updater.svelte.ts:83.

WINDOWS.
- Close (X): hides the window to the tray. The bundled agent keeps running, so the network stays up while hidden. Today there is no non-macOS CloseRequested branch (lib.rs:1738-1757), so X destroys the only window, the runtime exits (tauri-runtime-wry lib.rs:4256-4270), and the bundled agent is killed (lib.rs:1768-1771). That is the bug to fix.
- Tray: left-click opens the window, right-click opens the menu (open decision 7).
- Exit hopssh: stops the app and the bundled agent. If a Windows background service is installed it keeps running; the Exit tooltip says so only then.
- Login item: 'Start hopssh when I sign in' (autostart plugin, registry).
- Preferences file: resolve the per-user config directory with Tauri's path API. desktop_prefs_path hard-codes <HOME>/Library/Application Support/hopssh on every OS (lib.rs:187-190). The HOME-not-set failure (lib.rs:214-215) is plausible on Windows but not verified there. The toggles have no error handling (Settings.svelte:181-191 and 209-220), so a failed write leaves the switch in the wrong place silently.
- Copy: 'Your network stays connected via Run in the background above' points at a toggle that is not rendered here (Settings.svelte:557-559). Replace with 'Closing this window keeps the network connected. Exit hopssh to stop it.'

LINUX.
- Close hides to the tray only when a tray host exists. Detect at startup that the StatusNotifierItem watcher is registered on the session bus (org.kde.StatusNotifierWatcher). The tray library creates the AppIndicator without checking for a host (checker: from source, not run), so the check is required. If absent: Close minimizes the window instead of quitting, and a banner reads 'This desktop has no tray icon, so hopssh stays in the taskbar. Install the AppIndicator extension to get a tray icon.' GNOME needs that extension; XFCE is unsupported (linux-systray doc, checker-confirmed).
- Tray: menu only (no click events).
- Exit hopssh: as on Windows.
- Login item: 'Start hopssh when I sign in' (XDG autostart through the plugin).
- Logs: 'Show logs' opens the agent log file for the system service; for the bundled agent it opens the config folder. It also copies 'journalctl -u hop-agent' to the clipboard. Today it only opens the config folder (lib.rs:433-490).
- Title bar: native. Drop the 78 px macOS header padding on non-macOS (App.svelte:107-112).

ALL PLATFORMS. Only Exit or Quit stops the app. Closing the window never stops it. Copy fixes ride in the same change: Settings.svelte:40 ('Quit and relaunch hopssh to start the watcher') contradicts :659 ('takes effect on next agent restart').

### notifications

Sent only by the desktop app while it runs. Three events, one notice per transition:
1. Network dropped: a wanted network goes from Connected to Not connected and stays there for 60 s. Title: Lost connection to “home”. Body: Devices on this network can't be reached until it reconnects.
2. Network back: Not connected to Connected, sent only if a 'dropped' notice went out for that network. Title: “home” is connected again. Body: Devices on this network can be reached again.
3. Certificate expired: once per expiry. Title: “home” needs attention. Body: The certificate expired, so this device can't reconnect. Click to renew. The click opens the window on that network with the Renew button.

Not notified: device online/offline changes; per-device failures (hover and log only); update available (the window and the menu carry it); changes the user made with Connect or Disconnect; and the first 60 s after launch, since the startup state is not a change.

RATE LIMITS: at most one 'dropped' and one 'back' per network in any 10 minutes. A change counts only if it holds for 60 s (flap suppression). Several networks changing together give one notice each. A state that persists never repeats.

WINDOW VISIBLE: the in-window banner (BannerStrip) replaces the OS notice, so one event never alerts twice.

PERMISSION: ask once, right after the first enrollment, with one sentence of reason. If denied, Settings shows 'Notifications for hopssh are off in System Settings.' with a button to open it; the prompt is easy to miss (Tailscale issue 4006, checker-confirmed). Settings toggle: 'Tell me when a network drops', on by default.

PLUMBING: needs tauri-plugin-notification; no notification plugin or code exists today (Cargo.toml lines 19-28; grep finds nothing).

NOT OS NOTICES: heartbeat and renewal failures stay in the log and the window banner (renew.go:102, :113 log only today).

LOG AND ACTIVITY: each transition writes one line, shown in Activity: 'network “home”: not connected, can't reach the lighthouse' and 'device “nas” (10.42.1.3): online, not reachable: Not connected yet. Retrying.' One line per transition, never per poll.

WORDING RULE: 'network', never 'mesh' or 'lighthouse' in the notice title; the network name in quotes.

### dashboard

NETWORK HEADER, left to right: the network name; 'Names end in .home' in grey (a property, not a status); the lighthouse pill with the exact words in lighthouse_signal, with the detail on hover. No device count, no 'online' constant and no N-of-M text anywhere.

TABS: Devices, Topology, Activity, Settings. No counts in tab labels. The node drill-down opens from a device row.

DEVICE TABLE: columns Status (dot), Name, IP address, OS, Version, Architecture, Joined, Last seen, Physical IP ('-' until stored). Default sort: online first, then name. A header click cycles ascending, descending, default; aria-sort on the header; the sort is in the URL query so a view can be linked (Headplane PR 507, snippet-level evidence). Search and the segmented status filter as in device_list.

DOT TOOLTIPS (the device's own report, since a browser is not on the mesh): Connected: 'Connected. Reported 40 s ago.' Online, not reachable: 'Online, not reachable. Reported 40 s ago.', plus 'Can't reach the lighthouse.' when the device reports that. Offline: 'Offline. Last seen 3 h ago.'

LIVE UPDATES: node.status messages patch the row in place. No whole-network reload (+page.svelte:310-318, 328-329). Rows keyed by node id.

REMOVE: the 'Peers (N)' count on node rows (+page.svelte:1106-1108, the drill-down lists them); the lighthouse branches inside the visibleNodes loop that never render (+page.svelte:1037, 1053); the constant lighthouse 'online' (networks.go:340-349).

TOPOLOGY (kept behind a tab; open decision 11): a fixed layout (randomize false instead of true at network-topology.svelte:146); no synthetic edge from every peer to the lighthouse (:113-135). Reported edges already carry direct or relayed colour (:97-111). The lighthouse is a labelled node with the header pill.

SHARED NETWORKS: add ORDER BY to the shared-network query (network_members.sql:17-18) and apply the same default sort by name.

DATA: status, lastSeenAt, createdAt, OS, arch and version exist for every device (heartbeat and node rows). Physical IP needs a stored value (open decision 10). Same-second created_at ties: add id as the tie-break (nodes.sql:15 and :21).

### adopted_from

- Compact window-first default with the essentials and detail on demand, no tile row: NetBird v0.75 desktop article https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app (vendor source, fetched). Tailscale's windowed UI is a searchable device list with one detail pane, https://tailscale.com/blog/windowed-macos-ui-beta (checker-confirmed).
- Dock icon only while the window is open (decision 7): NetBird's article states 'the Dock icon only appears while an app window is open' (same URL, checker-confirmed). Covee https://covee.io/docs/devices.html shows the same model (vendor docs, not independently checked). Tailscale instead keeps a Dock icon by default and offers HideDockIcon, https://tailscale.com/docs/features/tailscale-system-policies (the sentence is in the policy page, snippet level). We follow the user's decision, not Tailscale's default.
- Closing hides, Quit disconnects by default, and the quit label says so: NetBird desktop docs https://docs.netbird.io/client/desktop-app (checker-confirmed: closing hides, Quit disconnects unless 'Stay Connected After Quitting' is on). Covee: closing or quitting leaves the Mac connected, https://covee.io/docs/devices.html (vendor).
- Exit must say what keeps running: Tailscale issue 13479, the Windows tray exit leaves tailscaled running and is called by design, https://github.com/tailscale/tailscale/issues/13479 (checker-confirmed). Issue 17050 gives the same answer (snippet). We keep Exit (decision 7) and put the service caveat in the tooltip.
- Path is an attribute of the link, not a device row: Tailscale CLI status shows 'active; direct <ip:port>' or 'relay <region>' on the peer's line, https://tailscale.com/kb/1080/cli and cli/status.go (checker-confirmed). Used for the path word on device rows.
- Reason words that name a cause and the fix: ZeroTier join states, ACCESS_DENIED (the node must be authorized) and NOT_FOUND ('Typo in the Network ID?'), https://docs.zerotier.com/cli/ (checker-confirmed; the page's own wording). NetBird relay lines carry the reason, 'is Unavailable, reason: ...', https://docs.netbird.io/help/troubleshooting-relayed-connections (confirmed). Basis for the exact hover strings.
- Health text names the failing dependency: 'Tailscale can't reach the configured DNS servers. Internet connectivity may be affected.', https://github.com/tailscale/tailscale/issues/18146 (checker-confirmed). Anti-pattern noted there: the UI hid the warning. Our rule: the hover never hides a reason that the log holds.
- Severity tiers decide which surface may interrupt: high may raise a modal, medium is visible without one, low stays in settings. Evidence https://pkg.go.dev/tailscale.com/health (checker-confirmed) and the menu-bar icon change for connectivity-affecting health only, https://github.com/tailscale/tailscale/releases/tag/v1.70.0 (checker-confirmed). Used to limit OS notices to network drops and certificate expiry.
- Offline items stay in the list with a suffix, not removed: Tailscale Linux systray marks offline exit nodes '(offline)', https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go (checker-confirmed).
- Few tray icon states, errors only logged: five Linux systray states and no error icon, same file (checker-confirmed). NetBird tray dot: green connected, yellow login required, grey disconnected, https://docs.netbird.io/client/desktop-app (checker-confirmed).
- Long tray lists capped, with a submenu beyond the cap: Twingate collapses above 10 Resources into an 'All Resources' submenu, https://www.twingate.com/changelog/clients (checker-confirmed). Negative example: tray submenus that bury devices, Tailscale issue 3319 (snippet only).
- Copy the address from the tray with a confirmation: Tailscale Linux systray 'Copied Address' notification, 3 s, same systray.go (checker-confirmed).
- Search across name, IP, OS and version; filters combine by AND across fields and OR within one field: Tailscale filter doc https://tailscale.com/docs/features/access-control/device-management/how-to/filter (checker-confirmed).
- Sortable columns with the sort kept in the URL: Headplane sorts by name, IP, version and last seen, and keeps filters in URL parameters, https://github.com/tale/headplane/pull/377 and https://github.com/tale/headplane/pull/507 (snippet level). Caveat (corrected): Headplane's lastSeen sort puts offline machines first in ascending order, so do not cite it for online-first.
- Tailscale does not sort its Machines table: columns are not clickable, and maintainers call sorting a proxy for search, https://github.com/tailscale/tailscale/issues/22411 and https://github.com/tailscale/tailscale/issues/2540 (checker-confirmed). The sort-everywhere rule is the user's decision, not a competitor precedent; search stays as the fallback.
- Offline rows show Last seen rather than extra data: Tailscale's Machines table has Last seen as a column, https://github.com/tailscale/tailscale/issues/22411 (checker-confirmed). Negative example: Headplane offline rows show only a date, app/routes/machines/components/machine-row.tsx at commit 3a3e5ca6 (fetched).
- Notify only on connectivity trouble: https://tailscale.com/blog/windowed-macos-ui-beta (checker-confirmed). Debounce: Tailscale issue 17856 repeats 'Tailscale cannot start because the network is down' until the network returns (closed; checker-confirmed the message), so we send one notice per transition, https://github.com/tailscale/tailscale/issues/17856.
- One notice per transition, with a per-item opt-out: Twingate connector status emails once when a connector goes offline and once when it returns, with a per-connector opt-out, https://www.twingate.com/docs/connectors (checker-confirmed).
- Permission prompts get missed: Tailscale issue 4006, the macOS notification prompt is easy to miss so most users never see notifications, https://github.com/tailscale/tailscale/issues/4006 (checker-confirmed quote). Basis for the Settings permission line.
- 'Online' must mean reachable from here: Twingate connector failures say a connector may show online and healthy and still fail to forward traffic, https://www.twingate.com/docs/connector-failures (checker-confirmed). Tailscale issue 19981: a status line and a ping disagree (checker-confirmed).
- The lighthouse as its own signal, stated as seen by the control plane: Twingate connector details show Online/Offline with uptime and downtime 'as seen by the Controller' and a time-offset tolerance, https://www.twingate.com/docs/connector-details (checker-confirmed wording). The 'P2P vs. Relayed' label the research cited is NOT on that page and is not used.
- Tray update check with its own version route: NetBird tray strings 'Download latest version', 'Install version {version}' and 'Your administrator requires this update.', https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/i18n/locales/en/common.json (checker-confirmed strings). Tailscale's standalone macOS build updates through Sparkle, with an unstable-channel policy (UnstableUpdates), https://tailscale.com/docs/concepts/macos-variants (checker-confirmed; the About-pane label for that toggle is not confirmed).
- Windows tray wording and click: Microsoft's notification-area guidance names the program's command 'Exit' and says a left single-click should display what users most likely want, https://learn.microsoft.com/en-us/windows/win32/uxguide/winenv-notification (checker-confirmed quotes). Its 'use Minimize, not Close' sentence is over-generalised (single-instance opt-in, 'no longer recommended'), so it is not used.
- Windows keeps the old right-click menu next to a window: Tailscale 1.106 windowed UI is on by default and the tray menu stays for quick actions, https://tailscale.com/blog/windows-gui-features-1106 (checker-confirmed).
- Linux tray limits: AppIndicator needed on GNOME, XFCE unsupported, submenu depth limited, sudo breaks the app, https://tailscale.com/docs/features/client/linux-systray (checker-confirmed). Basis for the no-tray fallback.
- Diagnostics one click from the window: Tailscale's windowed debug view lists current errors and warnings with bug-report and reset actions, https://tailscale.com/blog/windowed-macos-ui-beta (checker-confirmed). Adapted: critical errors show in the window and the tray glyph, not as a Dock dot, because our Dock icon exists only while the window is open.
- Connection-stage words during connect: Cloudflare One Client shows named stages such as 'Establishing a connection', https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/connectivity-status/ (checker-confirmed). Used only to justify 'Connecting' as one transient state; we do not copy the stage list.
- NOT RELIED ON, because unverified or corrected by the checkers: ZeroTier Central sorting and its member-list columns (not confirmed; the user's reference could not be checked from public sources); ZeroTier's 'last seen instead of ONLINE' change (the discussion page redirects, so unreachable); ZeroTier TUNNELED vs RELAY (the CLI doc and the FAQ disagree); NetBird's 'Create Debug Bundle' in the tray menu (not in the menu code read, only in locale strings); NetBird's 'idle' definition (inferred); Tailscale ping example numbers (wrong in the research); Apple HIG quotes (mirror only, with a typo); Tailscale issue 17505 framing (corrected); Tailscale Windows tray labels and macOS Connect/Disconnect labels (unverified); Tailscale issue 18846 for windowed-UI claims (its reply contradicts the windowed UI); Netmaker desktop automatic failover (not in the release notes; EE/SaaS only); the Cloudflare admin-disconnect GUI string (not found); Defguard tray labels and quit behaviour (not found); WireGuard's 120 s handshake figure as a health rule (third-party).

### open_decisions

- Dock toggle: remove 'Show hopssh in Dock', or keep it as an escape. Recommendation: remove it. Decision 7 fixes the behaviour, and today's row also vanishes whenever the agent is down (Settings.svelte:235 and :580). Add an opt-in only if users ask.
- macOS Dock mechanism: runtime activation-policy switch (current Phase N code) or LSUIElement (accepted ADR docs/wiki/decisions/client-macos-architecture.md:121 and :250). Recommendation: the runtime switch, since the Phase N commit records that LSUIElement breaks RunEvent::Reopen; then add a superseding note to the ADR. Not verified: whether the Dock icon flashes before setup() hides it. Test on a Mac.
- What 'from here' means on the dashboard, where a browser is not on the mesh. Recommendation: dashboard dots show the device's own report (its lighthouse state and heartbeat age); pair-level states appear only in the drill-down labelled 'Seen from <name>'.
- Word for the lighthouse in copy: 'lighthouse' (the user's term; accurate) or 'network server' (plainer). Recommendation: 'lighthouse' everywhere, one vocabulary, plus one plain sentence in Settings: 'The lighthouse helps devices find each other and relays traffic when a direct path fails.'
- Row moves in the online-first order: the user's default moves a device to the bottom when it goes offline, while Tailscale's 2021 Android rule says rows should not move (issue 1809, checker-confirmed). Recommendation: move only at an online/offline crossing, after the 60 s hold, never under the pointer; dot changes never move rows. This keeps the user's default.
- Exit with a background service installed (macOS LaunchDaemon; a Windows service, which has no UI today). Recommendation: Exit stops only the app and the bundled agent; the service keeps the network up; the Exit tooltip says so. Tailscale users hit the same surprise (issue 13479, by-design answer).
- Windows tray left-click: open the window (Microsoft guidance; today it opens the menu). Recommendation: left-click opens the window, right-click opens the menu.
- Linux with no tray host. Today Close quits on Windows and Linux. Recommendation: Close minimizes and shows a banner, never a silent quit. Detection (the watcher on the session bus) must be tested on GNOME without the AppIndicator extension, because the tray library creates the indicator without checking for a host (checker: from source, not run).
- Notifications while the desktop app is closed in system mode. The LaunchDaemon cannot post user notifications, so nothing notifies while the app is quit. Recommendation: notify only while the desktop app runs, say so in Settings, and do not build a LaunchAgent helper yet.
- Physical IP in the device list and sort. peerInfo does not carry it, and selfEndpointCache is in memory only (renew.go:79). Recommendation: store the public address the heartbeat reports on the node (one nullable column, one migration) and show '-' until then. Everything else in the device list needs no server change.
- Topology tab: keep it (fixed layout, no synthetic edges) or cut it for barebones. Recommendation: keep it behind a tab. It is the only dashboard view with pair-level links apart from the drill-down.
- Updater: the Tauri in-place banner (placeholder pubkey, fixed releases.hopssh.com endpoint, and it ignores the self-hosted choice made in onboarding) or the control plane's version check and install script. Recommendation: drop the in-place banner until a real signing key exists; every check and install goes to the connected control plane, which serves install-mac.sh (internal/api/distribution.go).
- Reached-lighthouse rule (lighthouse_signal): it needs an agent-side sample of patch 34's counters, because the hostmap has no timestamps. Recommendation: build it and prove it on an idle tunnel in the netlab (docs/wiki/concepts/netlab.md) before the desktop Connected state ships.
- Reason for a peer that rejects this device's certificate: not built. Nebula logs 'Invalid certificate from host', but there is no structured signal. Recommendation: do not show that reason until a signal exists. Until then the hover says 'Not connected yet' or 'Last connected ... Retrying', which is true but does not name the cause.
- Renew button on an expired certificate: Client.ForceRenew exists (internal/client/api.go:334), but whether it works after expiry is not verified. CLAUDE.md says the renewal POST authenticates by bearer token, not by the certificate. Recommendation: keep the button and test it on an expired certificate in the Linux VM before release.
- Lighthouse start error persistence: today a start failure is logged only (networks.go:144-148) and the heartbeat handler drops the error (renew.go:440). Recommendation: keep the last start error in memory on NetworkManager and show it in the header tooltip; no DB migration.

## Critique

### Sound

- Dock icon only while a window is open, via a runtime activation-policy switch. The Phase N commit 28a83e6 gives the reason (a compile-time LSUIElement breaks RunEvent::Reopen), and the NetBird article quote 'On macOS, the Dock icon only appears while an app window is open' was confirmed.
- The Windows and Linux close bug is real. The on_window_event handler in lib.rs has no non-macOS branch, so closing the only window exits the app, and the ExitRequested handler then kills the bundled agent. Making close hide to the tray is the right fix.
- Offline devices, join time, status, last seen, architecture and agent version are already sent for every device in the heartbeat peerInfo (internal/api/renew.go). The agent's buildDevices (internal/client/local_api.go:651) already returns path and omits the lighthouse. So the device list needs no server change for its data.
- The default order (online first, then name, with mesh IP as the tie-break) matches frontend and desktop device-order.ts. Mesh IP has a unique index, so the tie-break is complete.
- Removing the footer peer count, the hero and enrollment counts, the relay glyph and the aggregate pills is consistent with the code: StatusBar.svelte totalPeers, Connected.svelte statusBadge and the stores.svelte.ts tray aggregate all count the lighthouse as a peer today.
- Keeping the lighthouse out of device lists and showing its state as a network-level signal is right. Reading lighthouse state from NetworkManager.instances without starting it is also right: GetInstance restarts an absent instance (renew.go:438-441).
- Replacing the hardcoded 'online' in networks.go:340-349 with real state is right. Keeping the last start error in memory fixes the current log-only error (networks.go:144-148).
- Limiting OS notifications to network drop, network recovery and certificate expiry, with a 60 s hold and a skip for the first 60 s after launch, is sound.
- Citations checked and correct: Tailscale 19981 (status lists a peer active while ping and SSH fail); Twingate KB 7737674798 (title 'Resources Stop Responding While the Client Shows Connected'); Microsoft notification-area 'Exit' and 'Display whatever users most likely want to see'; Tailscale 4006 (the permission prompt is easy to miss; closed 2022); Tailscale 22411 (columns are not clickable).
- Tauri documents tray click events as unsupported on Linux, so on Linux the menu is the only tray surface. The design's Linux menu-first plan follows from that.
- The Settings copy defects are real: Settings.svelte:40 says quit and relaunch, while :659 says next agent restart; :595 says clicking the menubar icon opens the window, but clicks open the menu (show_menu_on_left_click(true)).
- The updater endpoints the design names are real: install_update in lib.rs uses a fixed hopssh.com script, updater.svelte.ts:83 checks hopssh.com, and tauri.conf.json:40 points the updater at releases.hopssh.com.
- The Terminal-window side effect of the global close handler is real: terminal-<nodeId> windows pass through the same handler, so closing one also runs the hide and policy code.
- The desktop peer list is unkeyed (Connected.svelte:339), and keying rows by mesh address is the right fix.
- The design's 'not relied on' list and its open-decisions list are candid about what is unverified.

### Problems

- **Problem:** [baseline] The design and both source maps describe code from before commits 071f633 and 74cef7e, and HEAD (feat/device-lists, 74cef7e) already does part of the plan. /local/peers returns 'devices' with no lighthouse, sorted by mesh address (internal/client/local_api.go:651). Heartbeat peerInfo already carries status, lastSeenAt, createdAt, arch and version (internal/api/renew.go peerInfo block). The dashboard table is sortable via frontend/src/lib/device-order.ts. The drill-down drops the lighthouse. Topology already uses randomize: false (network-topology.svelte:146). The r1 claim that peerInfo has no createdAt is wrong. Still open: the desktop Connected.svelte still renders r.peers (lines 93-95, unkeyed at 339), and the tray tooltip still counts the lighthouse.
  **Fix:** Rebase the plan on HEAD and split it into done and to-do. Point the desktop list at 'devices', not 'peers'. Correct the r1 createdAt claim and the stale line numbers. Note that the dashboard sort key lives in localStorage (+page.svelte loadNodeSort), not the URL the design asks for; either keep the current choice or change it on purpose and say so.
- **Problem:** [decision 4 implementation gap] The current network gate in internal/client/local_api.go (around line 478) is certValid && watcherAlive && (activeFlow || recentHeartbeat), and activeFlow counts the lighthouse. So a heartbeat alone shows Connected, which principle 2 forbids, and a lighthouse-only tunnel reads as a live network. The design never says to delete the heartbeat term or to take the lighthouse out of activeFlow, so an implementer would keep the old rule.
  **Fix:** Write the new gate down: Connected = certValid && lighthouseReached, with no heartbeat term. Define Connecting as the first 60 s before the first lighthouse sample. Replace the tray aggregate (stores.svelte.ts:44-56, which counts peersDirect) and the StatusBar and Connected pills in the same change.
- **Problem:** [buildability, decision 4] 'Reached' means a hostmap counter moved within 2 minutes. Nebula sends a TestRequest only when there is outbound traffic and no inbound (vendor connection_manager.go, about lines 339-390). drop_inactive defaults to false (connection_manager.go:45, 91-93, 431), so the tunnel stays but may carry no inbound packets on a quiet network. The design's likely traffic source, lighthouse.interval (default 10 s, vendor lighthouse.go:415), is plausible but not stated. If that chain fails, a healthy idle network shows 'Can't reach the lighthouse' and sends 'Lost connection' notifications.
  **Fix:** Add an explicit probe and do not rely on traffic. keepalive.go keepaliveProbe already counts 'connection refused' as an answer, and CLAUDE.md records the lighthouse answering with a decisive refusal. Dial the lighthouse mesh IP on TCP 41820 every 10-30 s, separate from the watchdog loop that skips the lighthouse (keepalive.go:352-360). Any answer, refused included, means reached. Keep the counters as a second signal. Make the netlab idle-tunnel test a gate before notifications ship, as the design already says.
- **Problem:** [buildability, principle 9] 'Not connected yet. Retrying.' and the network card's 'Retrying' are not observable. Nothing re-dials a device that has no tunnel. warmTunnel and warmPeersFromHeartbeat run only at connect and after cert renewal (internal/client/client.go:309-310; renew.go:1353-1355). The keepalive and path-quality loops probe only existing hostmap entries (keepalive.go about 352-360; path_quality.go about 209-220). A device the agent never reached stays unreached until something sends it a packet.
  **Fix:** Either add a periodic re-dial for heartbeat peers that have no tunnel, with backoff and never the lighthouse, or delete 'Retrying' and say 'Not connected yet' until that loop exists. The rule: every word in a hover must match what the agent does.
- **Problem:** [principle 2 vs decision 4] Principle 2 says Connected 'means the data path works from this device'. Decision 4 defines the network Connected as lighthouse reached plus valid certificate, which does not prove that peers work. The design's own evidence (Twingate 7737674798, Tailscale 19981) shows a Connected status while resources fail, which argues against using lighthouse reachability as the network's Connected state. The principle and its evidence contradict the decision they are meant to support.
  **Fix:** Reword principle 2: the network state is lighthouse reached plus valid certificate (decision 4, literally); the per-device dot is the data-path truth. Cite Twingate and 19981 as the reason per-device dots exist, not as support for the network state.
- **Problem:** [decision 1 vs principle 5] 'Rows never move on a poll' and 'a row moves only when its device crosses the online/offline line' are stated for every sort. But the user asked for sorting by last seen, version, IP and others. Last seen changes at every heartbeat (about 60 s). The dashboard re-sorts on every debounced WebSocket reload and every 30 s poll (+page.svelte), and the desktop re-sorts on every /local/peers poll. A list sorted by last seen would move rows constantly, which contradicts principle 5.
  **Fix:** Apply the 60 s hold and the no-move rule to the default key only. For other keys, freeze the order when the sort is chosen, re-sort only on the next user action or list mount, and update values in place. Or sort by a bucketed last seen ('within 1 min', '1-5 min'). Write this into the design, not only the reorder rule.
- **Problem:** [buildability] 'Click to renew' and 'the click opens the window on that network' cannot be built with the desktop notification plugin. Its Actions API, which carries click callbacks, is documented as mobile-only (v2.tauri.app/plugin/notification). The plugin is also not a dependency yet: Cargo.toml has none and grep finds no notification code. The design does not list adding it as a task.
  **Fix:** Drop the click action. The notice says 'Open hopssh to renew', and the window opens to its banner, which holds the Renew button. List tauri-plugin-notification as a task. Test the ad-hoc-signed .app on macOS before relying on notifications there; I did not test this.
- **Problem:** [internal contradiction] Notifications are 'one notice per transition' and also 'at most one dropped and one back per network in any 10 minutes'. A network that drops, recovers after 3 minutes and drops again at 5 minutes gets no second notice, although its state changed twice. The design does not say whether the suppressed transitions are logged.
  **Fix:** Keep one notice per transition after the 60 s hold, and drop the 10-minute cap. Or keep the cap and state that repeats within it are logged and shown only in Activity and the window banner. Pick one rule and write a test for the flap case.
- **Problem:** [principle 9, copy] The hover and the network card say 'Can't reach the lighthouse. Devices can't be reached until it connects.' The notification body says 'Devices on this network can't be reached until it reconnects.' Both claim more than the agent can observe. Existing tunnels can keep working while the lighthouse is down. What stops is setting up new ones.
  **Fix:** Use the true claim: 'Can't reach the lighthouse. New connections to devices can't be set up until it connects.' Use the same sentence in the notification, and test it against a lighthouse-down case in the netlab.
- **Problem:** [one fact, one place] The network-level reason 'Can't reach the lighthouse' repeats on every Online-not-reachable device row, on the network card, in the tray tooltip, in the notification, and in the dashboard header ('Lighthouse running, no device reports a link'). Principle 1 and decision 9 say this repetition is what confuses the user.
  **Fix:** Device rows carry only device facts ('Not connected yet', 'Last connected 4 min ago'). The lighthouse reason appears once per surface: the network card in the window and the header on the dashboard.
- **Problem:** [redundant] Hover text repeats the row. Desktop: the row shows 'direct' or 'relayed', and the tooltip says 'Connected from here, direct'. An Offline row shows 'Last seen 3 h ago', and the tooltip says 'Offline. Last seen 3 h ago.' Dashboard: the Last seen column and the tooltip 'Connected. Reported 40 s ago' carry the same fact. Principle 1 forbids this.
  **Fix:** A tooltip gives only what the row does not show. On Connected and Offline rows, the row carries the state words and the tooltip carries nothing extra. The Online-not-reachable tooltip carries the reason, which the row does not show.
- **Problem:** [one vocabulary] 'Online, not reachable' is the state name, but its hover says 'Not connected yet' and 'Not connected. ... Retrying.' The network state also uses 'Not connected', so one phrase names two different states. The dashboard tooltip 'Connected. Reported 40 s ago' drops 'from here', which decision 6 and principle 3 require ('words are exact and identical on every surface').
  **Fix:** Publish one table of exact strings per state and reason, used by window, tray, dashboard, notifications, CLI and logs. Let each device hover begin with the state name. Use 'Connected from here' on the dashboard, or take the change to the user as a decision.
- **Problem:** [precedence, principle 2 and 9] Offline comes from the control plane's status (heartbeat within 180 s). A device with a live tunnel can still show Offline when its heartbeat is stale, for example while the control plane is unreachable from this device. That is exactly the status-versus-data-path disagreement that principle 2 names as the failure mode. The design sets no precedence.
  **Fix:** Define precedence in status_model: a live tunnel from this device makes a device Connected whatever the server says. Offline applies only when there is no tunnel and the server reports offline. Write that rule down.
- **Problem:** [buildability] 'One comparator in collectPeerState (peerstate.go:102-127)' is the wrong place. collectPeerState is hostmap-only and never sees offline devices. The device list is built in buildDevices (local_api.go:651), which sorts by mesh address only. The real order lives in device-order.ts, which exists twice (frontend/src/lib and clients/desktop/src/lib) and is kept identical by a test. There is no Go comparator, and the CLI would need one.
  **Fix:** Add a Go comparator in buildDevices that matches device-order.ts. Share one JSON file of test vectors that the Go test and both TypeScript tests read. Describe this as three implementations kept in step by shared vectors, not one comparator.
- **Problem:** [dashboard] The design removes the synthetic lighthouse edges (network-topology.svelte:113-135) but not the reason they exist. The code comment says that without them the lighthouse 'reads as the lighthouse is broken'. Removing them brings that problem back, and the design offers no replacement.
  **Fix:** Draw the lighthouse diamond coloured and labelled by the header state (decision 5), so its state shows without inferred edges. Keep only the peer-reported edges, which already carry direct or relayed colour (lines 97-111).
- **Problem:** [platform: Linux] Tauri documents TrayIcon setTooltip as 'Linux: Unsupported', and tray click events are unsupported on Linux too. The design's tray status lives in the tooltip and the glyph. On Linux the tooltip never shows, so the aggregate state reaches the user only through the icon.
  **Fix:** On Linux, make the aggregate sentence the first disabled menu item ('hopssh: connected'), and keep the glyph change through set_icon. Keep the tooltip for macOS and Windows.
- **Problem:** [platform: Windows] The tray glyphs are monochrome: the setup comment in lib.rs says the template variant is 'monochrome + alpha', and icon_as_template is a macOS concept. On a dark Windows taskbar a black glyph is invisible. The assets are 32 and 64 px only (src-tauri/icons/tray). Microsoft's notification-area page asks for 16, 20 and 24 px versions, but it is a Windows 7-era guide and says so.
  **Fix:** Ship a per-OS icon set: white or coloured variants for Windows and Linux at 16, 20, 24 and 32 px. The three shapes (solid, solid with corner dot, outline) must stay distinct at 16 px. Check each on light and dark taskbars.
- **Problem:** [platform: Windows] Left-click opening the window needs show_menu_on_left_click to differ by OS, but the builder call in lib.rs is global. The tripwire tray_left_click_opens_menu (lib.rs about 2247-2267) asserts show_menu_on_left_click(true) and no on_tray_icon_event, so the planned change fails it. The design does not mention this, and the macOS reasoning behind that choice is recorded in the tripwire's comment.
  **Fix:** Split the builder with cfg. On macOS keep the menu on any click. On Windows, a left click shows the window and a right click opens the menu. Rewrite the tripwire to assert that split, and keep the macOS reasoning in its comment.
- **Problem:** [platform: macOS] 'The Dock icon appears only while the window is open' does not say which windows count. In-app Terminal windows (label terminal-<nodeId>, lib.rs about 520-533) also count. The design scopes the close handler, but lib.rs's on_window_event is global with no label check, and the design says nothing about the Dock state when only a Terminal window is open.
  **Fix:** Define the rule: Regular while any hopssh window is visible, Accessory only when none is. Apply it in every show and hide path (close, tray, Reopen). Add a test that closing a Terminal window while the main window is hidden leaves the Dock state correct.
- **Problem:** [platform: Windows, Linux] desktop_prefs_path (lib.rs about 187-190) reads HOME and returns a macOS path on every OS. Windows does not set HOME by default, so prefs read as defaults and writes fail with 'HOME not set'. The Settings toggles have no error handling (Settings.svelte about 181-191 and 209-220), so a switch can show a value that was never saved. The design calls this 'not verified'; the code path is enough to act on.
  **Fix:** Use Tauri's per-user app config directory API. Show a write failure under the toggle instead of leaving the switch in the wrong place. Add a test with HOME unset.
- **Problem:** [decision 8, platform coverage] The update install runs 'curl <control-plane>/install-mac.sh | bash' in Terminal. That is macOS only: install_update in lib.rs uses osascript and a fixed hopssh.com URL. The design gives no Windows or Linux install path and no answer for a user with no enrollment, when there is no control plane to ask. The updater endpoint stays fixed at releases.hopssh.com (tauri.conf.json:40) unless the banner is removed.
  **Fix:** Specify the install per OS: macOS through the control plane's install script; Windows and Linux through the control plane's download page or the agent's own update (sudo hop-agent update, and the Windows rename-swap the repo already has). With no enrollment, use the endpoint saved at onboarding and say so in the menu.
- **Problem:** [buildability] 'This device: <hostname> (<IP address>)' assumes one address. Each enrollment (network) has its own address for the device (CLAUDE.md, multi-network), so a device on two networks has two addresses.
  **Fix:** Show one line per network, or the address of the network whose window is open, and name the network on the line.
- **Problem:** [buildability, open decision 10] The Physical IP plan stores the self-reported endpoints. The server keeps those only in memory for 15 minutes (renew.go:79, selfEndpointCache), so the plan needs a migration and parsing of LAN and public candidates. The heartbeat handler already sees the address the device connects from.
  **Fix:** Store the request's source address on heartbeat, honouring the trusted-proxy rule for X-Forwarded-For, as the device's public address. That needs no agent change and one column. Label it as the address the control plane sees, since behind NAT it is not the device's own address. Add it to the CLI sort list once it exists (decision 1 covers the CLI).
- **Problem:** [buildability] 'hop-agent peers' must reach the token-protected local API. The design does not say where the CLI gets the token for the system service, whose token file is root-owned 0600 (CLAUDE.md secret rules and the Phase Z mirror rules). A non-root user gets a permission error with no path forward.
  **Fix:** Specify the token source for each mode (the user-readable mirror file for the system service, the bundled file otherwise) and the message printed when the token cannot be read.
- **Problem:** [decision 6] The user asked for the actual failure reason on hover. The reasons proposed are states and timings ('Not connected yet', 'Last connected 4 min ago'). The agent cannot yet tell a certificate rejection from a timeout (open decision 13), so the design presents states as failure reasons.
  **Fix:** Tell the user plainly that hover shows the state and its timing until the agent has a rejection signal, and keep open decision 13 open. Do not label states as causes.
- **Problem:** [platform: Windows, Linux] The notification permission copy ('ask once', 'Notifications for hopssh are off in System Settings') is macOS-only. Windows has no first-run prompt of that kind, and Linux needs a notification daemon. Without one, sends fail silently. The design covers neither.
  **Fix:** Give each OS its own permission line. On Linux, detect a notification daemon, or fall back to the window banner and log only, and say so in Settings.
- **Problem:** [citation] (a) Tailscale 1809 is a closed tracking issue, 'Add file send/receive on Android'. The 'list shouldn't shuffle' quote is a designer's comment in its thread, not a rule. The same comment says an offline device should keep its place, which is the opposite of the user's default, and the design does not say so. (b) Tailscale 22411 has no maintainer statement that sorting is a proxy for search. It is a user request, 'Admin console: allow sorting the Machines list...', which says the columns are not clickable. The maintainer claim is attributed to 22411 and 2540, and I did not check 2540. (c) The Microsoft notification-area page is a Windows 7-era guide that says it is not updated, but the design cites it as current guidance.
  **Fix:** Reword (a) as a designer's comment that argues for stable order, and state that it conflicts with the user's default. Drop the maintainer claim unless 2540 is checked and supports it; cite 22411 only for 'columns were not sortable when filed'. Add the Windows 7 caveat to the Microsoft citation.
- **Problem:** [nits: small inaccuracies] (a) The reaper (network_manager.go:414-427) stops a network with no nodes at once and keeps one with only pending nodes. The 2-hour rule (430-437) applies only when non-pending nodes exist. (b) Dashboard reloads are debounced (debouncedReload), not one per message. (c) 'Start on login' is not a tray item today (the tray has Show, Add, Check, About, Quit), so removing it is a no-op. (d) docs/wiki/decisions/client-macos-architecture.md:69 also says LSUIElement=true. (e) The tray caps networks at 10 with 'All networks...', but the precedent the design cites (Twingate) uses a submenu. (f) 'Copied <IP>' posts a notification that the three-event list does not include. (g) The Joined tie-break is rowid in HEAD (nodes.sql:15), not id.
  **Fix:** Correct the line references and counts in the design. Add the copy notice to the event list or drop it. Use the submenu the precedent uses, or say why not. Use rowid in the Joined tie-break.

## Research per product

### tailscale

#### Tailscale: macOS menu bar app (App Store or standalone variant; stays alongside the windowed app)

**main_status:** No menu bar status sentence was found in any opened source. Health that affects connectivity changes the menu bar icon to an exclamation mark (https://github.com/tailscale/tailscale/releases/tag/v1.70.0). Menu item names seen in the policy table (https://tailscale.com/docs/features/tailscale-system-policies): Start on Login, Run as Exit Node, Reset to Defaults, Update Available (standalone only), Manage Tailnet Lock, VPN On Demand. The feature-preview name in the admin console is Redesigned MacOS Client UI, and the settings item is Settings... (https://github.com/tailscale/tailscale/issues/17106). Connect, Disconnect and Quit labels on macOS: unverified.

**control_relay_health:** Coordination and DNS reachability are reported as health messages, for example: Tailscale can't reach the configured DNS servers. Internet connectivity may be affected. (quoted in https://github.com/tailscale/tailscale/issues/18146). Relay status is not in the menu; per-relay latency is in netcheck (https://tailscale.com/docs/reference/tailscale-cli).

**device_list:** Devices sit in a Network Devices flyout (policies NetworkDevices and HiddenNetworkDevices). In 2023, hovering it with every peer offline showed an empty flyout with no message, and the reporter asked for wording like No devices connected (https://github.com/tailscale/tailscale/issues/8034). That suggests offline peers were not listed in the flyout then; not re-verified for current versions. Flyout sort order: unverified. The CLI sort is DNS name, hostname, first IP, then key; online state and latency are not sort keys (https://github.com/tailscale/tailscale/blob/main/ipn/ipnstate/ipnstate.go).

**per_device_failure:** No per-device failure text found for the menu bar flyout.

**app_lifecycle:** The menu bar item is present while the client runs. The Dock icon stays while the windowed app is in use and remains after its window closes unless the user sets Hide Dock Icon (https://github.com/tailscale/tailscale/issues/17106; App Store 1.90.8 note: The Hide Dock Icon checkbox located in Settings lets you remove the Tailscale icon from the macOS dock when the client window is closed, https://apps.apple.com/iq/app/tailscale/id1475387142). Policy HideDockIcon controls this (https://tailscale.com/docs/features/tailscale-system-policies). Launch at login: a login helper is installed the first time the app opens (policy TailscaleStartOnLogin); the Start on Login menu item is governed by StartOnLoginMenuItem (same policy page). Quit: versions 1.88 to 1.90 offered a Keep running in the menu bar choice when quitting (quoted in https://github.com/tailscale/tailscale/issues/17106); a later unstable build replaced the Quit Behavior dropdown with a Hide Dock Icon checkbox (https://github.com/tailscale/tailscale/issues/17505, comment of 2025-10-10). Exact Quit label and tray-click behavior: unverified.

**notifications:** Health notifications in the client menu (v1.70.0 release notes). Per the Go health package, a SeverityHigh warning may trigger a modal notification, SeverityMedium is shown more visibly without a modal, and SeverityLow appears only in a Settings window (https://pkg.go.dev/tailscale.com/health). Policies: IPAddressCopiedAlertSuppressed (copied-IP alert), KeyExpirationNotice, DisableReauthWindow (https://tailscale.com/docs/features/tailscale-system-policies). Notch warning text: Sneaky! The Tailscale icon is hiding behind the notch (https://tailscale.com/blog/macos-notch-escape).

**sources:** - https://tailscale.com/docs/features/tailscale-system-policies
- https://tailscale.com/docs/concepts/macos-variants
- https://github.com/tailscale/tailscale/releases/tag/v1.70.0
- https://pkg.go.dev/tailscale.com/health
- https://github.com/tailscale/tailscale/issues/17106
- https://github.com/tailscale/tailscale/issues/17505
- https://github.com/tailscale/tailscale/issues/8034
- https://github.com/tailscale/tailscale/issues/18146
- https://tailscale.com/blog/macos-notch-escape
- https://apps.apple.com/iq/app/tailscale/id1475387142 (search snippet only)

**confidence:** Fetched and quoted: policy page, v1.70.0 release, pkg.go.dev health, issues 17106, 17505, 8034, 18146, notch blog. Search snippets only: App Store version notes. Unverified or from memory: exact macOS menu labels beyond the policy names, Quit wording, tray-click action, status words in the menu.

#### Tailscale: macOS windowed app (beta from v1.88; App Store 1.90.8 notes say windowed UI is generally available; the notch blog says it is on by default from 1.96.2)

**main_status:** Sidebar with Devices and Exit Nodes. The mini player shows a Connected button, an exit-node selector and the tailnet name (https://tailscale.com/blog/windowed-macos-ui-beta). Errors appear at the bottom of the sidebar; clicking one, or the ladybug icon, opens a debug window listing current errors and warnings with bug-report and reset options (same blog). No other status words are documented.

**control_relay_health:** Critical errors put a red dot on the Dock icon (https://tailscale.com/blog/windowed-macos-ui-beta; https://tailscale.com/blog/macos-notch-escape). No relay or coordination-server status words are documented for the app.

**device_list:** A searchable list of tailnet devices and their connection status. Selecting a device opens a right-hand panel with IP addresses and connection status. One-click actions: copy MagicDNS name, copy IP, ping, and Taildrop file send (alpha) (https://tailscale.com/blog/windowed-macos-ui-beta; https://tailscale.com/blog/macos-notch-escape). Pinning: Devices, Exit Nodes and Services can be pinned to the top of their lists (App Store version notes, https://apps.apple.com/ca/app/tailscale/id1475387142, search snippet). Offline devices are implied by with their connection status but not stated. Default sort: unverified. No summary tiles are described.

**per_device_failure:** Ping is a one-click action in the device panel (blog). The wording the app shows for a ping result was not found; the CLI wording is in the CLI entry.

**app_lifecycle:** Runs alongside the menu bar app; it doesn't replace it, and can be opened from the Dock or Spotlight (https://tailscale.com/blog/windowed-macos-ui-beta; https://tailscale.com/blog/macos-notch-escape). The Dock icon stays by default; Hide Dock Icon removes it when the window closes (https://github.com/tailscale/tailscale/issues/17106). In one build, Cmd+W to close the window and then Quit fully quit Tailscale, while Quit with the window open kept the menu bar. That was reported as inconsistent (https://github.com/tailscale/tailscale/issues/17505), and the reporter said it was resolved by replacing the Quit Behavior dropdown with a Hide Dock Icon checkbox. Window-close behavior itself is not documented.

**notifications:** Users are advised to enable notifications, which Tailscale uses only to alert users to connectivity trouble (https://tailscale.com/blog/windowed-macos-ui-beta). The notch warning is a notification window (https://tailscale.com/blog/macos-notch-escape).

**sources:** - https://tailscale.com/blog/windowed-macos-ui-beta
- https://tailscale.com/blog/macos-notch-escape
- https://github.com/tailscale/tailscale/issues/17106
- https://github.com/tailscale/tailscale/issues/17505
- https://apps.apple.com/ca/app/tailscale/id1475387142 (search snippet only)

**confidence:** Fetched and quoted: windowed beta blog, notch blog, issues 17106 and 17505. Search snippet only: App Store notes. Not verified: default device sort, offline device rows, window-close behavior, ping result text in the app.

#### Tailscale: Windows: classic tray context menu and the windowed UI (WinUI 3, from v1.106; beta)

**main_status:** Windowed UI status wording was not found. The 1.106 blog image description mentions real-time device status only. A fixed 1.106.3 bug: the client could appear disconnected after starting, despite being connected (https://tailscale.com/changelog?version=1.106.4). Tray status words: not found in opened sources.

**control_relay_health:** 1.106.3 fixed a case where Tailscale could fail to apply DNS configuration and show a persistent health warning (https://tailscale.com/changelog?version=1.106.4). Device posture warnings and notifications are available in windowed mode (same changelog).

**device_list:** Windowed UI: a searchable list of devices on the tailnet, with an information pane per device showing MagicDNS name, Tailscale IPs and other details (https://tailscale.com/blog/windows-gui-features-1106). Compared with macOS, Windows lacks pinning devices to the top and drag-and-drop Taildrop (same blog). Tray: Network Devices submenu with My Devices and tagged devices; policy NetworkDevices (https://tailscale.com/docs/features/tailscale-system-policies). A user reported the tray device submenu's only action is copy IP (https://github.com/tailscale/tailscale/issues/13303, search snippet) and that devices are buried under Network Devices, My Devices (https://github.com/tailscale/tailscale/issues/3319, search snippet). Offline handling and sort: unverified.

**per_device_failure:** None found for Windows.

**app_lifecycle:** The windowed UI is on by default after install; the old right-click tray menu stays for quick actions (https://tailscale.com/blog/windows-gui-features-1106). Opt-out: TS_WINUI=0 at install, and the HideWindowedUI policy (https://tailscale.com/docs/install/windows; https://tailscale.com/docs/features/tailscale-system-policies). Tray entries named in policies: Admin Console, Preferences submenu, Network Devices, Exit Nodes, Update Tailscale. 1.106.4 added About... showing version information (changelog). The tray exit item (lowercase exit in the issue) leaves tailscaled running but disconnected when the GUI exits; a maintainer wrote: This is by design (https://github.com/tailscale/tailscale/issues/13479, dblohm7, 2024-09-24). A separate issue asks for services to stop on GUI exit and was answered as intentional (https://github.com/tailscale/tailscale/issues/17050, search snippet). Window-close behavior on Windows: unverified.

**notifications:** Device posture warnings and notifications in windowed mode (https://tailscale.com/changelog?version=1.106.4). Other notification types not verified.

**sources:** - https://tailscale.com/blog/windows-gui-features-1106
- https://tailscale.com/changelog?version=1.106.4
- https://tailscale.com/docs/install/windows
- https://tailscale.com/docs/features/tailscale-system-policies
- https://github.com/tailscale/tailscale/issues/13479
- https://github.com/tailscale/tailscale/issues/18846
- https://github.com/tailscale/tailscale/issues/13303 (search snippet only)
- https://github.com/tailscale/tailscale/issues/3319 (search snippet only)
- https://github.com/tailscale/tailscale/issues/17050 (search snippet only)

**confidence:** Fetched: 1.106 blog, changelog, install page, policy page, issues 13479 and 18846. Snippets only: issues 13303, 3319, 17050. Not verified: Windows status words, tray labels for Connect and Disconnect, close-window behavior, default device order.

#### Tailscale: Linux systray app (tailscale systray, beta; StatusNotifierItem over D-Bus)

**main_status:** Tray icon states from source: disconnected (default), loading (backend starting), connected (running, no exit node), exitNodeOnline, exitNodeOffline. Tooltip and title strings: Connected to %s (tailnet name), Connecting, Disconnected, Using exit node, Exit node offline (https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go). Menu: Connect (shown as disabled Connected while running) and Disconnect (shown while running).

**control_relay_health:** No error icon exists; errors are only logged (systray.go). No relay status in the menu.

**device_list:** No device list in the menu. The top item reads This Device: hostname (first Tailscale IP), or This Device: not connected (disabled). Account submenu lists profiles. Exit Nodes submenu: None, Recommended, Tailnet Exit Nodes header, (offline) suffix on offline nodes, Location-based Exit Nodes, Mullvad VPN, Best Available (systray.go). On GNOME the submenu depth is limited, so Mullvad selection stops at country level (https://tailscale.com/docs/features/client/linux-systray).

**per_device_failure:** Offline exit nodes get an (offline) suffix. No reason text is shown.

**app_lifecycle:** Started with tailscale systray. Autostart: tailscale configure systray --enable-startup=freedesktop or =systemd (1.96+). Do not run it with sudo; the command fails (linux-systray docs). Quit item tooltip: Quit the app. Quit and SIGINT/SIGTERM both call systray.Quit(); this stops only the tray, and the tunnel keeps running because the code never calls tailscaled to stop it (systray.go). A Rebuild menu item has the tooltip Fix missing menu items (systray.go). Needs D-Bus and a StatusNotifierItem host; GNOME needs the AppIndicator extension; XFCE is not supported (linux-systray docs).

**notifications:** Clipboard notification titled Copied Address for %v with the IP as body, 3-second timeout over D-Bus, sent when This Device is clicked (systray.go). Desktop notifications may be missing on non-Linux builds (linux-systray docs).

**sources:** - https://tailscale.com/docs/features/client/linux-systray
- https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go

**confidence:** Fetched: linux-systray docs and systray.go (via summarizer, quotes checked against the search snippet of the same file). Not verified: Windows tray labels, macOS tray labels.

#### Tailscale: CLI: tailscale status, status --json, ping, netcheck, down and up

**main_status:** Status column (cli/status.go): active with direct ip:port, or relay with the region code in quotes, or peer-relay address, then tx and rx byte counters; idle (no current traffic); - (no traffic ever); offline with a last-seen suffix; active peers that are offline get an offline suffix, e.g. active; relay "par"; offline, last seen 5m ago (https://github.com/tailscale/tailscale/issues/19981 comment). Health block: after the table, a # Health check: line and one # - message line per warning. The local machine is printed first (status.go).

**control_relay_health:** Health message example: Tailscale can't reach the configured DNS servers. Internet connectivity may be affected. The same messages appear under Health in status --json (https://github.com/tailscale/tailscale/issues/18146). Netcheck fields: UDP enabled, IPv4 and IPv6 public addresses, MappingVariesByDestIP, HairPinning, PortMapping (UPnP, NAT-PMP, PCP), Nearest DERP and per-relay DERP latency; a blank field means it was not measured. Netcheck is also shown on the admin Machines page for a selected machine (https://tailscale.com/docs/reference/tailscale-cli).

**device_list:** Columns: Tailscale IP, machine name, owner email, device OS, connection status. Self first; then peers sorted by DNS name, hostname, first Tailscale IP, public key (ipnstate.go SortPeers: no online-state or latency key). status --json exposes Peer[].Relay for relayed peers (CLI doc).

**per_device_failure:** Ping (DISCO by default): pong from NAME (IP) via DERP(tor) in 53ms while relayed, then via IP:port in 8ms once direct (https://tailscale.com/docs/reference/connection-types; https://tailscale.com/docs/reference/ping-types). It stops at the first direct path (--until-direct defaults to true). Default: 10 pings, 5s timeout (CLI doc). Failure output: ping "IP" timed out per try, then no reply (https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/ping.go, search snippet; issue 19981). The failure line gives no cause.

**app_lifecycle:** tailscale down: Disconnect from Tailscale. Running this command is the same as choosing to disconnect from or quit a Tailscale client. tailscale up with no flags reconnects (https://tailscale.com/docs/reference/tailscale-cli).

**notifications:** None.

**sources:** - https://tailscale.com/docs/reference/tailscale-cli
- https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/status.go
- https://github.com/tailscale/tailscale/blob/main/ipn/ipnstate/ipnstate.go
- https://tailscale.com/docs/reference/connection-types
- https://github.com/tailscale/tailscale/issues/19981
- https://github.com/tailscale/tailscale/issues/18146
- https://tailscale.com/docs/reference/ping-types (search snippet only)
- https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/ping.go (search snippet only)

**confidence:** Fetched: CLI doc, status.go, ipnstate.go, connection-types, issues 19981 and 18146. Ping strings are from the official docs snippets and ping.go snippet. Not verified: exact status line for a stopped or logged-out client.

#### Tailscale: Admin console: Machines page (web)

**main_status:** Row state is shown as Connected for online machines (third-party guides say so; not verified on Tailscale pages). Filter labels confirm the states: Currently connected and Not currently connected (https://tailscale.com/docs/features/access-control/device-management/how-to/filter). No summary count tile was found.

**control_relay_health:** Netcheck is shown for a selected machine (https://tailscale.com/docs/reference/tailscale-cli). Known disagreement: the admin page showed a machine as offline while its last-seen date was recent and the client was connected (https://github.com/tailscale/tailscale/issues/10026, 2023, search snippet). Per-row relay display: not found.

**device_list:** Columns: Machine, Addresses, Version, Last Seen (quoted from the page in https://github.com/tailscale/tailscale/issues/22411). Version replaced OS as a column heading in 2023 (https://tailscale.com/changelog, search snippet). Sorting: none; column headers are not clickable (issue 22411, opened 2026-11-15 by a user). Default order per that user: alphabetical by machine name within each group (user observation). Built-in ordering: exit nodes and servers with key expiry disabled sort to the top (issue 5812, search snippet). Search: one free-text term, case-insensitive, partial match over machine name, host name, Tailscale IP, creator, OS, client version. Filters: Property (Ephemeral node, Exit node, Subnet, Peer Relay, Tailscale SSH, Tailscale Funnel, Expiry disabled, Signing node); Last seen (Currently connected, Not currently connected, In the last N, Before the last N); Managed by (users and tags, multi-select); Shared; Disabled (Expired, Needs approval, User suspended, User needs approval, Locked out); Version (Is, Newer than, Older than, Update available, Security update available); OS (multi-select); OS Version; Auto-update; Posture identity. Filters combine with AND; values in one multi-select combine with OR (filter doc). Maintainer rationale against sorting (issue 2540, 2021): sorting gets tricky to implement and support, and is usually a proxy for finding a set of devices; sort by last seen usually means finding devices unused for a while.

**per_device_failure:** Health appears as filter categories (Expired, Needs approval, Update available, Security update available), not as per-row text. A posture-status view was added in a 2026 changelog entry (search snippet from a third-party mirror; unverified).

**app_lifecycle:** Not applicable (web page).

**notifications:** Not applicable.

**sources:** - https://tailscale.com/docs/features/access-control/device-management/how-to/filter
- https://github.com/tailscale/tailscale/issues/22411
- https://github.com/tailscale/tailscale/issues/2540
- https://github.com/tailscale/tailscale/issues/20976
- https://github.com/tailscale/tailscale/issues/5812 (search snippet only)
- https://github.com/tailscale/tailscale/issues/10026 (search snippet only)
- https://tailscale.com/changelog (search snippet only)
- https://tailscale.com/docs/reference/tailscale-cli

**confidence:** Fetched: filter doc, issues 22411 and 2540, 20976 (labels and date only). Snippets: 5812, 10026, changelog. Not verified: row status text and dot color on Tailscale pages; relay per device; whether the user-reported default order is what the page does.

#### Tailscale: iOS and Android apps (brief)

**main_status:** Status wording on mobile: not verified. The local web client (client/web) renders This device as Connected when the node status is Running and Offline otherwise (https://github.com/tailscale/tailscale/blob/main/client/web/src/components/views/home-view.tsx). That Connected means the client is running, not that peers are reachable.

**control_relay_health:** Not verified.

**device_list:** iOS: your device is shown at the top (https://tailscale.com/docs/concepts/ip-and-dns-addresses.md, search snippet). Android: current device shown first with no indicator (https://github.com/tailscale/tailscale/issues/19826, search snippet). Devices can be pinned on iOS, tvOS and Android (App Store notes). Shortcuts: Find Devices can filter by Is Online or Is Offline and take a sort-by option (https://tailscale.com/docs/features/mac-ios-shortcuts, search snippet). Design rule from 2021: the list should not shuffle; if a device goes offline it should go offline but its position should not change (https://github.com/tailscale/tailscale/issues/1809, comment of 2021-04-27). A staff reply in that thread describes a 5-second poll for online state.

**per_device_failure:** Not verified.

**app_lifecycle:** Disconnected state shows a blank page with a Connect button, not the device list (https://github.com/tailscale/tailscale/issues/12757, reported 2024-07-09). A staff member called the behavior an intentful design decision (same issue, 2024-07-10).

**notifications:** Not verified.

**sources:** - https://github.com/tailscale/tailscale/issues/1809
- https://github.com/tailscale/tailscale/issues/12757
- https://github.com/tailscale/tailscale/blob/main/client/web/src/components/views/home-view.tsx
- https://tailscale.com/docs/concepts/ip-and-dns-addresses.md (search snippet only)
- https://github.com/tailscale/tailscale/issues/19826 (search snippet only)
- https://tailscale.com/docs/features/mac-ios-shortcuts (search snippet only)
- https://apps.apple.com/ca/app/tailscale/id1475387142 (search snippet only)

**confidence:** Fetched: issues 1809 and 12757, home-view.tsx. Snippets: the rest. Mobile status words, relay display and notifications were not verified.

#### ZeroTier: Join status words (ZeroTier CLI docs) and the Central member list (web; not opened because it needs sign-in)

**main_status:** Join status words (https://docs.zerotier.com/cli): OK (You're up and running on this network!); REQUESTING_CONFIGURATION (Negotiating with the network Controller. This could take about a minute.); NOT_FOUND (Typo in the Network ID?); ACCESS_DENIED (You node needs to be Authorized on this network); PORT_ERROR (link to the port error FAQ). Desktop client wording: unverified.

**control_relay_health:** Per a ZeroTier discussion post, Central replaced the green ONLINE label and red timestamp with how long ago the member talked to the controller (https://discuss.zerotier.com/t/central-change-rollout-last-seen/12836; search snippet only, because the fetch redirected to zerotier.com). zerotier-cli peers columns: ver, role (LEAF or PLANET), lat, link (e.g. DIRECT), lastTX, lastRX, path (https://docs.zerotier.com/cli).

**device_list:** Central member list (not opened). A third-party mirror dashboard lists members with managed IP, online dot, last seen, client version and an unauthorized marker (https://github.com/Michallote/omarchy-zerotier-plugin, search snippet; third-party). Central sort controls: not verified. The user's reference to ZeroTier Central sorting could not be checked from public sources.

**per_device_failure:** Peer rows carry link type and latency (docs.zerotier.com/cli). Failure reasons per device: not verified.

**app_lifecycle:** Not verified.

**notifications:** Not verified.

**sources:** - https://docs.zerotier.com/cli
- https://www.zerotier.com/blog/a-first-look-at-zerotiers-new-central-updates
- https://discuss.zerotier.com/t/central-change-rollout-last-seen/12836 (search snippet only)
- https://github.com/Michallote/omarchy-zerotier-plugin (search snippet only)

**confidence:** Fetched: CLI docs and the Central blog (the blog has no member-list detail). Snippets: discuss post and the third-party dashboard. Central sorting and desktop wording: unverified.

#### Covee (third-party Mac client for self-hosted coordinator networks; used here as a Dock and quit comparator): macOS menu bar app and device list

**main_status:** Not documented.

**control_relay_health:** Not documented. If the connection stops for another reason it starts again by itself (https://covee.io/docs/devices.html).

**device_list:** With several networks connected, Devices lists each network's devices under the network name. No status words, sort order or search described (https://covee.io/docs/devices.html).

**per_device_failure:** Not described.

**app_lifecycle:** Covee is in the Dock only while one of its windows is open. Closing or quitting Covee leaves the Mac connected. Disconnect is how to leave a network. Menu bar: Networks (Connect, Leave), Add network, Disconnect, Devices, Use the network's gateway, exit node selection, Check for Updates (https://covee.io/docs/devices.html).

**notifications:** Not documented.

**sources:** - https://covee.io/docs/devices.html

**confidence:** Fetched: the vendor docs page (vendor claims, not independently checked). Not verified: any status or notification behavior.

**patterns:** - Show relay as an attribute of a connection, not as a device row. Tailscale's peer status shows a direct address, or a relay region code, or a peer-relay address on the peer's line; the relay is not a machine (https://tailscale.com/docs/reference/connection-types; https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/status.go). Fits the decision to take the lighthouse out of the device lists and give it its own network-header signal.
- Hover and detail on a peer as a live ping: each reply prints its path and latency, e.g. via DERP(tor) in 53ms and later via IP:port in 8ms, and the ping stops at the first direct path (https://tailscale.com/docs/reference/connection-types; https://tailscale.com/docs/reference/ping-types). Gives the direct vs relayed and latency detail the user asked for.
- One line per peer carries path, traffic and last-seen together (tx and rx counters, direct address or region, offline with last-seen suffix) (https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/status.go). Keeps the row short while still explaining the state.
- Severity tiers decide the surface. Tailscale's health model: SeverityHigh may raise a modal notification and change the menu bar icon to an exclamation mark; SeverityMedium is shown more visibly without a modal; SeverityLow lives only in Settings (https://pkg.go.dev/tailscale.com/health; https://github.com/tailscale/tailscale/releases/tag/v1.70.0). Only connectivity-affecting issues change the icon. This meets failures-are-logged and no clutter: most issues stay in logs and the debug view, and only the high tier interrupts.
- Health as a text list: # Health check: followed by # - message lines after the table, and a Health array in status --json (https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/status.go; https://github.com/tailscale/tailscale/issues/18146). Use the same list for the hopssh CLI and the logs.
- Critical errors as a Dock dot, with the detail one click away: a red dot on the Dock icon, errors at the bottom of the sidebar, and a debug window with the current errors and warnings plus a bug-report button (https://tailscale.com/blog/windowed-macos-ui-beta). Matches the failure-logging decision.
- Hidden debug menu behind a modifier key: Ctrl-click the tray icon on Windows, Option on macOS (https://tailscale.com/docs/reference/debug-menu; TestMenu policy in https://tailscale.com/docs/features/tailscale-system-policies). Keeps the default UI barebones, which the user likes.
- Separate verbs for leaving a network and quitting the app. Covee: Disconnect leaves the network, and closing or quitting leaves the Mac connected (https://covee.io/docs/devices.html). Tailscale's CLI calls tailscale down the same as disconnect or quit (https://tailscale.com/docs/reference/tailscale-cli). Label each action with what keeps running.
- Two valid Dock models, made explicit. Tailscale keeps the Dock icon by default and offers Hide Dock Icon (App Store 1.90.8 notes; HideDockIcon policy). Covee shows the Dock icon only while a window is open (https://covee.io/docs/devices.html). The Dock-only-while-open rule is the Covee model; a Settings checkbox like Tailscale's covers users who want it always.
- User pinning as an override of automatic order. Tailscale lets users pin devices to the top on macOS, iOS, tvOS and Android; the Windows windowed UI lacks it (App Store notes; https://tailscale.com/blog/windows-gui-features-1106). A user-owned pin works alongside an online-first default.
- Field-scoped filters plus one free-text search. Machines page filters combine with AND across fields and OR within a multi-select; one free-text term matches name, host name, IP, owner, OS and version (https://tailscale.com/docs/features/access-control/device-management/how-to/filter). Gives sort-by-attribute needs a filter-first path while the default stays stable.
- Health states as filters, not only as badges. Update available, Security update available, Expired, Needs approval and Locked out are filter categories on the Machines page (https://tailscale.com/docs/features/access-control/device-management/how-to/filter). Warnings become queryable.
- Relative last-seen instead of a binary online badge. ZeroTier Central shows how long ago a member talked to the controller instead of a green ONLINE label (https://discuss.zerotier.com/t/central-change-rollout-last-seen/12836, search snippet only). Keeps control-plane contact separate from reachability from here.
- Reason-specific status words with a next step. ZeroTier's join states each name a cause: ACCESS_DENIED needs authorization, NOT_FOUND suggests a typo in the network ID, PORT_ERROR links to a fix (https://docs.zerotier.com/cli). Use this shape for hover failure reasons on hopssh device rows.
- Network diagnostics in their own panel. Tailscale netcheck reports UDP reachability, whether NAT mapping varies by destination, hairpinning, port mapping, nearest relay and per-relay latency; the admin page shows it for a selected machine (https://tailscale.com/docs/reference/tailscale-cli). A natural source for a network-header or diagnostics panel.
- Name the endpoint and the likely cause in a coordination failure. Tailscale's health text for a control-plane TLS failure names the host and the likely cause (search snippet of https://github.com/tailscale/tailscale/issues/13643: could not establish an encrypted connection with controlplane.tailscale.com: likely intercepted connection). Model for lighthouse-unreachable wording.
- Offline items stay in menus with a suffix. Linux systray keeps offline exit nodes in the list with an (offline) suffix (https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go). Fits the rule that the desktop app lists offline devices too.
- A self row with a copy action. The Linux tray's This Device: hostname (IP) item copies the address and confirms with a 3-second Copied Address notification (https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go).
- Notify on connectivity trouble only, and let users silence the minor ones. Tailscale says it uses notifications only to alert users to connectivity trouble (https://tailscale.com/blog/windowed-macos-ui-beta), and a policy silences the copied-IP alert (https://tailscale.com/docs/features/tailscale-system-policies). For drop and recovery notifications, alert on transitions and keep a per-kind toggle.
- A tray status icon vocabulary of few states. The Linux tray uses five icon states (disconnected, loading, connected, exit node online, exit node offline) and no error icon; errors are logged (https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go). The menu bar icon is reserved for connectivity-affecting health only (https://github.com/tailscale/tailscale/releases/tag/v1.70.0).
- Update channel as a toggle in About. Tailscale's macOS standalone updates run through Sparkle, with an Update to unstable versions toggle in the About pane (UnstableUpdates policy); the Windows tray About... item shows the version (https://tailscale.com/docs/concepts/macos-variants; https://tailscale.com/docs/features/tailscale-system-policies; https://tailscale.com/changelog?version=1.106.4). Relevant to the self-hosted update source.
- Summary tiles were not found in Tailscale's windowed UI. Its sidebar is Devices, Exit Nodes and a few buttons, with a compact mini player (https://tailscale.com/blog/windowed-macos-ui-beta). Supports the user's dislike of repeated count tiles.

**anti_patterns:** - A status word derived from one signal that can be wrong. Tailscale showed active; relay par for peers while ping timed out three times and then printed no reply, and other peers answered; closed as fixed in 1.98.8 with no root cause given (https://github.com/tailscale/tailscale/issues/19981). The local web client's Connected is the node status Running (https://github.com/tailscale/tailscale/blob/main/client/web/src/components/views/home-view.tsx), a client-process state. Do not show connected from here based on control-plane or heartbeat contact alone.
- Two sources disagree with no reconciliation: the admin page showed a machine as offline with a recent last-seen date while the client was connected (https://github.com/tailscale/tailscale/issues/10026, search snippet, 2023).
- No sort on the device table. Tailscale's Machines columns (Machine, Addresses, Version, Last Seen) are not clickable and there is no sort control (https://github.com/tailscale/tailscale/issues/22411, opened 2026-11-15). Maintainers argued sorting is a proxy for search (https://github.com/tailscale/tailscale/issues/2540). This is the opposite of the user's decision to sort everywhere.
- The status column is the first thing a narrow layout hides. The admin console hides the connected status when the sidebar is open at narrower widths (https://github.com/tailscale/tailscale/issues/20976, 2026-08-24). Give the status dot a fixed-width column.
- Nested tray submenus that bury devices. All devices are buried under Network Devices, My Devices (https://github.com/tailscale/tailscale/issues/3319, search snippet). Tagged VPN entries flood the tagged-devices list (https://github.com/tailscale/tailscale/issues/11306, search snippet). A device submenu whose only action is copy IP (https://github.com/tailscale/tailscale/issues/13303, search snippet). GNOME's submenu depth cuts Mullvad selection to country level (https://tailscale.com/docs/features/client/linux-systray). Use a window list, not a flyout.
- An empty flyout with no reason. With every peer offline, hovering Network Devices on macOS showed nothing and no message (https://github.com/tailscale/tailscale/issues/8034, 2023). The suggested fix was an explicit No devices connected style message.
- A Quit or Exit label that hides what keeps running. The Windows tray exit item leaves tailscaled running and disconnected; a maintainer called it by design (https://github.com/tailscale/tailscale/issues/13479, 2024-09-24). A related request to stop services on GUI exit was answered as intentional (https://github.com/tailscale/tailscale/issues/17050, search snippet). If hopssh's Quit stops only the GUI and the agent keeps the mesh up, the label must say so.
- Quit behavior that depends on the order of actions. Cmd+W then Quit fully quit Tailscale, while Quit with the window open kept it in the menu bar (https://github.com/tailscale/tailscale/issues/17505, 2025-10). Keep one rule for closing the window versus quitting.
- A Dock icon that outlives its reason. The Dock icon stayed after the Settings window closed (https://github.com/tailscale/tailscale/issues/17106), and a bug showed it for users without the windowed UI (https://github.com/tailscale/tailscale/issues/17634, search snippet). The Dock-only-while-the-window-is-open rule avoids this, but every close path must clear it.
- Hiding the device list when disconnected. The iOS and Android apps show a blank page with a Connect button instead of the devices (https://github.com/tailscale/tailscale/issues/12757). This conflicts with the desktop rule that offline devices stay listed.
- Warnings that do not clear or ignore the user's config. A DNS health warning fired with MagicDNS off and for valid queries, and Tailscale hid it in the UI (https://github.com/tailscale/tailscale/issues/18146). A DNS warning stayed after the config failed to apply, fixed in 1.106.3 (https://tailscale.com/changelog?version=1.106.4). Warnings must clear themselves and respect the chosen config.
- Online-first sort that moves rows on every status flip. Tailscale's 2021 Android design rule: a device that goes offline should go offline but its position should not change (https://github.com/tailscale/tailscale/issues/1809). The user's online-first default will move rows when devices flip. Decide whether to re-sort on refresh or on window open, and change the dot in place.
- Terse failure text with no cause. ping "IP" timed out followed by no reply names no cause; the cause has to come from netcheck or the logs (https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/ping.go; https://github.com/tailscale/tailscale/issues/19981). The hover should carry the specific reason.
- Tray-only surfaces have hard limits. GNOME needs the AppIndicator extension, XFCE is unsupported, sudo breaks the app, and submenu depth is restricted (https://tailscale.com/docs/features/client/linux-systray). Keep the main window as the complete surface and treat the tray as a shortcut.
- Feature parity drift between OSes. The Windows windowed UI lacks device pinning and drag-and-drop Taildrop that macOS has (https://tailscale.com/blog/windows-gui-features-1106). Plan per-OS feature lists in the same release notes.

**Source check:**

**confirmed:** - Policy page https://tailscale.com/docs/features/tailscale-system-policies confirms the policy names and what they control: StartOnLoginMenuItem (Start on Login item), TailscaleStartOnLogin (the first time the app opens on a Mac it installs a login helper), HideDockIcon, UpdateMenu (Update Available on macOS standalone), RunExitNode, ResetToDefaults, ManageTailnetLock, VPNOnDemandSettings, TestMenu, and the Windows AdminConsole, NetworkDevices and PreferencesMenu items.
- Menu bar exclamation mark for connectivity-affecting health, and health notifications in the macOS client menu: https://github.com/tailscale/tailscale/releases/tag/v1.70.0
- Severity tiers match the Go health package: SeverityHigh may trigger a modal notification, SeverityMedium is shown more visibly with no modal, SeverityLow appears only in a Settings window: https://pkg.go.dev/tailscale.com/health
- Issue 17106 confirms the Settings... item, the Redesigned MacOS Client UI feature preview name (Oct 24 2025 comment), and that the Dock icon stays after the Settings window closes. Issue 17505 confirms Cmd+W then Quit fully quits while Quit with the window open kept the menu bar, and that an Oct 10 2025 comment says a newer unstable build replaced the Quit Behavior dropdown with a Hide Dock Icon checkbox.
- Issue 8034 (opened May 3 2023, still open) confirms the reporter expected a flyout listing devices and proposed the wording 'No devices connected': https://github.com/tailscale/tailscale/issues/8034
- Issue 18146 confirms the health text 'Tailscale can't reach the configured DNS servers. Internet connectivity may be affected.', that it appears in tailscale status --json as Health, and that the UI hid the warning: https://github.com/tailscale/tailscale/issues/18146
- CLI doc https://tailscale.com/docs/reference/tailscale-cli confirms: tailscale down is the same as disconnecting or quitting; the status columns (Tailscale IP, machine name, owner email, device OS, connection status); --json; ping defaults of 10 pings, 5s timeout and --until-direct defaulting to true; the netcheck fields; and netcheck is shown for a selected machine on the admin Machines page.
- Windowed macOS UI blog https://tailscale.com/blog/windowed-macos-ui-beta confirms: available from v1.88 and 'very much in beta'; errors at the bottom of the sidebar with a debug window from the error or ladybug icon; critical errors as a red Dock dot; notifications used only for connectivity trouble; one-click copy MagicDNS, copy IP, ping and Taildrop (alpha); the windowed app runs alongside the menu bar app.
- Notch blog https://tailscale.com/blog/macos-notch-escape confirms the windowed UI is on by default from 1.96.2 and that it runs alongside the menu bar app, reachable from the Dock or Spotlight. 'Sneaky! The Tailscale icon is hiding behind the notch' is alt text of an image, not body copy.
- macOS variants page https://tailscale.com/docs/concepts/macos-variants confirms the standalone variant updates through Sparkle.
- Windows: https://tailscale.com/blog/windows-gui-features-1106 confirms the windowed UI is on by default after install, the old right-click tray menu remains, the searchable device list with a per-device pane, pinning and drag-and-drop Taildrop are missing on Windows, and the UI is beta. https://tailscale.com/docs/install/windows confirms TS_WINUI=0 at install and the HideWindowedUI policy.
- Changelog https://tailscale.com/changelog?version=1.106.4 confirms the 1.106.3 fixes (client appearing disconnected after start; DNS config failing to apply with a persistent health warning), device posture warnings in windowed mode, and the 1.106.4 About... tray item.
- Issue 13479 (dblohm7, 2024-09-24, 'This is by design') and issue 17050 (nickkhyl, 2025-09-07, 'expected and intentional') confirm the tray Exit leaves tailscaled running and that the maintainers call this intentional.
- Linux systray https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go and https://tailscale.com/docs/features/client/linux-systray confirm: five icon states with tooltips (Disconnected, Connecting, Connected to %s, Using exit node, Exit node offline); no error icon; Connect is retitled Connected and disabled while running; 'This Device: not connected' is disabled when there is no IP; Quit and SIGINT/SIGTERM only call systray.Quit(), so tailscaled keeps running; the Copied Address notification body is the IP, sent from the This Device item after a successful clipboard write, with a 3 s timeout; exit-node submenu labels; GNOME submenu depth limit; XFCE unsupported; sudo fails; freedesktop autostart needs 1.96 or later.
- Peer ordering and local-row placement in https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/status.go and https://github.com/tailscale/tailscale/blob/main/ipn/ipnstate/ipnstate.go: the local machine prints first; peers sort by DNS name, hostname, first Tailscale IP, then public key; online state and latency are not sort keys.
- Issue 19981 (https://github.com/tailscale/tailscale/issues/19981) confirms the 'active; relay "par"' status line alongside ping timed out and no reply; affected 1.98.5, fixed in 1.98.8, closed 2026-07-24 with no separate root-cause statement.
- ping.go failure strings ('ping "IP" timed out', 'no reply') carry no cause, and the default ping type is DISCO: https://github.com/tailscale/tailscale/blob/main/cmd/tailscale/cli/ping.go and https://tailscale.com/docs/reference/ping-types.
- Filter doc https://tailscale.com/docs/features/access-control/device-management/how-to/filter confirms the option labels, AND across fields and OR within a multi-select, and one free-text search over name, host name, IP, creator, OS and client version. It mentions no sort control.
- Issue 22411 (opened 2026-11-15, open) confirms the Machines columns (Machine, Addresses, Version, Last Seen), that headers are not clickable, and the reporter's default order (tagged devices first, then own devices, alphabetical within each group). Issue 2540 quotes the maintainer rationale against sorting, which was originally written in #2537.
- Issue 1809 (Android) confirms the 2021-04-27 rule that a device going offline 'should go offline, but its position shouldn't change', and the 5-second poll plan. Issue 12757 confirms the iOS and Android disconnected screen is a blank page with a Connect button and was called intentional on 2024-07-10.
- home-view.tsx (https://github.com/tailscale/tailscale/blob/main/client/web/src/components/views/home-view.tsx) renders 'Connected' only when node.Status === 'Running', otherwise 'Offline'.
- ZeroTier CLI page https://docs.zerotier.com/cli confirms the join status words (OK, REQUESTING_CONFIGURATION, NOT_FOUND, ACCESS_DENIED, PORT_ERROR) and the peers column headings.
- Covee docs https://covee.io/docs/devices.html confirm: Dock icon only while a window is open; closing or quitting leaves the Mac connected; Disconnect is how to leave a network; Networks, Add network, Devices, gateway, exit node and Check for Updates in the menu bar.
- Issue checks that back the anti-pattern claims: 10026 (2023-10-31, admin shows offline with recent last-seen, no maintainer diagnosis); 3319 (2021-11-16, devices nested under Network Devices > My Devices); 13303 (2024-08-28, submenu's only action is copy IP); 11306 (2024-02-29, Windows tray only, Mullvad entries flood Tagged Devices); 13643 (health text names controlplane.tailscale.com and 'likely intercepted connection'); 17634 (closed 2025-10-30; Dock icon while Settings is open is 'the intended effect'); 5812 (2022-11-01 comment: exit nodes and key-expiry-disabled servers sort to the top); 19826 (opened 2026-05-21, Android shows current device first with no indicator).
- iOS device is always shown at the top (https://tailscale.com/docs/concepts/ip-and-dns-addresses.md). Find Devices can filter by Is Online or Is Offline and takes sort-by and limit options (https://tailscale.com/docs/features/mac-ios-shortcuts).
**corrected:** - Ping example numbers are wrong. The finding's 'via DERP(tor) in 53ms, then via IP:port in 8ms' does not appear on https://tailscale.com/docs/reference/connection-types or https://tailscale.com/docs/reference/ping-types. connection-types shows 'via DERP(nyc) in 38ms' then 'via 140.82.13.138:41641 in 35ms'; ping-types shows 'via DERP(nue) in 20ms', 'via DERP(iad) in 39ms', 'via 203.0.113.5:37597 in 41ms' and peer-relay lines. The line format is right; the numbers and the stop-at-first-direct claim are not from those pages. The stop behaviour comes from the CLI --until-direct flag (default true) on the CLI doc.
- App Store version attribution is wrong. The Hide Dock Icon note (quoted as 'lets you remove the Tailscale icon from the macOS dock') is under version 1.90.4 (29/10/2025), not 1.90.8; 1.90.8 is a Peer Relays panic fix. The windowed UI generally-available note is 1.96.2 (27 Mar), not 1.90.8. The 'when the client window is closed' wording is in Tailscale's October 2025 product update, https://tailscale.com/blog/october-25-product-update. Source: https://apps.apple.com/iq/app/tailscale/id1475387142.
- Debug menu gesture wording is loose. https://tailscale.com/docs/reference/debug-menu says hold OPTION and select the menu bar icon on macOS, and hold CTRL and select the system tray icon on Windows. 'Ctrl-click' and 'Option-click' are shorthand.
- Tray item label: the Linux systray Rebuild item is labelled 'Rebuild menu' (tooltip 'Fix missing menu items'), not 'Rebuild'. Source: https://github.com/tailscale/tailscale/blob/main/client/systray/systray.go
- UnstableUpdates location is only partly supported. The policy page says the toggle is presented in the Settings UI; 'About pane' appears only in a screenshot caption on https://tailscale.com/docs/features/tailscale-system-policies. The 'Update to unstable versions' label is not on https://tailscale.com/docs/concepts/macos-variants.
- The Windows tray 'My Devices' and 'tagged devices' entries are not in the NetworkDevices policy description (it mentions neither). They come from issues 3319 and 11306. 11306 is Windows-only, not macOS.
- Issue 2540 attribution: the maintainer rationale against sorting is quoted from #2537 inside #2540 (a 2021 typeahead-search request by rosszurowski). It is not a statement made in 2540 itself.
- CLI and JSON attribution: status --json fields Relay, PeerRelay, CurAddr, Online, LastSeen (PeerStatus) and Health []string (Status) are declared in https://github.com/tailscale/tailscale/blob/main/ipn/ipnstate/ipnstate.go, not on the CLI doc page, which does not mention Peer[].Relay. In status.go, the '-' column means an inactive, online peer with no traffic, not 'no traffic ever'. The offline suffix appears only on the idle and offline variants, not on active rows.
- Issue 8034 nuance: the issue says the reporter expected a flyout listing devices and proposes 'No devices connected'. It does not say an empty flyout appeared or that offline peers are excluded from the flyout.
- Issue 18146 timeline: the report was with MagicDNS disabled, but the reporter later said MagicDNS was enabled and the client-side 'Use Tailscale DNS' was off. The maintainer said the warning would be suppressed when MagicDNS is off. It was closed 2026-01-13, a March 2026 update says v1.96.2 fixed it, and later comments say it persists in some setups. The 1.106.3 DNS fix in the changelog is a separate Windows entry.
- Issue 17106 version range: the page names 1.88.1 and 1.90.1 (and a 1.89.207 dev package). '1.88 to 1.90' is an approximation the page does not state.
- Issue 18846 is cited but does not support the windowed-UI claims. It is a March 2026 report whose maintainer reply says the Windows client has no windowed UI, which conflicts with the 1.106 windowed UI in the blog. Do not cite it for the windowed UI. Source: https://github.com/tailscale/tailscale/issues/18846
**still_unverified:** - macOS menu labels Connect, Disconnect and Quit: not confirmed by any opened source. 'Quit' appears only in the reporter's words in issue 17505; 'Settings...' is confirmed in 17106. Status words in the macOS menu are also unconfirmed.
- macOS 'Update to unstable versions' toggle label, and whether 'Update Available' is a standalone-only menu item (the policy page supports standalone-only for UpdateMenu, but not the About-pane label).
- Device pinning on iOS, tvOS and Android: the App Store notes were not checked for these platforms. Pinning on macOS is confirmed (1.104.1 note).
- ZeroTier Central change from the ONLINE label and red timestamp to a 'last seen' display: the source discuss.zerotier.com/t/central-change-rollout-last-seen/12836 is unreachable (it redirects to the zerotier.com homepage), and the ZeroTier blog has no such detail. A third-party issue, https://github.com/dec0dOS/zero-ui/issues/40 (2022), says Central shows last seen, which is weak support only. Drop the claim or source it differently; the 'relative last-seen' pattern depends on it.
- Admin Machines page row text 'Connected' for online machines: not found on any Tailscale page; only the 'Currently connected' and 'Not currently connected' filter labels are confirmed.
- Windows tray labels for Connect and Disconnect, and window-close behaviour on Windows: not verified.
- Default device sort in the macOS windowed UI and the Machines page default order (the latter is a single user report in 22411): not verified against Tailscale documentation.
- Mobile status wording, relay display and notifications on iOS and Android: not verified.

### zerotier-netbird

#### ZeroTier: macOS menu bar app (ZeroTier One; UI source is zerotier/DesktopUI, which also builds for Windows)

**main_status:** No overall status word in the menu. Per network the menu shows the raw service string as 'Status: {status}'; values read in source are OK, REQUESTING_CONFIGURATION and AUTHENTICATION_REQUIRED. Node-level ONLINE / OFFLINE / TUNNELED exists only in zerotier-cli info. The source builds the network section only when client.is_online() is true, so no network rows are shown while offline (read from the first ~1000 lines of src/main.rs only).

**control_relay_health:** Not shown as a label in the menu. The tray icon is picked by platform, not status: tray_icon_name() returns trayIconTemplate.pdf on macOS and 'The icon is not chosen by status' (DesktopUI src/main.rs). DesktopUI issue 26 (opened 2022-03-01, no maintainer reply on the page) asks for a warning icon because 'ZeroTier had quietly gone into the Offline state'.

**device_list:** The menu lists joined networks as submenus titled '{nwid} {name}' with rows 'Network ID', 'Allow Managed Addresses', 'Allow Assignment of Global IPs', 'Allow Default Route Override', 'Allow DNS Configuration', 'Status:', 'Managed Addresses', 'Managed Routes' and 'Disconnect'. Saved networks offer 'Reconnect' and 'Forget'. An empty list shows '(no networks joined)'. The top item 'My Address: {address}' copies the node address. No peer or member list appears in the menu; member lists are in the web console.

**per_device_failure:** None in the menu. Per-peer link (DIRECT / RELAY) and latency exist only in zerotier-cli peers (see the root connectivity entry).

**app_lifecycle:** The menu bar app is 'a separate process from the system service that makes ZeroTier work'; 'You can quit the menubar app from it's menu and the system service will continue to run' (docs.zerotier.com/faq/macos-applaunch). The service is a launchd job (/Library/LaunchDaemons/com.zerotier.one.plist), stopped and started with launchctl (same page). The login option is 'Start UI at Login ' with a trailing space, in the macOS block of DesktopUI main.rs; a third-party Stratospherix page calls it 'Start UI at Login' under 'Preferences...'. Dock behaviour: not stated in any source I opened (unverified). The macOS Quit label was not in the source I read (unverified). Known breakage: on macOS 26.x the GUI launched but 'The menu bar icon is never displayed' while the daemon worked (ZeroTierOne issue 2603).

**notifications:** No connection up/down notifications. DesktopUI notify() is used only for copy confirmations ('Copied this node's ZeroTier address to clipboard.', 'Copied network ID to clipboard.', 'Copied managed route to clipboard.'); the title is 'ZeroTier'. Request ZeroTierOne issue 1858 (2023-01-24) asked to 'notify if connection is either up or down'. It was declined on 2023-01-27 for five reasons: security, complexity, maintenance across OSes, 'expose as few knobs as possible', and an existing alternative of polling the JSON output.

**sources:** - https://docs.zerotier.com/faq/macos-applaunch
- https://github.com/zerotier/DesktopUI
- https://github.com/zerotier/DesktopUI/blob/main/src/main.rs
- https://github.com/zerotier/DesktopUI/issues/26
- https://github.com/zerotier/ZeroTierOne/issues/1858
- https://github.com/zerotier/ZeroTierOne/issues/2603
- https://github.com/zerotier/ZeroTierOne/issues/1445
- https://www.stratospherix.com/support/how-to-install-zerotier-on-mac.php

**confidence:** High for the menu bar / service split, the absence of connection notifications, and the platform-chosen icon (docs and source). Partial: DesktopUI main.rs was read only up to about line 1000 through a summarising fetch, so Quit, click and close behaviour are unverified. Dock behaviour unverified. The Stratospherix page is third-party.

#### ZeroTier: Windows tray UI (same DesktopUI codebase; its README says 'Only macOS and Windows are currently supported')

**main_status:** No overall status word. The tray's Node ID shows 'Unknown' when the service is not running: 'Is the Windows ZeroTier tray app saying Unknown for the Node ID? That means the ZeroTier One system service isn't running' (docs.zerotier.com/windows-unknown-node-id). Other causes given: an old authtoken.secret, and IP Helper holding port 9993 (zerotier.is/en/posts/windows-tray-closes). Per-network status is the raw service string, as on macOS.

**control_relay_health:** Only service reachability is visible (Node ID Unknown). The root link (ONLINE / OFFLINE / TUNNELED) is not shown in the tray in the source I read; the user must run zerotier-cli info. The zerotier.is page advises checking 'zerotier-cli status' in an administrator terminal to tell whether the service or only the window is broken.

**device_list:** Same menu as macOS (DesktopUI main.rs): 'Join New Network...', per-network submenus with the raw Status line, 'Disconnect', saved networks with 'Reconnect' and 'Forget', and '(no networks joined)'. No device list in the tray. The Windows block also has the 'Start UI at Login ' checkbox.

**per_device_failure:** None in the tray.

**app_lifecycle:** 'The window and the background service are two programs. With the window gone the network may still work.' 'The service runs in the background and the window is only a remote control' (zerotier.is/en/posts/windows-tray-closes). Quit from the tray is 'Right-click the ZeroTier tray icon. Press Quit' (user-reported steps, ZeroTierOne issue 1445; the label is not in the source excerpt). The icon can sit under the overflow arrow: the page says 'Under the small arrow' and 'No icon does not mean broken'. The GUI setting 'Launch ZeroTier On Startup' does not control the service, which starts at boot regardless (issue 1445).

**notifications:** Same as macOS: copy confirmations only. The request for connection-state notifications (issue 1858) was declined.

**sources:** - https://docs.zerotier.com/windows-unknown-node-id
- https://zerotier.is/en/posts/windows-tray-closes/
- https://github.com/zerotier/DesktopUI
- https://github.com/zerotier/DesktopUI/blob/main/src/main.rs
- https://github.com/zerotier/ZeroTierOne/issues/1445
- https://docs.zerotier.com/cli/

**confidence:** High for the docs (window vs service, Node ID Unknown). Medium for the menu strings, which come from a partial source read. The Quit label is from a user's issue report, not the code.

#### ZeroTier: Web console members list: New Central 'Member Devices' tab (central.zerotier.com) and Legacy Central 'Members' section (my.zerotier.com)

**main_status:** No network-level status word. The official docs name these member states and actions: 'Not Authorized' status; Authorize, Deauthorize and Reject in the three-dot menu; a banner for pending devices; a 'Show Rejected Devices' toggle (docs.zerotier.com/networks). Legacy: an 'Auth' checkbox per row; a 'Hidden' checkbox shows hidden devices (same page). The 'Last Seen' status words (ONLINE, OFFLINE, RELAYED, CONTROLLER) come only from third-party clones of the legacy table, not from ZeroTier's own console: zero-ui shows 'ONLINE' in green, 'CONTROLLER', 'OFFLINE' with a red relative time, and 'RELAYED' in a fallback branch. ztnet uses ONLINE or offline-plus-time for Central networks and Relayed / DirectLAN / DirectWAN only for local controllers.

**control_relay_health:** Member online is derived from the controller's lastSeen time, not a live probe. ztnet's Central branch: 'Last seen within 5 minutes: ONLINE' (memberHeaderColumns, opened). A search-result README for a Central integration describes the same rule ('less than 5 minutes old, on the clock of Central'). The member API returns id, lastSeen, physicalAddress, ipAssignments and name, and does not document an 'online' field (docs.zerotier.com/api-central-examples). The console cannot show whether this node can reach the network from here.

**device_list:** Legacy columns in zero-ui (opened): Auth checkbox, Address, Name/Description (editable), Managed IPs, Last Seen (status), Version / Physical IP / Latency, Settings. No OS column, no Architecture column, no sort, filter or search controls; no column is sortable, so rows keep API order; the list refreshes every 30 seconds with a refresh button. ztnet (opened) adds a Notations column and a hex ID column; Physical IP sorts descending first; IP assignments sort by address; the actions column is not sortable; it has no OS column. New Central says 'ZT IP' where legacy says 'Managed IPs' (zerotier.is/en/posts/new-or-legacy-central). In no source I opened did I find OS or Architecture columns, a default sort, or search for ZeroTier's own console, so the brief's column list is unconfirmed.

**per_device_failure:** In zero-ui, physical IP, version and latency show only when the member is online; offline members show the relative last-seen time. In ztnet, offline local members grey out the address, and a 'Relayed' status carries a tooltip. These are clone behaviours, not confirmed for ZeroTier's console.

**app_lifecycle:** Web only. New Central is central.zerotier.com; Legacy Central is my.zerotier.com (docs.zerotier.com/networks). A 'Create A Network' vs 'Comes with the organization' wording difference is listed on the zerotier.is comparison page.

**notifications:** A changelog entry (search result, not opened) lists webhooks 'to receive real-time notifications about events in your organization' (docs.zerotier.com/changelog). No in-console notifications found.

**sources:** - https://docs.zerotier.com/networks/
- https://docs.zerotier.com/api-central-examples/
- https://zerotier.is/en/posts/new-or-legacy-central/
- https://github.com/dec0dOS/zero-ui/blob/6c2654ea/frontend/src/components/NetworkMembers/NetworkMembers.jsx
- https://github.com/sinamics/ztnet/blob/241832d8/src/components/networkByIdPage/table/memberHeaderColumns.tsx
- https://github.com/guim31/gladys-zerotier (search snippet only)
- https://docs.zerotier.com/changelog/ (search snippet only)

**confidence:** Medium-low. Official docs give no column, sort or status detail. Column and status behaviour comes from two third-party clones of the legacy console, read from source. OS and Architecture columns, sorting and search on ZeroTier's own console are unconfirmed.

#### ZeroTier: Node connectivity to root infrastructure: zerotier-cli info (status line), zerotier-cli listnetworks / join (per-network state) and zerotier-cli peers (per-peer table)

**main_status:** zerotier-cli info prints '200 info <address> <version> ONLINE' (or OFFLINE or TUNNELED). ONLINE: 'The client is able to communicate with the global root infrastructure.' OFFLINE: 'Unable to contact the root infrastructure but will continue retrying.' TUNNELED: 'Unable to communicate over UDP/9993, ZeroTier is now using a TCP fallback relay.' Conflict: the connection-issues FAQ says the status 'eventually says RELAY instead of ONLINE if UDP traffic is blocked', while the CLI doc says TUNNELED. Treating the CLI doc as current is an inference.

**control_relay_health:** The root link is that one word. Per-network join states from join / listnetworks: OK ('Up and running on the network'), REQUESTING_CONFIGURATION ('may take about a minute'), NOT_FOUND ('Likely a typo in the network ID'), ACCESS_DENIED ('Node must be authorized in Central'), PORT_ERROR. A stopped service shows Node ID 'Unknown' in the GUI (docs.zerotier.com/windows-unknown-node-id). Reading 'join OK plus ONLINE' as 'network connected' is my inference.

**device_list:** zerotier-cli peers columns: <ztaddr> <ver> <role> <lat> <link> <lastTX> <lastRX> <path>. role is LEAF (devices, controllers) or PLANET (roots). listpeers covers peers the service has 'recently (within the past 30 minutes or so) communicated with', which the docs say are 'typically either root servers or network controllers'. Roots and devices share one table, told apart only by the role column.

**per_device_failure:** link is DIRECT or RELAY. The FAQ says RELAY means 'packets are bouncing through our root servers because a direct connection between peers cannot be established', with 'increased latency and possible packet loss'. Many RELAY rows mean the node 'is having a hard time'; RELAY to PLANETs means 'the node is having a very hard time. UDP traffic may be blocked' (faq/relaying, faq/connectionissues). The unit of lat is not documented. -j gives raw JSON. The docs say 'Unfortunately you need to use the CLI to troubleshoot'.

**app_lifecycle:** The root link lives in the daemon, not in the menu bar app, so it stays up after the menu bar app quits (docs.zerotier.com/faq/macos-applaunch).

**notifications:** None (see issue 1858, declined 2023-01-27).

**sources:** - https://docs.zerotier.com/cli/
- https://github.com/zerotier/ZeroTierOne/blob/main/doc/zerotier-cli.1.md
- https://docs.zerotier.com/faq/connectionissues/
- https://docs.zerotier.com/faq/relaying/
- https://docs.zerotier.com/faq/macos-applaunch
- https://docs.zerotier.com/windows-unknown-node-id

**confidence:** High for the CLI doc and FAQs (opened). The FAQ-versus-CLI wording conflict is flagged. Latency units are unverified.

#### NetBird: Desktop app main window (Wails v3, from v0.75.0, replacing the older Fyne tray app): Default view and Advanced view with a Peers tab

**main_status:** Default view is 'a compact layout that keeps the essentials front and center': active profile, connection status, hostname, NetBird IP and exit node (netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app). App status words from the client locale (main branch): 'Connected', 'Connecting', 'Disconnected', 'Login required', 'Login failed', 'Session expired', 'Not running', 'No access', 'Error'. Session line: 'Session expires in {remaining}'. Docs: 'Click Connect in the main window or tray menu.'

**control_relay_health:** The Default view shows connection status only. Management, signal and relay health are not in the desktop docs I read; they are in netbird status (see the CLI entry). An older build showed an error notification 'Connection to service lost' (discussion 6195, v0.71.2, macOS). Not verified in v0.75.

**device_list:** Advanced view, Peers tab: 'lists the peers in your network'. Per-row fields: peer name, NetBird IP, availability and current connection latency. Search: 'Search by name or IP, or filter the list down.' No sort is mentioned. Idle and offline peers are listed, as grey dots (issue 7018). The detail panel shows 'status, NetBird address, route and connection details, and group membership'. Default order is not documented.

**per_device_failure:** One grey dot covers both idle (lazy-connection) and disconnected peers. Issue 7018 says that, with lazy connections, 'most of the peer list turns gray'. Maintainer reply dated 2026-08-01: 'idle peers are indistinguishable from disconnected peers'. The request moved to Discussion 7685 on 2026-09-25. The stated purpose of the row is 'a healthy direct connection from a slow or unreachable device at a glance'. Direct versus relayed is not shown on the row in what I read (only in the CLI). No hover reason is documented.

**app_lifecycle:** macOS: 'On macOS, the Dock icon only appears while an app window is open' (v0.75 article). Closing the window 'only hides it while the daemon and network connection continue running' (docs.netbird.io/client/desktop-app). Quit: tray item 'Quit NetBird' disconnects the daemon before the app exits, unless 'Stay Connected After Quitting' is on in Settings → General (off by default; needs client v0.76.2 or later). 'Launch NetBird UI at Login' 'controls only whether the graphical interface opens'; 'Connect on Startup' controls whether the background service reconnects. A fresh install enables launch-at-login once; upgrades keep the user's setting. Selecting a profile connects at once. A first-run welcome flow exists.

**notifications:** Settings → General has a 'Desktop Notifications' toggle, 'Stay Connected After Quitting' and display language. OS notifications: 'Session expires soon' with body 'Your NetBird session expires in {remaining}. Click Extend now to renew.' and buttons 'Extend now' and 'Dismiss'; 'NetBird session expired'; 'NetBird update available' (with 'Your administrator requires this update.' when enforced); 'NetBird settings updated' for IT policy; 'Failed to connect' and 'Failed to disconnect'. No peer-down or network-recovery notification found.

**sources:** - https://docs.netbird.io/client/desktop-app
- https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app
- https://github.com/netbirdio/netbird/releases/tag/v0.75.0
- https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/i18n/locales/en/common.json
- https://github.com/netbirdio/netbird/issues/7018
- https://github.com/netbirdio/netbird/discussions/6195
- https://github.com/netbirdio/netbird/issues/3634
- https://docs.netbird.io/manage/peers/lazy-connection

**confidence:** High for the opened docs and locale strings. Medium for the v0.75 layout, which comes from a vendor article. Peer columns beyond name, IP, availability and latency are not documented.

#### NetBird: Tray (systray) icon and menu on macOS, Windows and Linux (client/ui/tray.go, Wails v3)

**main_status:** A status dot sits beside the tray icon: 'Green when connected. Yellow when you need to log in. Grey when disconnected.' The status row uses the locale keys 'Connected', 'Connecting', 'Disconnected', 'Login required', 'Login failed', 'Session expired', 'Not running', 'No access' and 'Error'. Tooltip: 'NetBird'. The older Fyne build set the tooltip to 'NetBird (Connected)' (client/ui/client_ui.go in a search snippet, not opened).

**control_relay_health:** Daemon-side status only. 'Not running' and 'No access' describe a service that cannot be reached (locale). Failure reasons are not in the tray; they appear in netbird status.

**device_list:** No peer list in the tray. Items (keys resolved from common.json): 'Open NetBird', 'Connect' / 'Disconnect', 'Profiles' with 'Manage Profiles', 'Exit Node', 'Resources', 'Settings...', 'Create Debug Bundle', 'Help & Support' (submenu: 'GitHub', 'Documentation', 'Troubleshoot'), 'Download latest version' or 'Install version {version}', 'GUI: {version}', 'Daemon: {version}' and 'Quit NetBird'.

**per_device_failure:** None.

**app_lifecycle:** The status row is disabled on macOS and Linux, so the greyed label reads as not clickable; it stays enabled on Windows because disabling it 'would desaturate the coloured status dot' (tray.go comment). The tray click binding is a no-op on macOS, because binding it to open the menu would freeze the tray (a paraphrase from a summarising fetch). 'Quit NetBird' disconnects by default (docs.netbird.io/client/desktop-app).

**notifications:** The 'Desktop Notifications' toggle is in Settings → General. Discussion 6195 (posted 2026-05-18, comment 2026-05-19, unanswered): on macOS 0.71.2, 'Connection to service lost' still appeared with notifications off because the call bypassed the toggle. A Windows report says notifications still showed after DisableNotifications was set. Session-expiry notifications carry an 'Extend now' action.

**sources:** - https://github.com/netbirdio/netbird/blob/aa0f5696/client/ui/tray.go
- https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/i18n/locales/en/common.json
- https://docs.netbird.io/client/desktop-app
- https://github.com/netbirdio/netbird/discussions/6195
- https://github.com/netbirdio/netbird/issues/3634

**confidence:** High for the locale strings and the tray code as far as it was read. The tray.go file is a dated snapshot at commit aa0f5696, not main. The tray-click remark is a paraphrase.

#### NetBird: Web dashboard Peers page

**main_status:** Page title 'Peers' with the description 'User devices and headless machines, such as servers and autonomous agents, connected to your network.' (dashboard source, opened). Since dashboard v2.39, 'User Devices' and 'Servers' are quick-filter buttons on one page: 'we decided it was a better user experience to keep User Devices and Servers together on a single Peers page'. The API returns per-peer 'connected' (boolean) and 'last_seen' (docs.netbird.io/api/resources/peers, search snippet). The PeersTable status cell could not be read (DeepWiki returned HTTP 429).

**control_relay_health:** No management, signal or relay status on this page in the sources I could read. Per-peer direct versus relayed is not on the dashboard: 'We are simply not tracking this status at all on the backend' (discussion 7788, reply dated 2025-09-29), citing strain on the backend.

**device_list:** Filters are 'unified chips that sit above the table: pick a status, a group, a user, or type a value', with a per-table reset. 'most tables now default to 25 rows per page'. The Groups column collapses to a count badge with the full list on hover. Address cells show shortened DNS labels; copy gets the full label. The inline Connect column is gone. Dashboard PR 590 (search snippet) adds 'With Users' and 'No Users' filters. Sort is not documented in any source I opened. Columns beyond these are not confirmed. Offline peers are returned by the API with connected false, so they are listed; online-first ordering is not documented.

**per_device_failure:** Only connected or not (the API boolean). SSH and RDP sit in the three-dot menu, 'shown for online, non-mobile peers', so offline peers have no direct action. No failure reason on the page.

**app_lifecycle:** Web only.

**notifications:** Maintainer reply on issue 4315 (2026-10-02): NetBird Cloud and self-hosted Enterprise 'already have Notifications with a Routing Peer Disconnected event'. The request for peer-down alerts for regular peers (discussion from Aug 2025) was closed as completed with no linked PR. The reply names only Cloud and Enterprise.

**sources:** - https://github.com/netbirdio/dashboard/blob/main/src/app/(dashboard)/peers/page.tsx
- https://netbird.io/knowledge-hub/dashboard-simplified-layout
- https://github.com/netbirdio/netbird/discussions/7788
- https://github.com/netbirdio/netbird/issues/4315
- https://github.com/netbirdio/dashboard/pull/590 (search snippet only)
- https://docs.netbird.io/api/resources/peers (search snippet only)
- https://deepwiki.com/netbirdio/dashboard/4.1-peer-management (HTTP 429, not read)

**confidence:** Low to medium. The dashboard source opened only the page shell; the table component is elsewhere. DeepWiki was rate-limited. The column list and status words are unconfirmed beyond the v2.39 article.

#### NetBird: CLI: netbird status (default), -d detail, --table (v0.82.0+), --json and --yaml

**main_status:** Default header lines (docs example from an old 0.27.4 build): 'Management: Connected', 'Signal: Connected', 'Relays: 2/2 Available', 'Nameservers: 1/1 Available', 'NetBird IP', 'Interface type: Kernel', 'Routes: -', 'Peers count: 2/3 Connected'. -d expands management and signal to 'Management: Connected to https://api.netbird.io:443' and lists each relay on its own line, e.g. '[stun:...] is Available'. Docs: the status 'will also report if there is an issue connecting to the relay servers, the management server, or the signal server'. A forum example shows 'Management: Disconnected' (forum.netbird.io topic 698, search snippet).

**control_relay_health:** Each of management, signal and each relay has its own line. A failed relay reads '[turn:turn.netbird.io:443?transport=udp] is Unavailable, reason: allocate: all retransmissions failed' or '[stun:stun.netbird.io:3478] is Unavailable, reason: stun request: context deadline exceeded' (docs.netbird.io/help/troubleshooting-relayed-connections). The reason text is the hover-equivalent NetBird exposes.

**device_list:** --table: header 'Peers (3/5 connected):', columns NAME, IP, STATUS, CONN, LATENCY, RX / TX. Rows show STATUS Connected, Connecting or Idle, and CONN P2P, Relayed or '-'. Row order is not documented. Filters: -T P2P|Relayed, -I IPs, -N names, -S status (help lists 'idle|connecting|connected'; prose says connected or disconnected). The --json and --yaml schema is not documented. 'Peers count: 2/3 Connected' is a summary line above the list that repeats it.

**per_device_failure:** -d per peer: 'Status: Connected' or 'Idle', 'Connection type: P2P' or 'Relayed', 'Direct: true', 'ICE candidate (Local/Remote): host/host' or 'srflx/srflx', 'Relay server address', 'Last connection update', 'Last WireGuard handshake', 'Transfer status (received/sent)' and 'Latency'. Docs: a relayed connection 'indicates a network limitation that prevents a direct connection between the peers'. Troubleshooting starts with a missing or stale handshake (docs.netbird.io/help/troubleshooting-client). 'Idle' means no tunnel yet because of lazy connections: default inactivity threshold 15m, on by default for accounts created on v0.74.0 or later (docs.netbird.io/manage/peers/lazy-connection).

**app_lifecycle:** Not applicable. The debug bundle is 'netbird debug bundle -A -S' (troubleshooting-client), and the tray offers 'Create Debug Bundle'.

**notifications:** None in the CLI.

**sources:** - https://docs.netbird.io/get-started/cli
- https://docs.netbird.io/help/troubleshooting-client
- https://docs.netbird.io/help/troubleshooting-relayed-connections
- https://docs.netbird.io/manage/peers/lazy-connection
- https://github.com/netbirdio/netbird/issues/7018

**confidence:** High for the CLI doc (opened). Example output comes from old builds (0.27.4 and the 0.82 table example), so exact labels may have moved.

**patterns:** - Two-level window: a compact default view with the essentials (profile, connection status, hostname, IP, exit node) and an Advanced view that expands to the peer list. Fits the barebones ask (https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app).
- Dock only while a window is open; closing the window hides it while the network keeps running; Quit is the explicit disconnect. NetBird does this on macOS (https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app, https://docs.netbird.io/client/desktop-app). ZeroTier shows the same split from the other side: its menu bar app is a separate process and can quit while the service keeps the network up (https://docs.zerotier.com/faq/macos-applaunch).
- Three-word tray status with a colour dot (green Connected, yellow Login required, grey Disconnected). The status row is greyed and not clickable on macOS and Linux, and stays enabled on Windows so the dot keeps its colour (https://github.com/netbirdio/netbird/blob/aa0f5696/client/ui/tray.go).
- One line per component, with a reason when it fails: 'Relays ... is Unavailable, reason: ...' (https://docs.netbird.io/help/troubleshooting-relayed-connections). Use the same pattern as hover text for the lighthouse signal.
- Keep connection type separate from state: NetBird's CLI table has STATUS (Connected, Connecting, Idle) beside CONN (P2P, Relayed). That split maps onto hopssh's connected dot, which must say direct or relayed (https://docs.netbird.io/get-started/cli).
- One-word root state with a defined meaning: ZeroTier's ONLINE, OFFLINE and TUNNELED, each with a sentence of meaning (https://docs.zerotier.com/cli/). Join states carry the fix in the sentence: 'Node must be authorized in Central'; 'Likely a typo in the network ID' (same page).
- Offline rows show a relative last-seen time instead of extra columns. Physical IP, version and latency show only for online members (zero-ui clone, https://github.com/dec0dOS/zero-ui/blob/6c2654ea/frontend/src/components/NetworkMembers/NetworkMembers.jsx).
- Actions appear only where they are valid. NetBird puts SSH and RDP in a three-dot menu shown only for online, non-mobile peers (https://netbird.io/knowledge-hub/dashboard-simplified-layout).
- One filter bar of chips above the table ('pick a status, a group, a user, or type a value') with a per-table reset, 25 rows per page, and a collapsed group count with the full list on hover (https://netbird.io/knowledge-hub/dashboard-simplified-layout).
- One list for both device types with quick-filter chips. NetBird dropped a split 'User Devices' / 'Servers' view in favour of 'a single Peers page' (same article). Infrastructure stays out of the device list and gets its own signal, as decided. ZeroTier's CLI mixes roots into the peer table with a role column (https://docs.zerotier.com/cli/).
- Notifications with an action: session expiry as an OS notification with 'Extend now' and 'Dismiss', and 'Session expires in {remaining}' in the tray (https://docs.netbird.io/client/desktop-app, https://github.com/netbirdio/netbird/blob/aa0f5696/client/ui/tray.go).
- State the consequence at Quit, in the label or the docs: 'Quit NetBird' disconnects the daemon unless 'Stay Connected After Quitting' is on in Settings → General (https://docs.netbird.io/client/desktop-app).
- Two separate login toggles, each with a plain sentence: 'Launch NetBird UI at Login' only opens the GUI; 'Connect on Startup' controls the background service (https://docs.netbird.io/client/desktop-app). ZeroTier's issue 1445 shows the confusion of one GUI setting that does not control the service (https://github.com/zerotier/ZeroTierOne/issues/1445).
- Diagnostics one click away from the tray: 'Create Debug Bundle' and a Troubleshoot submenu in NetBird's tray (common.json), plus 'zerotier-cli dump' (https://docs.zerotier.com/cli/). Meets the 'failures are logged' rule.
- Update source in the tray: 'Download latest version' or 'Install version {version}', and an administrator-enforced update notice 'Your administrator requires this update.' (https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/i18n/locales/en/common.json). Relevant to the self-hosted update source item.
- Give every tray state a non-tray path. ZeroTier's Windows docs send users to zerotier-cli when the tray is wrong: run 'zerotier-cli status' in an administrator terminal (https://zerotier.is/en/posts/windows-tray-closes/).
- No product I opened documents an online-first default. ZeroTier's clone lists keep API order and NetBird's sort is undocumented, so online-first has no precedent in these sources and the user's choice is the spec.

**anti_patterns:** - A state the UI cannot tell apart: NetBird's idle (lazy) and disconnected peers share one grey dot. Maintainers said idle peers are 'indistinguishable from disconnected peers' (https://github.com/netbirdio/netbird/issues/7018). hopssh's three dot states must differ by shape or colour, not only in the hover.
- Connection type missing from the dashboard: NetBird does not show P2P or relayed per peer. Reply: 'We are simply not tracking this status at all on the backend' (https://github.com/netbirdio/netbird/discussions/7788). hopssh already ships per-peer direct and relayed state in the heartbeat (project CLAUDE.md, Discovery Log, peerstate.go), so the backend-cost objection does not apply here.
- Quit disconnects by default and users learn it the hard way. A Windows user expected the UI to close while the VPN stayed up (https://github.com/netbirdio/netbird/discussions/8458). Name the effect where the user quits.
- Status that still reads 'connected' after it has stopped: after session expiry the tray icon stayed orange and still offered Disconnect (https://github.com/netbirdio/netbird/issues/2109, search snippet, older Fyne build).
- A notification toggle that does not gate every path: 'Connection to service lost' still appeared with notifications off (https://github.com/netbirdio/netbird/discussions/6195, May 2026). Route every notification through one gate that checks the setting.
- Silent offline: ZeroTier's tray icon is picked by platform, not status, and the request for a warning icon for 'quietly gone into the Offline state' got no reply on the page (https://github.com/zerotier/DesktopUI/issues/26; https://github.com/zerotier/DesktopUI/blob/main/src/main.rs).
- The menu bar icon as the only status surface, and macOS can hide it: on macOS 26.x 'The menu bar icon is never displayed' while the daemon worked (https://github.com/zerotier/ZeroTierOne/issues/2603). Windows hides tray icons under the overflow arrow (https://zerotier.is/en/posts/windows-tray-closes/). Keep a window or CLI path to the same status.
- A toggle named for the wrong thing: ZeroTier's 'Launch ZeroTier On Startup' GUI setting does not stop the service, which starts at boot regardless (https://github.com/zerotier/ZeroTierOne/issues/1445).
- Protocol words in the UI: the ZeroTier menu shows the raw service string as 'Status: {status}' (e.g. REQUESTING_CONFIGURATION, AUTHENTICATION_REQUIRED), and a stopped service shows 'Node ID Unknown' (https://github.com/zerotier/DesktopUI/blob/main/src/main.rs; https://docs.zerotier.com/windows-unknown-node-id). NetBird maps the same states to 'Login required' and 'Not running' (common.json). Matches the copy rule in project CLAUDE.md.
- A redundant summary line: 'Peers count: 2/3 Connected' sits above the same peers in netbird status (https://docs.netbird.io/get-started/cli). This is the kind of repeated status the user already finds confusing.
- Vocabulary drift between consoles: ZeroTier's legacy and New Central use different words for the same things ('Managed IPs' vs 'ZT IP', 'Tick Auth' vs 'Three dots, Authorize', 'Members' vs 'Member Devices'), and the vendor published a translation table (https://zerotier.is/en/posts/new-or-legacy-central/). Use one vocabulary across desktop app, dashboard and CLI.
- A notification request closed on a narrower feature: NetBird's peer-down request for regular peers was closed 'completed' while the reply points only to a routing-peer event on Cloud and Enterprise (https://github.com/netbirdio/netbird/issues/4315). Do not claim parity by naming an event that covers only routers.
- Connection notifications refused on principle: ZeroTier declined up/down alerts for security, complexity, multi-OS maintenance and 'expose as few knobs as possible' (https://github.com/zerotier/ZeroTierOne/issues/1858). The user has asked for these, so design for the cost: one gated path, rate-limited, with a setting.

**Source check:**

**confirmed:** - ZeroTier menu bar app is a separate process; quitting it leaves the system service running; service is started/stopped with launchctl load/unload on /Library/LaunchDaemons/com.zerotier.one.plist (https://docs.zerotier.com/faq/macos-applaunch).
- ZeroTier root-link words ONLINE, OFFLINE, TUNNELED are defined on the CLI page with the findings' meanings (https://docs.zerotier.com/cli/). The FAQ does say the status shows RELAY instead of ONLINE when UDP is blocked, so the RELAY-vs-TUNNELED conflict is real (https://docs.zerotier.com/faq/connectionissues/).
- Windows tray Node ID 'Unknown' means the ZeroTier One service is not running; the fix given is to start it in Services (https://docs.zerotier.com/windows-unknown-node-id). zerotier.is adds the IP Helper / port 9993 cause and the advice to run zerotier-cli status in an administrator terminal (https://zerotier.is/en/posts/windows-tray-closes/).
- Member states and actions confirmed: Not Authorized; Authorize, Deauthorize and Reject in the three-dot menu; pending-device banner; Show Rejected Devices; legacy Auth and Hidden checkboxes (https://docs.zerotier.com/networks/). Member API example fields are id, lastSeen, physicalAddress, ipAssignments, name, with no online field (https://docs.zerotier.com/api-central-examples/).
- Vocabulary pairs confirmed: Managed IPs to ZT IP; Tick Auth to Three dots, Authorize (https://zerotier.is/en/posts/new-or-legacy-central/). Webhooks for real-time notifications appear in a changelog entry dated May 6, 2026 (https://docs.zerotier.com/changelog/).
- DesktopUI menu strings confirmed in full source: Network ID, the four Allow rows, Status:, Managed Addresses, Managed Routes, Disconnect, Reconnect, Forget, (no networks joined), My Address:. Login item 'Start UI at Login ' (trailing space) is in both the macOS and Windows blocks. Status literals OK, REQUESTING_CONFIGURATION and AUTHENTICATION_REQUIRED are compared in code (https://raw.githubusercontent.com/zerotier/DesktopUI/main/src/main.rs).
- DesktopUI README says 'Only macOS and Windows are currently supported' (https://github.com/zerotier/DesktopUI). Issue 26 is open since 2022-03-01 with no visible maintainer reply (https://github.com/zerotier/DesktopUI/issues/26).
- Issue 1858 confirmed: opened 2023-01-24, declined 2023-01-27 by a maintainer, with all five reasons including 'expose as few knobs as possible' and the polling-JSON alternative (https://github.com/zerotier/ZeroTierOne/issues/1858).
- Issue 2603 confirmed: opened 2026-07-13 on ZeroTier 1.16.2 and macOS Tahoe 26.5.2; 'The menu bar icon is never displayed' while the service works (https://github.com/zerotier/ZeroTierOne/issues/2603).
- Third-party Stratospherix page confirms the 'Start UI at Login' item under Preferences... (https://www.stratospherix.com/support/how-to-install-zerotier-on-mac.php).
- zero-ui legacy table confirmed: ONLINE green, CONTROLLER, OFFLINE with red relative time, RELAYED as the fallback, physical IP/version/latency shown only when online, no sort/filter/search, 30 s refresh (https://github.com/dec0dOS/zero-ui/blob/6c2654ea/frontend/src/components/NetworkMembers/NetworkMembers.jsx). ztnet confirmed: ONLINE if lastSeen is within 5 minutes; no OS column (https://github.com/sinamics/ztnet/blob/241832d8/src/components/networkByIdPage/table/memberHeaderColumns.tsx).
- NetBird desktop-app docs confirmed: closing the window only hides it while the daemon keeps running; Quit NetBird disconnects the daemon by default; Stay Connected After Quitting is in Settings > General, off by default, needs v0.76.2; Launch NetBird UI at Login and Connect on Startup meanings; fresh installs enable launch-at-login once; tray dot green/yellow/grey (https://docs.netbird.io/client/desktop-app).
- NetBird v0.75 article confirmed: Default view contents; the Dock icon appears only while an app window is open; Quit from tray disconnects the daemon; Wails 3 build; first-run welcome flow; published July 23, 2026; peer rows show name, NetBird IP, availability and latency (https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app). Release v0.75.0 says the Wails v3 client replaced the Fyne UI and enables launch-on-login on fresh GUI installs (https://github.com/netbirdio/netbird/releases/tag/v0.75.0).
- NetBird en common.json confirmed: all nine status strings; 'Session expires in {remaining}'; tray items Open NetBird, Connect, Disconnect, Profiles, Manage Profiles, Exit Node, Settings..., Create Debug Bundle, Help & Support, Troubleshoot, Quit NetBird; 'Your administrator requires this update.'; settings labels Launch NetBird UI at Login, Connect on Startup, Stay Connected After Quitting, Desktop Notifications. Notification strings present: Session expires soon, Extend now, Dismiss, NetBird session expired, NetBird update available, Failed to connect, Failed to disconnect, NetBird settings updated, body 'Your NetBird session expires in {remaining}. Click Extend now to renew.' (https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/i18n/locales/en/common.json).
- tray.go confirmed: status row disabled on macOS and Linux and kept enabled on Windows so the coloured dot shows; macOS tray click binding would freeze the tray; Quit disconnects first unless KeepConnectedOnQuit is set (https://github.com/netbirdio/netbird/blob/aa0f5696/client/ui/tray.go; current main https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/tray.go).
- Issue 7018 confirmed: opened 2026-08-01; maintainer lixmal said idle peers are indistinguishable from disconnected peers; converted to Discussion 7685 on 2026-09-25 (https://github.com/netbirdio/netbird/issues/7018, https://github.com/netbirdio/netbird/discussions/7685).
- Discussion 7788 confirmed: opened 2025-09-28; maintainer reply 2025-09-29 says the status is not tracked on the backend because of strain (https://github.com/netbirdio/netbird/discussions/7788).
- Dashboard layout article confirmed: v2.39.0 (published 2026-06-11); User Devices and Servers quick filters on one Peers page; unified filter chips; 25 rows per page on most tables; Groups collapses to a count badge; SSH and RDP in a three-dot menu for online non-mobile peers; inline Connect column removed; sorting not documented (https://netbird.io/knowledge-hub/dashboard-simplified-layout).
- Lazy connections confirmed: default inactivity threshold 15m; on by default for accounts created on v0.74.0 or later (https://docs.netbird.io/manage/peers/lazy-connection).
- CLI confirmed: default status header lines including 'Peers count: 2/3 Connected'; --table (v0.82.0+) with Connected, Connecting, Idle and P2P, Relayed, '-'; -S help text '(idle|connecting|connected)'; netbird debug bundle -A -S; relay status lines (https://docs.netbird.io/get-started/cli, https://docs.netbird.io/help/troubleshooting-client, https://docs.netbird.io/help/troubleshooting-relayed-connections).
- Discussion 6195 confirmed: opened 2026-05-18, unanswered; Windows report says notifications still show with DisableNotifications set; macOS 0.71.2 report of 'Connection to service lost' not suppressed by the Notifications checkbox (https://github.com/netbirdio/netbird/discussions/6195).
- Issue 3634 closed 2026-09-24; a maintainer says the tray-only app was replaced in v0.75.0 (https://github.com/netbirdio/netbird/issues/3634). Forum topic 698 shows 'Management: Disconnected' in a 0.69.0 post (https://forum.netbird.io/t/698). Dashboard PR 590 adds the With Users / No Users filter and was closed 2026-08-26 (merge status not shown) (https://github.com/netbirdio/dashboard/pull/590).
- Discussion 8458 confirmed: 'Quitting the Netbird UI disconnects the device from VPN', 2026-11-02; the poster is on Windows and expects the VPN to stay up after the UI closes (https://github.com/netbirdio/netbird/discussions/8458).
**corrected:** - ZeroTier macOS menu: the finding is right that the is_online() gate hides the network rows while offline. The full raw file shows the gate wraps the whole main menu, and offline it shows 'Waiting for ZeroTier system service...'. A summarised view of the GitHub blob (truncated at line 1000) had suggested the network list sat outside the gate; that was an artefact (https://raw.githubusercontent.com/zerotier/DesktopUI/main/src/main.rs).
- ZeroTier Dock behaviour is settled: the app bundle Info.plist sets LSUIElement to YES, so the menu bar app has no Dock icon. The finding marked this unverified (https://raw.githubusercontent.com/zerotier/DesktopUI/main/mac-app-template/ZeroTier.app/Contents/Info.plist).
- ZeroTier Quit label is settled: the tray item is 'Quit ZeroTier UI ' (trailing space), with no platform gate, so it applies on Windows too. It quits the UI only, not the service (https://raw.githubusercontent.com/zerotier/DesktopUI/main/src/main.rs). The finding left this unverified.
- The quote 'The icon is not chosen by status' is not in the source. The doc comment on tray_icon_name() says 'Get the tray icon path for the current theme / color scheme / OS'. The substance holds: the icon depends on platform and theme, not network status (https://raw.githubusercontent.com/zerotier/DesktopUI/main/src/main.rs).
- The finding says the 'Unknown' Node ID causes include an old authtoken.secret. Neither docs.zerotier.com/windows-unknown-node-id nor zerotier.is/en/posts/windows-tray-closes mentions authtoken.secret. The first says only that the service is not running (https://docs.zerotier.com/windows-unknown-node-id). IP Helper on port 9993 is on the zerotier.is page.
- ZeroTierOne issue 1445 framing is wrong. The reporter's quit steps are user-reported and the 'Launch ZeroTier On Startup' point is true, but a maintainer (glimberg, 2021-09-07) replied that always-on startup is 'as intended' and closed the issue as 'Not a bug'. It is not confusion over a setting (https://github.com/zerotier/ZeroTierOne/issues/1445).
- The listpeers wording ('recently (within the past 30 minutes or so)', 'typically either root servers or network controllers') is in the man page, https://github.com/zerotier/ZeroTierOne/blob/main/doc/zerotier-cli.1.md. The docs.zerotier.com/cli page does not say it. The man page documents info, not status, and does not document dump. docs.zerotier.com/cli documents both status and dump ('zerotier-cli dump': 'Generate a debug dump file...').
- Join-state wording in the finding is paraphrased and partly wrong. Docs say REQUESTING_CONFIGURATION is 'Negotiating with the network Controller. This could take about a minute.' ('may take' is not the wording). NOT_FOUND is 'Typo in the Network ID?'. ACCESS_DENIED is 'You node needs to be Authorized on this network (via Legacy Central or New Central).' OK is 'You're up and running on this network!'. PORT_ERROR has no definition on the page (https://docs.zerotier.com/cli/).
- Relay quotes: 'the node is having a very hard time' and 'UDP traffic may be blocked' are on https://docs.zerotier.com/faq/connectionissues/, not the relaying FAQ. The relaying FAQ has 'bouncing through our root servers' and 'increased latency and possible packet loss' (https://docs.zerotier.com/faq/relaying/).
- ZeroTier issue 2603 is cited correctly, but the macOS hidden-icon cause is wider than Tahoe. A forum post (search snippet only, the page redirected when opened) says a full menu bar hides ZeroTier's icon: https://discuss.zerotier.com/t/zerotier-wont-open-on-macbook-14-m1/10097/14.
- NetBird docs page does not name a 'Desktop Notifications' toggle or the OS notification texts. Those are in the en locale file (settings.general.notifications.label and notify.* keys). The docs page says only 'An operating system notification fires ahead of time' before session expiry (https://docs.netbird.io/client/desktop-app).
- The v0.75 article does not say 'lists the peers in your network'. It says the Peers tab is 'a searchable inventory of the other devices in your NetBird network' (https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app).
- 'Selecting a profile connects at once' is partly wrong. The article says selecting a profile from the header or tray brings the connection up. Switching from the Profiles settings page leaves it disconnected (https://netbird.io/knowledge-hub/netbird-v0-75-new-desktop-app).
- The NetBird tray menu list in the finding is a merge of locale keys, and it does not match the menu the code builds. Current tray.go buildMenu has: status row, Connect/Disconnect, Profiles, profile email and session-expiry rows, Open, Exit Node, Settings, About (GitHub, Documentation, Troubleshoot, GUI version, Daemon version, updater), Quit. It has no Resources, no Create Debug Bundle and no top-level Help & Support. So the tray does not offer 'Create Debug Bundle' (https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/tray.go). The locale strings exist but are not wired into the menu.
- Status-dot colours (green, yellow, grey) come from the docs page, https://docs.netbird.io/client/desktop-app, not from tray.go. tray.go names only iconMenuDotIdle and no colours.
- NetBird lazy connection: the docs never use the word 'Idle'. 'netbird status' shows a 'Lazy connection' line. Idle as 'no tunnel up' is inferred; the maintainer's remark on issue 7018 supports it (https://docs.netbird.io/manage/peers/lazy-connection).
- 'Relay server address' is not a label in netbird status -d. The docs mention the relay address only in prose (https://docs.netbird.io/get-started/cli).
- The finding says troubleshooting starts with a missing or stale handshake. The troubleshooting page does not say that. It explains the 'Last WireGuard handshake' field: empty means no handshake yet, an old timestamp means stale (https://docs.netbird.io/help/troubleshooting-client).
- The quote 'a healthy direct connection from a slow or unreachable device at a glance' is not in issue 7018 or discussion 7685. Drop it or find a real source. The maintainer's actual words are 'idle peers _are_ indistinguishable from disconnected peers', and the CLI does not show it either because 'the local peer simply doesn't know' (https://github.com/netbirdio/netbird/discussions/7685).
- The API claim is overstated. The peers API page gives 'connected' and 'last_seen' only as example values with no descriptions, and has no status, connection-type or latency field. It does list connection_ip and accessible_peers_count (https://docs.netbird.io/api/resources/peers).
- Issue 4315 is wrong on the object. #4315 is an issue ('Peer down notification', opened 2025-08-10), closed as completed on 2026-10-02 by a maintainer reply that says NetBird Cloud and enterprise self-hosted already have a 'Routing Peer Disconnected' event. The reply links discussion #6075 for further requests. #6075 is an unrelated workflow announcement from 2026-05-05 (https://github.com/netbirdio/netbird/issues/4315, https://github.com/netbirdio/netbird/discussions/6075).
- Issue 2109 is misdescribed as a current pattern. The report is from NetBird 0.27.9/0.27.10 clients on Mac and Windows (2024). The page does not name Fyne. It was closed as fixed on 2026-05-09 by a collaborator who cites PR #3955, which adds a login popup and updates the tray status (https://github.com/netbirdio/netbird/issues/2109).
- Discussion 8458 attribution: the reply that Quit disconnects by default is from a community user (g4lb), not a maintainer. The poster is on Windows, confirmed (https://github.com/netbirdio/netbird/discussions/8458).
- Discussion 6195: the commenter's cause (a direct notifier call in client_ui.go that bypasses the toggle) is a suspicion, not a confirmed cause. 'Connection to service lost' is absent from the current en locale, so the string is no longer shipped in main (https://github.com/netbirdio/netbird/discussions/6195, https://raw.githubusercontent.com/netbirdio/netbird/main/client/ui/i18n/locales/en/common.json).
- Dashboard repo: the Peers page source (https://raw.githubusercontent.com/netbirdio/dashboard/main/src/app/%28dashboard%29/peers/page.tsx) has no quick-filter button text and no status, connected, last_seen or connection-type column. The filters and columns live in PeersTable, which was not opened. Rely on the v2.39 article for those claims.
**still_unverified:** - ZeroTier's own web console (central.zerotier.com, my.zerotier.com): whether it shows OS or Architecture columns, sorting or search, and how it derives member 'online'. The official docs do not say, and the console needs sign-in, which this check does not allow. Only the third-party clones zero-ui and ztnet were read.
- ZeroTier forum post 10097/14 on the full-menu-bar hiding the icon: search snippet only, the page redirected when opened.
- NetBird 'Idle' definition: the docs do not define it. Only the maintainer remark on issue 7018 supports 'no live tunnel'.
- NetBird Fyne-era tooltip 'NetBird (Connected)' in client/ui/client_ui.go: not opened, so it stays unverified.
- NetBird 'no peer-down or network-recovery notification': only the specific notification strings were searched in the locale file, not the full key set.
- NetBird peer detail panel contents and the dashboard PeersTable column list and status cell: PeersTable was not opened, and the v2.39 article gives no column list.
- Whether 'Stay Connected After Quitting' has a version in the v0.75.0 release notes: the release page does not mention it. The docs say v0.76.2, which is not contradicted.

### others

#### Twingate client (macOS and Windows): Standalone client: macOS menu bar app Twingate.app; Windows tray client; in-client Resources list. Admin console Connector page covers the server side.

**main_status:** Verified words: 'online' (after sign-in 'the Twingate Client will show that it is now online'); 'Connected' (CLI status field state, example value 'Connected'); 'Disconnected' (client UI can be 'stuck on "Disconnected"' with the connect button unresponsive); 'Connect to…' to reconnect. Resources that need login show a lock icon, with menu items 'Authenticate' and 'Renew Session'. CLI resource auth_status example 'Accessible'. No 'Connecting' or 'Reconnecting' label found in client docs. No aggregate count tile.

**control_relay_health:** Client shows only its own connection state; no relay or controller health row in client docs. Admin console shows each Connector as Online/Offline (can flap), uptime/downtime as seen by the Controller, connection type 'P2P vs. Relayed', time offset (Controller tolerates +/- 5 seconds) and STUN discovery. Client-side blind spot: a KB article (search snippet, macOS) says Resources can stop responding while the client still shows Connected; workaround is Disconnect then Connect.

**device_list:** No device list in the client; its list is Resources. Resources collapse into an 'All Resources' sub-menu when a user has more than 10 (macOS 2024.347, Windows 2025.27). Background Resources are hidden and visible only for troubleshooting. Resource search added on macOS in 2026.29. CLI 'twingate resource list' JSON fields: id, name, address, aliases, resource_type, auth_status, auth_expires_at, is_favorite; '--all' includes background Resources. No sort option documented. Resources of an offline Connector disappear from the client. Admin device list not verified.

**per_device_failure:** Failing Resource: 'The Client displays a connection error when attempting to reach a Resource.' A Connector can show Online in the admin console and still fail to forward traffic. No per-Resource 'online but unreachable' state, latency, or direct/relayed label in the client. Troubleshooting guide: connected but a name does not resolve points to DNS. Hover details: none documented.

**app_lifecycle:** macOS: browser sign-in ends with a prompt to 'Open Twingate.app' to activate. Docs: leave it connected; it 'will sit unobtrusively in the background'. Launching while running opens the tray menu (macOS 2025.138: 'Opening Twingate.app while the Client is running will now open the tray menu in the menu bar'). Quit (Windows 2024.235): 'Clicking "Quit" will quit both the Twingate Client and service, fully stopping Twingate.' macOS quit wording, Dock behavior, window-close behavior and launch-at-login wording not in opened pages. macOS uninstall: 'simply quit the Application and drag it to the Bin' (KB snippet). A user can stop it in Task Manager or Activity Monitor; MDM is needed to keep it running (snippet). Notch can hide the menu bar icon; KB tells users to quit other menu bar apps until it appears.

**notifications:** Proactive reauthentication notifications, opt-in per Network, warn before a Resource's authorization expires (added 2025.72, macOS/Windows/Linux). Linux: desktop notifications enabled automatically on install (2026.239). macOS 2026.279: 'Fixed notification throttling behavior.' Windows 2026.302: 'Fixed authentication notifications not being dismissed after successful sign-in.' Admin side: email when a Connector goes offline and when it comes back, with per-Connector opt-out (snippet).

**sources:** - https://www.twingate.com/docs/macos
- https://www.twingate.com/docs/device-failures
- https://www.twingate.com/docs/twingate-cli
- https://www.twingate.com/changelog/clients
- https://www.twingate.com/docs/using-twingate
- https://www.twingate.com/docs/connector-failures
- https://www.twingate.com/docs/connector-details
- https://help.twingate.com/articles/9450787885-macos-client-twingate-menu-bar-icon-not-visible
- https://help.twingate.com/articles/7737674798-twingate-client-resources-stop-responding-while-the-client-shows-connected (search snippet)
- https://help.twingate.com/articles/8531799362-macos-client-uninstalling-twingate (search snippet)
- https://www.twingate.com/docs/internet-security-client-configuration (search snippet)
- https://www.twingate.com/docs/connectors (search snippet)

**confidence:** Opened: macos doc (thin), device-failures, twingate-cli, changelog/clients (first 100k of ~124k chars), using-twingate, connector-failures, connector-details, KB 9450787885. Search snippet only: KB 7737674798, KB 8531799362, internet-security-client-configuration, connectors. Not found in any source: client status words beyond the above, macOS Dock/window-close/quit wording, tray menu item names, Resource online/offline indicator, latency. No memory-based claims.

#### Cloudflare One Client (macOS GUI; Zero Trust WARP): GUI app 'Cloudflare WARP.app' on macOS, talking to a separate background service/daemon. Consumer WARP (1.1.1.1) documented on a separate page. Windows and Linux GUI paths documented but not checked.

**main_status:** Disconnected-to-Connected shows stage text in this order: 'Verifying connection settings', 'Validating network', 'Initializing IP connection', 'Establishing a connection', 'Building a Tunnel', 'Configuring the firewall', 'Setting up your routing table', 'Configuring your firewall rules', 'Checking connectivity to DNS', 'Setting local endpoint communication', 'Configuring local DNS proxy', 'Applying DNS settings', 'Configuring forward proxy' (local proxy mode), 'Confirming Tunnel connection', 'Validating DNS configuration', 'Verifying SOCKS proxy configuration' (local proxy), 'Ensuring MTLS identity' (posture-only). Final connected label in GUI not named. Diagnostics file warp-status.txt reads 'Ok(Connected)' (troubleshooting snippet). Control is a Connect/Disconnect button (2026.3.566.1 beta replaced the toggle). Known issue: may stick in 'Connecting' (fix: Disconnect then Connect). Stuck 'Disconnected' means the client cannot reach Cloudflare's global network.

**control_relay_health:** Described as reachability of Cloudflare's global network; no per-component health row (relay, control plane) documented. No latency shown in docs. Admin can disconnect all devices; the client then shows an admin-directed state (exact string not given).

**device_list:** The client has no device list. The 2026.3.566.1 redesign adds a collapsible navigation bar; when expanded it gives 'connectivity, settings, and device profile information'. Zero Trust dashboard device list (columns, status words, sorting) was searched and not verified.

**per_device_failure:** Error catalogue per code (CF_*) with symptom, cause and resolution. GUI strings given verbatim: 'Reconnecting to service' (CF_SERVICE_CONNECTION_LOST, usually temporary); 'Service not accepting connections'; 'Service not responding'; 'Service not running'; 'Restart required' (macOS after update); 'Setup required' with suffix (SystemExtensionApproval), (VpnConfigurationApproval) or (BlockedBySystemPolicy); 'Couldn't connect' (CF_PACKET_TUNNEL_UNAVAILABLE, retries automatically). Many other codes have no exact GUI string. CF_DNS_PROXY_FAILURE names the third-party process holding port 53 (e.g. 'mDNSResponder'). Diagnostics: warp-diag zip with warp-status.txt. Hover: none documented.

**app_lifecycle:** Consumer WARP: 'will automatically launch and appear in your menu bar with the Cloudflare logo.' Zero Trust GUI path /Applications/Cloudflare WARP.app; logs in ~/Library/Logs/Cloudflare/. GUI reconnects to the service automatically after a service restart. Known issue: empty white window after wake from sleep. Dock, window close, tray click, quit/exit wording and launch-at-login wording not in opened pages.

**notifications:** None documented in opened pages.

**sources:** - https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/connectivity-status/
- https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/client-errors/
- https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/
- https://developers.cloudflare.com/changelog/post/2026-03-10-warp-macos-beta/
- https://developers.cloudflare.com/warp-client/get-started/macos/
- https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/troubleshooting-guide/ (snippet)
- https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/common-issues/ (snippet)
- https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/diagnostic-logs/ (snippet)

**confidence:** Opened: connectivity-status, client-errors, about, changelog 2026-03-10, consumer macOS page. Snippet only: troubleshooting guide, common-issues, diagnostic-logs. Not found: Dock/quit/close, notifications, device list. No memory-based claims.

#### Defguard Desktop Client 2.1: Desktop client with a tray mode (compact view from the system tray) and a full window (Instances, configuration, logs, settings). Release notes cover macOS, Windows and Linux; only macOS App Store notes were read.

**main_status:** Tray: per location a 'Connect VPN' action; 'Disconnect' next to the connected location; traffic choice 'Predefined traffic only' or 'All traffic is allowed'. Location state text from a screenshot caption (secondary): 'MFA ready to connect'. App Store version notes: 'System tray now correctly reflects VPN status' (version not shown). Full status vocabulary not documented.

**control_relay_health:** Not documented. Device posture (2.1): admins define criteria; non-compliant endpoints 'simply can't establish a connection'. Server/instance health not documented.

**device_list:** Not a device list: instances and locations. Full-window location cards, per screenshot caption: 'connection status, traffic policy, MFA method, assigned IPs and live transfer statistics'. No sorting, search or offline listing documented.

**per_device_failure:** Not documented. Changelog v2.2.0: 'Detect conflicting locations on connect.' App Store history: 'Fixed IPv6 routing', 'Fixed TLS verification against some certificates' (undated in snippet). No hover reasons, latency, or direct/relayed indicator documented.

**app_lifecycle:** Tray is 'a minimalistic “tray” version for day-to-day activities'. From tray: 'Open Defguard' reaches the full window. macOS changelog: 'rounded corners for tray window on macos', 'remove extra window decorations from macos tray window', 'Fix macos tray crash' (v2.2.2, 27 Nov). v2.2.0 (06 Nov): 'Autostart and start minimized settings' and 'Autostart for Macs'. Window close, quit/exit wording and Dock behavior not documented.

**notifications:** Update notice in the tray: 'a notification with a download button will be shown near the bottom of the menu'; update checks can be turned off in settings. No OS notification for connect or drop documented.

**sources:** - https://docs.defguard.net/using-defguard-for-end-users/desktop-client
- https://docs.defguard.net/using-defguard-for-end-users/desktop-client/instance-configuration
- https://defguard.net/release-feature/new-desktop-client
- https://github.com/DefGuard/client/releases
- https://github.com/DefGuard/client
- https://apps.apple.com/in/app/defguard-desktop-client/id6754601166 (snippet)

**confidence:** Opened: desktop-client docs, instance-configuration docs, release-feature page, GitHub client releases (first 100k of 120k chars), client README. Alt-text quotes are screenshot captions, so secondary. Not found: status vocabulary, quit/close/Dock behavior.

#### Headplane (web UI for Headscale; Machines page): Web app, Machines overview page. No tray or desktop lifecycle.

**main_status:** Headscale server status not verified. Machine row: 'Connected' when online and not expired (code text), with a status dot; otherwise the last-seen date-time as a locale string. Expired shows an expiry tag (text not verified). Status filter values in code: 'online', 'offline', 'expired'.

**control_relay_health:** Not found. Features page lists machine management (expiry, routing, name, owner) and a Browser SSH page; no connectivity or relay display in opened sources.

**device_list:** Columns (machine-row.tsx fetched; overview.tsx via search snippet): name with status dot; IP (first address; dropdown with all addresses and the MagicDNS name; click copies, toast 'Copied IP address to clipboard'); Version (only when the Tailscale agent is present; 'Unknown' when host info is missing); OS (truncated); Last Seen. Sort keys: name, ip (numeric octets), version, lastSeen. Sorting by lastSeen puts online machines first, then by time (code: 'if (a.online !== b.online) comparison = a.online ? 1 : -1'). Search box matches name or IP (PR 377). Filters: user, tag, status (online/offline/expired), route (exit-node/subnet), all kept in URL search params so filtered views are bookmarkable (PR 507). Default order not verified.

**per_device_failure:** Offline machine shows only the last-seen date; no tooltip, reason, latency, or direct/relay state in the opened sources.

**app_lifecycle:** Web application; not applicable.

**notifications:** None found.

**sources:** - https://headplane.net/introduction
- https://github.com/tale/headplane
- https://github.com/tale/headplane/blob/3a3e5ca6/app/routes/machines/components/machine-row.tsx
- https://github.com/tale/headplane/blob/b3c0c1c6/app/routes/machines/overview.tsx (search snippet)
- https://github.com/tale/headplane/pull/377 (search snippet)
- https://github.com/tale/headplane/pull/507 (search snippet)
- https://github.com/tale/headplane/blob/main/CHANGELOG.md (search snippet)

**confidence:** machine-row.tsx fetched at commit 3a3e5ca6, may differ on main. overview.tsx, PRs and CHANGELOG are search snippets. Headplane intro fetched; no machine UI detail there.

#### headscale-ui (static web UI for Headscale): Static SvelteKit site served next to Headscale; the browser calls the Headscale API with a key.

**main_status:** Not verified from primary sources. Repo says it is released as a static site and tested against current stable Headscale on Chrome and Firefox.

**control_relay_health:** None found.

**device_list:** Third-party AI-generated DeepWiki (not opened; snippet only): sort by ID, device name or last seen, ascending/descending (SortDevices.svelte); device card badges green (online or seen within the last hour), yellow (within 24 h), red (not seen for longer). Primary evidence: PR 150 'Device status badge based on "online" property instead of time; if online property not present, fallback into previous system with time (lastSeen).' Other list details not verified.

**per_device_failure:** None found.

**app_lifecycle:** Web app; not applicable.

**notifications:** None found.

**sources:** - https://github.com/gurucomputing/headscale-ui
- https://github.com/gurucomputing/headscale-ui/pull/150 (search snippet)
- https://deepwiki.com/gurucomputing/headscale-ui/3.1-device-management (third-party, snippet)
- https://deepwiki.com/gurucomputing/headscale-ui/3.5-search-and-filtering (third-party, snippet)

**confidence:** Low. Only the GitHub README was opened. DeepWiki claims are third-party and unverified. PR 150 is a snippet.

#### Netmaker server dashboard (Nodes page): Netmaker web dashboard: Nodes list (Devices tab, Config files tab), node detail, Node Graph, Metrics.

**main_status:** Nodes 'Status' column: 'Indicates how recently the host checked into the server. Displays “Warning” after 5 minutes and “Error” after 30 minutes without a check in.' Docs add: it 'Does not explicitly indicate the health of the node’s virtual network connections.' Node detail field 'Connected': 'Indicates whether the node is connected to the network.' Nodes API status enum: online, offline, warning, error, unknown, disconnected (API spec snippet).

**control_relay_health:** Metrics page (snippet): 'the connectivity status of all the hosts inside the network to each other' (a host-to-host view). Auto-Relay (snippet): peers 'connect through the active Auto-Relay gateway with the lowest latency' and switch to another reachable gateway if it fails. v0.30.0 release (fetched) promises 'an Improved Connectivity Status Indicator' and 'real-time troubleshooting tips'; neither described in detail.

**device_list:** Search Devices ('Look up a host by name'). Columns: Device Name (defaults to hostname), Private Addresses, Public Address, Status, Actions (disconnect, delete). Node detail adds Last Checkin, IP Address, Node Operating System, Endpoint, Dynamic Endpoint, Listen Port, Connected and more. 'A node pending deletion will be grayed out.' No sort or filter controls documented for the node list. Node Graph: zoom, search by node name, hover a node to see its direct connections.

**per_device_failure:** No failure reason on the node row. Troubleshooting (snippet): 'Run sync from server', 'Run netclient pull', restart netclient, check status in the UI. Latency is in the Metrics feature, not per row.

**app_lifecycle:** Web application; not applicable.

**notifications:** None found.

**sources:** - https://learn.netmaker.io/references/user-interface
- https://www.netmaker.io/resources/release-v0-30-0
- https://docs.netmaker.io/docs/references/user-interface (snippet)
- https://docs.netmaker.io/docs/operations-guide/monitoring-your-network (snippet)
- https://docs.netmaker.io/docs/features/auto-relay (snippet)
- https://learn.netmaker.io/api-spec/nodes (snippet)
- https://learn.netmaker.io/getting-started/walkthrough/how-to-add-devices (snippet)

**confidence:** Fetched: learn.netmaker.io UI reference, v0.30.0 release. Snippets: docs UI, monitoring, auto-relay, nodes API, how-to-add-devices, troubleshooting.

#### Netmaker Desktop app (v1.8.0+): Netmaker Desktop app redesigned in v1.8.0 for Windows, macOS and Linux; peer-to-peer by default. The Windows netclient GUI was deprecated in v0.23.0 in favour of the PowerShell CLI.

**main_status:** Connect control: 'Click the power button' (label not documented). Exit modes: 'None', 'Auto', 'A specific exit node'; lowest-latency choice labelled 'Nearest' with latency shown (example '169 ms'). Release notes: 'Improved status visibility for tunnel state and exit modes' (status words not listed). Legacy (v0.99.0 to v1.7.0): a switch to the right of the network name, feature name 'Connect / Disconnect to network'.

**control_relay_health:** Blog (fetched): 'When a direct connection cannot be established, the app will fallback to a relay to maintain connectivity.' Release notes (snippet): 'Desktop App connections automatically fail over to healthy gateway hubs when the primary becomes unavailable.' How direct vs relayed is displayed in the app: not documented.

**device_list:** Lists networks; each has a power/connect control. 'Simply select your network and hit “Connect”' (blog). Peer list inside the app: not documented.

**per_device_failure:** None documented.

**app_lifecycle:** 'Netmaker Desktop will launch automatically after installation.' 'You can also launch it manually from your system's application menu.' Settings: gear icon top-right with a 'Server' field and 'Save'. Sign-in: 'Log in' or 'Continue with SSO'. Legacy logout: 'Disconnects any active network connection and logs you out of the desktop client.' Tray, window close, quit wording and Dock: not documented.

**notifications:** None found.

**sources:** - https://learn.netmaker.io/getting-started/server-and-client-management/client-installation/netmaker-desktop-installation
- https://www.netmaker.io/resources/netmakers-new-desktop-apps-redesigned-and-peer-to-peer
- https://www.netmaker.io/resources/netmaker-1-8-brings-better-connectivity-with-a-new-desktop-client-windows-routing-and-ssh-capabilities (snippet)
- https://github.com/gravitl/netmaker/releases/tag/v1.8.0 (snippet)
- https://help.netmaker.io/en/articles/9053753-netclient-gui-is-deprecated-since-from-v0-23-0 (snippet)

**confidence:** Fetched: install doc, redesigned-apps blog. Snippets: v1.8 blog, GitHub v1.8.0 release, help-center deprecation article. No status vocabulary found.

#### WireGuard official macOS app: WireGuard for macOS (App Store app; source wireguard-apple). Menu bar item 'WireGuard' and a 'Manage WireGuard Tunnels' window.

**main_status:** Tunnel status words: 'Inactive', 'Activating', 'Active', 'Deactivating'. Buttons: 'Activate', 'Deactivate', 'Activating…', 'Deactivating…', 'Disable On-Demand and Deactivate'. Source: Base.lproj/Localizable.strings (fetched).

**control_relay_health:** Not a relay product. Health shows in per-peer detail rows: 'Latest handshake' as 'Now' or '%@ ago', the text '(System clock wound backwards)' when the handshake time is in the future, and 'Data received' / 'Data sent' counters. Protocol page (fetched) names timers (REKEY_AFTER_TIME, REJECT_AFTER_TIME, KEEPALIVE) without numeric values. Third-party VPNSmith (snippet) cites a healthy handshake within two minutes.

**device_list:** Tunnel list in the Manage Tunnels window, one row per tunnel with its peers. No search, sort or offline grouping documented.

**per_device_failure:** No failure word per peer. Evidence is handshake age and the Data received counter. Third-party guidance (snippet) reads sent-but-nothing-received as a one-way block. No hover detail or latency.

**app_lifecycle:** Menu strings: 'WireGuard' (menu title), 'Manage Tunnels' (older tag 0.0.20190531-9), 'Quit WireGuard', 'Close Window'. Closing the tunnels manager does not quit: 'If you close the tunnels manager, WireGuard will continue to be available from the menu bar icon.' Quitting while a tunnel is active asks: 'Do you want to close the tunnels manager or quit WireGuard entirely?' with buttons 'Quit WireGuard' and 'Close Tunnels Manager'; the text warns that the active tunnel 'will still remain active' after quitting (snippet, truncated). AppDelegate.quit() (snippet) skips the alert and terminates when no tunnel is active. Dock icon and launch-at-login wording not verified.

**notifications:** None found.

**sources:** - https://git.zx2c4.com/wireguard-apple/plain/Sources/WireGuardApp/Base.lproj/Localizable.strings
- https://github.com/WireGuard/wireguard-apple/blob/master/Sources/WireGuardApp/Base.lproj/Localizable.strings (snippet, same content)
- https://git.zx2c4.com/wireguard-apple/plain/Sources/WireGuardApp/UI/macOS/AppDelegate.swift (snippet)
- https://www.wireguard.com/protocol/
- https://www.wireguard.com/quickstart/ (no UI strings)
- https://www.vpnsmith.com/en/blog/wireguard-macos-setup-2026 (third-party snippet)

**confidence:** Fetched: Localizable.strings, protocol page, quickstart (no UI labels). Snippets: AppDelegate.swift, GitHub mirror, third-party guides. Handshake 120 s threshold is third-party, unverified against primary.

#### WireGuard official Windows app: WireGuard for Windows (tunnel manager window with tray icon).

**main_status:** Not verified from a primary source. The official repo README (fetched) calls it 'a fully-featured WireGuard client for Windows that uses WireGuardNT' and points to docs/ files that were not opened. Third-party snippets describe 'Status: Active', 'Activate'/'Deactivate' and a tray indicator in red, yellow and green.

**control_relay_health:** Third-party only: a 'Latest handshake' field in the tunnel panel. Unverified.

**device_list:** Third-party only (snippet): tunnels in a left sidebar. Unverified.

**per_device_failure:** None found.

**app_lifecycle:** Third-party only (snippet): a tray icon that is green when connected and red when not, with start and stop by right-click. Close and quit behavior not verified.

**notifications:** None found.

**sources:** - https://github.com/WireGuard/wireguard-windows
- https://deepwiki.com/hwdsl2/wireguard-install/3.1-windows-client-setup (third-party snippet)
- https://www.techeia.com/blog/wireguard-windows-0-5-3-download (third-party snippet)

**confidence:** Very low. Only the repo README was opened. The docs/ files (netquirk.md, adminregistry.md) were not read and would likely answer most of this.

#### Tailscale macOS app (menu bar plus windowed UI): Menu bar icon plus a windowed app. The windowed UI was announced as a beta on the blog; third-party sources say it is default from client 1.96.2.

**main_status:** Mini player has a 'Connected' button that 'provides a quick glance at your connection status' (blog). Health notifications in the client menu cover lack of internet, firewalls blocking Tailscale and misconfiguration; connectivity-affecting health issues change the menu bar icon to an exclamation mark (changelog snippet, date not shown).

**control_relay_health:** Windowed app does not show relay or direct state per the blog. Health list in the menu (above). Connection type is visible in the CLI (see the Tailscale admin and CLI entry).

**device_list:** 'a searchable list of devices you can access, along with their connection status'; selecting one 'brings up more information and actions'. Sorting and offline grouping not described. Exit nodes are searchable; the app remembers the last used exit node and suggests a recommended one.

**per_device_failure:** Not described in the blog; no hover detail or latency found.

**app_lifecycle:** Dock: 'The Tailscale dock icon on macOS appears whenever an application window exists. By default, Tailscale leaves an icon in the dock to support quickly reopening the main application window.' HideDockIcon policy (added 1.94) hides it (system policy docs, snippet). Menu bar: 'a tiny icon in the top right of your screen'. Quit: 'when quitting through the menu bar or Command + Q, you'll be able to express a preference on whether you want to quit Tailscale completely or keep it running in the menu bar. The latter will remove the app from your dock' (blog, unstable build and 1.90). Critical errors show as 'a very visible red dot' on the Dock icon. Relaunch 'from the menu bar dropdown'. Changelog snippet: 'Client starts automatically after the first login' (platform and date not shown).

**notifications:** Changelog snippet (date unverified): status notifications when disconnected 'are now background notifications, and tapping on notifications launches the Tailscale app.' Open issue 17856: 'Tailscale cannot start because the network is down' repeats while the Mac is offline. Issue 4006 (snippet): the macOS permission prompt is easy to miss, so most users never see notifications and Tailscale leans on the menu bar icon.

**sources:** - https://tailscale.com/blog/windowed-macos-ui-beta
- https://github.com/tailscale/tailscale/issues/17106
- https://tailscale.com/docs/features/tailscale-system-policies.md (snippet)
- https://tailscale.com/changelog (snippet)
- https://github.com/tailscale/tailscale/issues/17634 (snippet)
- https://github.com/tailscale/tailscale/issues/17505 (snippet)
- https://github.com/tailscale/tailscale/issues/17856 (snippet)
- https://github.com/tailscale/tailscale/issues/4006 (snippet)
- https://github.com/tailscale/tailscale/issues/22198 (snippet)
- https://github.com/tailscale/tailscale/issues/1734 (snippet)

**confidence:** Opened: windowed-macos-ui-beta blog, issue 17106 (full). Changelog index read only as a snippet; the health-notification entry was not reached in the fetched text. Other issues are snippets.

#### Tailscale admin Machines page and tailscale status CLI (contrast): Admin console Machines table (web) and the tailscale status command.

**main_status:** Machines filter names: Property, Last seen, Managed by, Shared, Disabled, Version, OS, OS Version, Auto-update, Posture Identity. Last seen options: 'Currently connected', 'Not currently connected', 'In the last', 'Before the last'. CLI state column: 'active' (traffic now), 'idle' (no current traffic), '-' (no traffic ever), each with a connection type 'direct', 'relay' or 'peer-relay'. Third-party snippet: online devices show 'Connected' in the Last seen column.

**control_relay_health:** CLI column 5 examples: 'active; direct <ip-port>, tx 1116 rx 1124' and 'active; relay <city code>, tx 1351 rx 4262' (DERP city codes such as nyc, fra, tok, syd); 'peer-relay' shows the peer relay's Tailscale IP and VNI. --verbose adds hybrid-pq. The relay is a region, not a listed device.

**device_list:** Machines is a table with a 'Last seen' column and filters. Sorting is not on the filter page. GitHub issues 1061 and 2540 (snippets) show the team avoiding sortable columns ('usually a proxy for' what people want); FR 13241 (open, updated 2026-03-16) asks for sortable columns. CLI columns: IP, hostname, owner, OS, status; flags --active, --peers, --self, --json, --header. Default order not documented.

**per_device_failure:** No 'unreachable' label documented. CLI '-' means no traffic ever; 'idle' means no current traffic. Status output has no latency.

**app_lifecycle:** Web console and CLI; not applicable. CLI doc: --json output is marked 'WARNING: format subject to change'.

**notifications:** Not applicable.

**sources:** - https://tailscale.com/kb/1080/cli
- https://tailscale.com/docs/features/access-control/device-management/how-to/filter
- https://github.com/tailscale/tailscale/issues/1061 (snippet)
- https://github.com/tailscale/tailscale/issues/2540 (snippet)
- https://github.com/tailscale/tailscale/issues/13241 (snippet)
- https://dakabi.com/guides/see-offline-tailscale-devices-mac (third-party snippet)

**confidence:** Opened: CLI reference, filter docs. Snippets: GitHub issues 1061, 2540, 13241; third-party guide.

#### ZeroTier Central (contrast): ZeroTier Central member list (New Central 'Member Devices' tab; Legacy 'Members' section) and zerotier-cli info on the node.

**main_status:** Discussion snippet (the forum post now redirects to zerotier.com, so it was not read): 'Instead of a green “ONLINE” or a red timestamp, we just show how long ago the network member talked to the controller.' Authorization wording: 'Not Authorized'; actions 'Authorize', 'Deauthorize', 'Reject'; 'Show Rejected Devices'; 'Add Member Device' by 10-character Node ID. Legacy: 'Auth' and 'Hidden' checkboxes.

**control_relay_health:** zerotier-cli info (third-party FlexKVM docs, snippet): 'Online = connected to at least one root or peer; Offline = none reachable'. TCP Relay: 'Enabled = UDP is completely blocked, so ZeroTier's TCP relay fallback is in use.' Not a Central UI signal.

**device_list:** Docs cover authorization state and the rejected toggle only. Columns, online indicator, sort and search are not on the opened docs page. The premise that ZeroTier Central sorts by these attributes is NOT confirmed by any source found here.

**per_device_failure:** None in the Central docs. Third-party zero-ui (DeepWiki snippet, unverified) shows ONLINE / RELAYED / OFFLINE for members.

**app_lifecycle:** Not applicable.

**notifications:** Not applicable.

**sources:** - https://docs.zerotier.com/networks/
- https://discuss.zerotier.com/t/central-change-rollout-last-seen/12836 (snippet; redirects now)
- https://flexkvm.com/latest/en/guide/vpn/zerotier (third-party snippet)
- https://deepwiki.com/dec0dOS/zero-ui/4.2-member-management (third-party snippet)

**confidence:** Opened: docs.zerotier.com networks page. Snippets: discussion post, FlexKVM, DeepWiki zero-ui (third-party). Sorting claim unverified.

**patterns:** - Name the stages of a connect (Cloudflare One Client): 17 short GUI strings shown during Disconnected-to-Connected, e.g. 'Verifying connection settings', 'Establishing a connection', 'Confirming Tunnel connection'. hopssh can map these to certificate check, lighthouse reached, handshake, and path chosen (direct or relay). Source: https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/connectivity-status/
- Put the path in the status line (Tailscale CLI): 'active; direct <ip-port>, tx N rx N' vs 'active; relay <city>, tx N rx N', plus 'idle' and '-' (never had traffic). Matches the requirement that a dot means connected from here, direct or relayed, with byte counters as evidence. Source: https://tailscale.com/kb/1080/cli
- Explain a clock problem instead of showing a wrong age (WireGuard Latest handshake): 'Now', '%@ ago', and '(System clock wound backwards)'. hopssh's clock-skew check can reuse this wording. Source: https://git.zx2c4.com/wireguard-apple/plain/Sources/WireGuardApp/Base.lproj/Localizable.strings
- Quit and close dialogs state the consequence (WireGuard macOS): 'If you close the tunnels manager, WireGuard will continue to be available from the menu bar icon.' Quitting with an active tunnel asks 'Do you want to close the tunnels manager or quit WireGuard entirely?' with 'Quit WireGuard' and 'Close Tunnels Manager', and says the tunnel stays active. For hopssh's 'Exit quits' decision, state whether the mesh stays up. Source: https://git.zx2c4.com/wireguard-apple/plain/Sources/WireGuardApp/Base.lproj/Localizable.strings
- Dock icon only while the window is open is the behavior users asked for: Tailscale issue 17106 (opened, closed 2025-10-24) has users wanting 'to quietly live in my menu bar', and Tailscale's default keeps a Dock icon while a window exists, with a HideDockIcon policy as the escape. Supports the user's Dock decision. Sources: https://github.com/tailscale/tailscale/issues/17106 and https://tailscale.com/docs/features/tailscale-system-policies.md (snippet)
- Reserve the Dock badge for critical errors (Tailscale windowed UI): 'critical errors will be indicated by a very visible red dot' on the Dock icon; routine state stays quiet. Source: https://tailscale.com/blog/windowed-macos-ui-beta
- Reopening while running should surface the existing UI (Twingate, macOS 2025.138): 'Opening Twingate.app while the Client is running will now open the tray menu in the menu bar.' hopssh's RunEvent::Reopen handler should do the same rather than start a second window. Source: https://www.twingate.com/changelog/clients
- Compact tray plus full window (Defguard 2.1): the tray connects and disconnects per location and shows state; 'Open Defguard' reaches the full window for configuration, logs and settings. Matches the tray-menu and window split in scope. Sources: https://defguard.net/release-feature/new-desktop-client and https://docs.defguard.net/using-defguard-for-end-users/desktop-client/instance-configuration
- Online-first sort with last-seen fallback (Headplane): sorting by Last Seen puts online machines first, sort keys name/IP/version/lastSeen, and status filters online/offline/expired kept in URL params so views are bookmarkable. Matches the default order and sort-everything decisions. Sources: https://github.com/tale/headplane/blob/b3c0c1c6/app/routes/machines/overview.tsx (snippet) and https://github.com/tale/headplane/pull/507 (snippet)
- Colour only when something needs attention (Headplane changelog): 'Badges only use color when something needs attention, like an expired key, a key expiring within a week, or routes waiting for approval.' Keeps the device list barebones. Source: https://github.com/tale/headplane/blob/main/CHANGELOG.md (snippet)
- Use a Connector page as the model for the lighthouse status (Twingate Connector Details): Online/Offline with uptime and downtime 'as seen by the Controller', connection type 'P2P vs. Relayed', time offset with a '+/- 5 seconds' tolerance, STUN discovery, public and private IP. Fits decisions 3 and 5 (lighthouse outside the device lists, with its own status in the network header). Source: https://www.twingate.com/docs/connector-details
- Keep the three-state dot but show relative last seen as the offline detail (ZeroTier Central discussion, snippet): 'Instead of a green ONLINE or a red timestamp, we just show how long ago the network member talked to the controller.' Source: https://discuss.zerotier.com/t/central-change-rollout-last-seen/12836 (snippet)
- Separate 'needs an action in the OS' from errors (Cloudflare): 'Restart required' after an update, and 'Setup required' with (SystemExtensionApproval), (VpnConfigurationApproval) or (BlockedBySystemPolicy) that tells the user what to approve. Use the same split for hopssh's macOS approvals (admin prompt, Login Items). Source: https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/client-errors/
- Name the cause in the failure text (Cloudflare CF_DNS_PROXY_FAILURE): the message names the process holding port 53 (e.g. 'mDNSResponder') and gives the fix. A hover reason for 'online but not reachable' should name the likely cause the same way. Source: https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/client-errors/
- Cap a long list in the tray (Twingate): Resources collapse into an 'All Resources' sub-menu above 10, and background Resources are hidden and shown only for troubleshooting (macOS 2024.347, Windows 2025.27). Apply to the tray's network list, not the dashboard. Source: https://www.twingate.com/changelog/clients
- Paired, opt-in notifications (Twingate): proactive reauthentication warnings are opt-in per Network (2025.72); Connector status emails fire once when offline and once when back online, with per-Connector opt-out. Model hopssh's drop and recovery OS notifications as one 'lost' and one 'back' per transition, plus a certificate-expiry warning. Sources: https://www.twingate.com/docs/connectors (snippet) and https://www.twingate.com/changelog/clients
- Click-through notifications (Tailscale changelog snippet, date unverified): disconnect notifications run in the background and tapping one launches the app. Source: https://tailscale.com/changelog (snippet)
- Logs and diagnostics reachable from the UI: Cloudflare's warp-diag zip includes warp-status.txt (snippet); Twingate's Windows path is More > Troubleshoot > View Logs (device-failures, opened). Supports 'failures are logged'. Sources: https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/diagnostic-logs/ (snippet) and https://www.twingate.com/docs/device-failures
- Stable CLI shape with JSON for scripts (Twingate CLI): twingate status exposes state, network, user, internet security, exit network and client version; the doc says text output 'can change between versions', so scripts should use JSON. hop status and its JSON should share the UI's status model. Source: https://www.twingate.com/docs/twingate-cli
- Show a pending state, do not remove the row (Netmaker Nodes): 'A node pending deletion will be grayed out.' Source: https://learn.netmaker.io/references/user-interface
- Hover to show direct links on a graph (Netmaker Node Graph): hovering a node shows its direct connections; zoom and search by name. A graph or matrix can carry per-device path state without extra columns. Source: https://docs.netmaker.io/docs/references/user-interface (snippet)
- Failover shown as state, not error (Netmaker Auto-Relay): if the active gateway fails, the peer moves to the next reachable one. Source: https://docs.netmaker.io/docs/features/auto-relay (snippet)

**anti_patterns:** - 'Connected' that does not reflect the data path: Twingate says Resources can stop responding while the client shows Connected; only Disconnect and Connect restores them (https://help.twingate.com/articles/7737674798-twingate-client-resources-stop-responding-while-the-client-shows-connected, snippet). Tailscale's GUI shows 'Not Connected' with 'Reconnect' while the macOS VPN profile says 'Connected' and the backend says 'Stopped' (https://github.com/tailscale/tailscale/issues/22198, snippet). This is the failure hopssh's Phase DD addresses per the project CLAUDE.md.
- Status from check-in only: Netmaker shows 'Warning' after 5 minutes and 'Error' after 30 minutes without a check-in, and its docs admit it 'Does not explicitly indicate the health of the node's virtual network connections' (https://learn.netmaker.io/references/user-interface). A dot must mean the lighthouse was reached, not that the agent is alive.
- 'Online' label that ignores forwarding: Twingate's docs say a Connector 'may appear online and healthy in the Admin Console but still fail to forward traffic' (https://www.twingate.com/docs/connector-failures, opened). Online needs to mean reachable from this device.
- Resources disappear when a Connector is offline: Twingate's client drops the affected Resources ('Resources disappears from the Client'), so a broken network looks empty (https://www.twingate.com/docs/connector-failures, opened). This conflicts with showing offline devices with a reason.
- Offline shows a timestamp and nothing else: Headplane's offline row renders only a locale date-time string, with no tooltip or reason (https://github.com/tale/headplane/blob/3a3e5ca6/app/routes/machines/components/machine-row.tsx, opened).
- Notification loops: Tailscale issue 17856 (open) repeats 'Tailscale cannot start because the network is down' until the network returns (https://github.com/tailscale/tailscale/issues/17856, snippet). Send one notification per transition, debounced.
- Notifications nobody sees: Tailscale issue 4006 says the macOS permission prompt is easy to miss, so most users never see notifications (https://github.com/tailscale/tailscale/issues/4006, snippet). Check permission and fall back to the menu bar icon or the window.
- Dock icon that outlives the window and quit paths that disagree: Tailscale issue 17106 (opened) reports that 'Keep running in the menu bar' did not remove the Dock icon; issue 17505 (snippet) reports that Quit behaves differently from the menu bar, Cmd+Q and the Dock (https://github.com/tailscale/tailscale/issues/17505). Tailscale's own contributor said changing Quit behavior was 'unreliable' (issue 17106).
- Status icon lost behind the notch: Twingate's KB says the menu bar icon can be truncated on notched MacBooks and tells users to quit other menu bar apps until it appears (https://help.twingate.com/articles/9450787885-macos-client-twingate-menu-bar-icon-not-visible, opened). Keep a window path for status.
- Generic failure with automatic retry: Cloudflare's CF_PACKET_TUNNEL_UNAVAILABLE shows 'Couldn't connect' and retries, while the docs list the cause; the GUI does not name it (https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/client-errors/, opened).
- Stuck 'Connecting' that needs the user to act: Cloudflare's changelog says the client 'may become stuck in a Connecting state' and the fix is to select Disconnect and then Connect (https://developers.cloudflare.com/changelog/post/2026-03-10-warp-macos-beta/, opened). Recover automatically before asking the user.
- Sort-less large tables: Tailscale's team has avoided sortable Machines columns, and FR 13241 asking for them has been open since 2024-08 (updated 2026-03-16) (https://github.com/tailscale/tailscale/issues/1061, /2540, /13241, snippets). Supports the decision that every list is sortable.
- Time-window badges: headscale-ui's PR 150 replaced time-based badges with the online property, falling back to lastSeen only when it is absent (https://github.com/gurucomputing/headscale-ui/pull/150, snippet). A time window can show a dead device as fresh. Use the live property first.
- Text status that scripts parse: Twingate's CLI doc warns the text output 'can change between versions' (https://www.twingate.com/docs/twingate-cli, opened). Version the JSON output.
- GUI retired for CLI: Netmaker deprecated its Windows netclient GUI in v0.23.0 in favour of PowerShell (https://help.netmaker.io/en/articles/9053753-netclient-gui-is-deprecated-since-from-v0-23-0, snippet). Keep the tray and the CLI reporting the same status so the GUI is never the only source.
- Five status vocabularies across surfaces: Cloudflare ('Connected', 'Ok(Connected)', 'Reconnecting to service'), Netmaker ('Warning', 'Error', 'Connected'), Headplane ('Connected' or a date), Tailscale ('active', 'idle', '-', 'relay'), ZeroTier ('ONLINE' vs relative time). Use one status model across tray, window and CLI, which matters for the per-OS wording work.
- Quit overridden by a watchdog: Twingate's docs say a user who stops the client in Task Manager or Activity Monitor stops it, and vendors add MDM or a scheduled task to bring it back (https://www.twingate.com/docs/internet-security-client-configuration, snippet). Respect Exit and make any restart explicit.

**Source check:**

**confirmed:** - Twingate: after sign-in the client shows 'online' (https://www.twingate.com/docs/macos). CLI status 'Connected' and resource list fields, '--all' for background Resources, and 'can change between versions' are verbatim (https://www.twingate.com/docs/twingate-cli). Stuck 'Disconnected' with an unresponsive connect button and 'More > Troubleshoot > View Logs' are verbatim (https://www.twingate.com/docs/device-failures).
- Twingate: a Connector 'may appear online and healthy in the Admin Console but still fail to forward traffic' is verbatim (https://www.twingate.com/docs/connector-failures). Connector Controller time tolerance '+/- 5 seconds', 'as seen by the Controller', and STUN discovery are verbatim (https://www.twingate.com/docs/connector-details). Connector status emails on offline and back online, with per-Connector opt-out, are confirmed (https://www.twingate.com/docs/connectors).
- Twingate changelog entries are confirmed with versions and dates: 'All Resources' sub-menu above 10 Resources (macOS 2024.347, Windows 2025.27); background Resources hidden for troubleshooting; Resource search on macOS 2026.29; tray menu on relaunch (macOS 2025.138); Windows 2024.235 Quit stops client and service; 2025.72 opt-in reauth notifications; 2026.239 Linux notifications on by default; 2026.279 and 2026.302 notification fixes (https://www.twingate.com/changelog/clients).
- Twingate KB 7737674798 is confirmed from the full article: the client 'shows Connected throughout', no error is displayed, and Disconnect then Connect restores access with no full quit (https://help.twingate.com/articles/7737674798-twingate-client-resources-stop-responding-while-the-client-shows-connected). KB 9450787885 (notch truncation; quit other menu bar apps) and KB 8531799362 (quit, then drag to the Bin) are confirmed.
- Cloudflare: the 17 connection-stage strings and their order are verbatim (https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/connectivity-status/). 'Ok(Connected)' is in warp-status.txt per https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/troubleshooting-guide/. Client-error strings (Reconnecting to service, Service not responding, Restart required, Setup required suffixes, Couldn't connect with automatic retry, CF_DNS_PROXY_FAILURE may name mDNSResponder) are confirmed (https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/client-errors/).
- Cloudflare: the Connect/Disconnect button replacing the toggle in 2026.3.566.1 beta, the collapsible bar with connectivity, settings and device profile, and the 'stuck in Connecting, fix by Disconnect then Connect' text are confirmed (https://developers.cloudflare.com/changelog/post/2026-03-10-warp-macos-beta/). The admin-disconnect state is confirmed: client-errors has an 'Admin directed disconnect' section, 'Unable to connect', cause 'The account administrator has disconnected the Cloudflare One Client for all devices' (same client-errors URL). The GUI string is still not given.
- Defguard: tray 'connect and disconnect from locations', full window for configuration, logs and settings (https://docs.defguard.net/using-defguard-for-end-users/desktop-client). 'Disconnect' next to the connected location and the 'Predefined traffic only' / 'All traffic is allowed' options are confirmed (https://docs.defguard.net/using-defguard-for-end-users/desktop-client/instance-configuration). Caption 'MFA ready to connect' is confirmed (https://defguard.net/release-feature/new-desktop-client). Device posture wording 'non-compliant endpoints simply can't establish a connection' is confirmed, but it is on the GitHub releases page and the 2.1 blog, not the release-feature page (https://github.com/DefGuard/client/releases).
- Defguard release entries are confirmed on https://github.com/DefGuard/client/releases: v2.2.0 (06 Nov) 'Autostart and start minimized settings', 'Detect conflicting locations on connect', 'Autostart for Macs'; v2.2.2 (27 Nov) 'Fix macos tray crash'; v2.1.0 (04 Sep) 'rounded corners for tray window on macos' and 'remove extra window decorations from macos tray window'.
- Headplane: the row shows 'Connected' only when online and not expired, otherwise a locale date string; the IP dropdown copies with toast 'Copied IP address to clipboard'; Version shows 'Unknown' when hostInfo is missing; OS is truncated (https://github.com/tale/headplane/blob/3a3e5ca6/app/routes/machines/components/machine-row.tsx). Status filter values online, offline, expired are confirmed. PR 507 (merged 2026-03-30) keeps user, tag, status, route and q in URL search params (https://github.com/tale/headplane/pull/507). PR 377 (merged 2025-12-05) adds name/IP search and sortable columns (https://github.com/tale/headplane/pull/377).
- headscale-ui: static-site release, tested on current stable Headscale in Chrome and Firefox (desktop and mobile) is confirmed (https://github.com/gurucomputing/headscale-ui). PR 150 'online' property with lastSeen fallback is confirmed, merged 2024-10-01 (https://github.com/gurucomputing/headscale-ui/pull/150).
- Netmaker: Status column 'Warning' after 5 minutes and 'Error' after 30 minutes, with the note that it does not show virtual-network health; 'Connected' field; pending-deletion rows grayed out; 'Search Devices' / 'Look up a host by name'; node-graph hover shows direct connections; node status enum online, offline, warning, error, unknown, disconnected (https://learn.netmaker.io/references/user-interface, https://learn.netmaker.io/api-spec/nodes). Netmaker v0.30.0 (published 2025-01-15) 'Improved Connectivity Status Indicator' and 'real-time troubleshooting tips' are confirmed (https://www.netmaker.io/resources/release-v0-30-0).
- Netmaker Desktop: 'Simply select your network and hit Connect' is confirmed (https://www.netmaker.io/resources/netmakers-new-desktop-apps-redesigned-and-peer-to-peer). Power-button connect step, launch after install, Log in / Continue with SSO, and the legacy 'Connect / Disconnect to network' switch are confirmed (https://learn.netmaker.io/getting-started/server-and-client-management/client-installation/netmaker-desktop-installation). Exit selector below the power button with None, Auto and a specific exit; each exit shows latency; the lowest-latency one is labelled 'Nearest'; 169 ms is only an example (same install page). 'Improved status visibility for tunnel state and exit modes' is confirmed (https://github.com/gravitl/netmaker/releases/tag/v1.8.0). The Windows netclient GUI deprecation in v0.23.0 for PowerShell is confirmed (https://help.netmaker.io/en/articles/9053753-netclient-gui-is-deprecated-since-from-v0-23-0).
- WireGuard macOS: the Localizable.strings values are confirmed: Inactive, Activating, Active, Deactivating; Activate, Deactivate, Disable On-Demand and Deactivate; Now, '%@ ago', '(System clock wound backwards)'; Quit WireGuard, Close Window, Manage Tunnels; the close-manager text 'WireGuard will continue to be available from the menu bar icon'; and the quit alert with 'Quit WireGuard' and 'Close Tunnels Manager' (https://git.zx2c4.com/wireguard-apple/plain/Sources/WireGuardApp/Base.lproj/Localizable.strings). AppDelegate quit shows no alert and terminates when no tunnel is active (https://git.zx2c4.com/wireguard-apple/plain/Sources/WireGuardApp/UI/macOS/AppDelegate.swift).
- WireGuard Windows: the README 'fully-featured WireGuard client for Windows that uses WireGuardNT' and the docs/ file list (netquirk.md, adminregistry.md) are confirmed (https://github.com/WireGuard/wireguard-windows). Search snippet of the generated strings lists 'Active', 'Inactive', 'Latest handshake:' and 'Status: %s' (https://git.zx2c4.com/wireguard-windows/tree/zgotext.go?h=v0.1.0).
- Tailscale: the beta blog (2025-09-26) confirms the 'Connected' button, the searchable device list with connection status, the 'very visible red dot' for critical errors, relaunch from the menu bar dropdown, and that quitting-preference is for the upcoming 1.90 (https://tailscale.com/blog/windowed-macos-ui-beta). Issue #17106 is confirmed: closed 2025-10-24; 'Keep running in the menu bar' did not remove the Dock icon; contributor said Quit behavior is 'not super reliable' on 2025-10-10 (https://github.com/tailscale/tailscale/issues/17106). Issue #22198 is confirmed: GUI 'Not Connected' with Reconnect while the VPN profile says Connected and the backend says Stopped (https://github.com/tailscale/tailscale/issues/22198). CLI 'active', 'idle', '-' and direct/relay/peer-relay, and the --json 'format subject to change' warning, are confirmed (https://tailscale.com/kb/1080/cli). Machines filter names and 'Last seen' options are confirmed, with no column sorting described (https://tailscale.com/docs/features/access-control/device-management/how-to/filter).
- Tailscale sorting claims are confirmed: #1061 closed 2021-02-08 with the 'proxy' argument (https://github.com/tailscale/tailscale/issues/1061); #2540 open, 'not currently planning on adding sorting' (https://github.com/tailscale/tailscale/issues/2540); #13241 opened 2024-08-23, open, last activity 2026-03-16 (https://github.com/tailscale/tailscale/issues/13241).
- ZeroTier Central: 'Not Authorized', Authorize, Deauthorize ('won't be able to communicate'), Reject ('de-authorized and hidden'), Show Rejected Devices, Add Member Device with a 10-character Node ID, and legacy Auth and Hidden checkboxes are confirmed (https://docs.zerotier.com/networks/). FlexKVM's TCP-relay wording ('UDP is completely blocked') is confirmed (https://flexkvm.com/latest/en/guide/vpn/zerotier).
**corrected:** - Tailscale windowed UI default from 1.96.2 is a first-party claim, not third-party: https://tailscale.com/blog/macos-notch-escape says 'enabled by default starting with version 1.96.2'. The Sept 2025 beta blog says the UI is available from v1.88 and 'very much in beta' (https://tailscale.com/blog/windowed-macos-ui-beta). The 1.96.2 'generally available' entry is in the App Store notes (https://apps.apple.com/gb/app/tailscale/id1475387142?mt=12).
- Tailscale Dock sentence ('The Tailscale dock icon on macOS appears whenever an application window exists...') is not in the beta blog. It is in https://tailscale.com/docs/features/tailscale-system-policies, which also says HideDockIcon was added in 1.94.
- Tailscale issue #17505 is mischaracterized. It is about Quit after closing the window (Cmd+W), which quits fully though it should keep running. Quit from the menu bar is accepted as quitting fully. Cmd+Q and the Dock work as intended with Keep running on. It was opened 2025-10-08 and closed 2025-10-10 (https://github.com/tailscale/tailscale/issues/17505). It does not compare menu bar, Cmd+Q and Dock as the finding says.
- Tailscale issue #17856 is closed, not open. Opened 2025-11-12, closed 2025-11-13 as completed (https://github.com/tailscale/tailscale/issues/17856). The repeating 'Tailscale cannot start because the network is down' message is confirmed.
- Tailscale issue #4006 is closed (opened 2022-02-22, closed 2022-03-08). The 'easy to miss' quote is confirmed, from contributor DentonGentry (https://github.com/tailscale/tailscale/issues/4006).
- Tailscale menu bar exclamation mark for connectivity-affecting health issues, and the macOS health notification list, are in v1.70.0, dated Jul 17, 2024, not 'date not shown' (https://github.com/tailscale/tailscale/releases/tag/v1.70.0).
- Tailscale 'Client starts automatically after the first login' is an Android 1.68.1 entry from June 2024, not macOS (https://www.apkmirror.com/apk/tailscale-inc/tailscale/tailscale-1-68-1-t92eacec73-g4a5d087d56d-release/tailscale-1-68-1-t92eacec73-g4a5d087d56d-2-android-apk-download/).
- Tailscale CLI sample rows differ: the doc sample is 'active; hybrid-pq; direct <ip-port>, tx 1116 rx 1124' with hybrid-pq shown only under --verbose. The relay sample uses the placeholder '<relay-server>'; the city code is described in the field text (https://tailscale.com/kb/1080/cli).
- Tailscale sorting quote attribution: #1061 (2020-12-24) says sorting is 'usually a proxy for a better kind of sorting/filtering'. The phrase 'usually a proxy for what people actually want' is from #2537, quoted in #2540 (2021-07-28).
- Headplane default sort is name ascending, not Last Seen. In the lastSeen sort, ascending puts offline machines first and online last; online-first only in descending (https://github.com/tale/headplane/blob/b3c0c1c6/app/routes/machines/overview.tsx). The 'online machines first' claim is wrong for the default direction.
- Headplane 'Badges only use color...' sentence is under the unreleased 'Next' heading above 0.8.1, not a shipped release (https://github.com/tale/headplane/blob/main/CHANGELOG.md).
- Netmaker host-to-host connectivity view ('connectivity status of all the hosts') is confirmed at https://docs.netmaker.io/docs/operations-guide/monitoring-your-network, but Metrics is a paid feature: 'Metrics (Pro)' and Netmaker Pro analytics (https://docs.netmaker.org/docs/features, https://learn.netmaker.io/features/telemetry-and-logging/metrics). The finding omits that.
- Netmaker Desktop 'automatically fail over to healthy gateway hubs' is not on https://github.com/gravitl/netmaker/releases/tag/v1.8.0. The netmaker.io 1.8 article's feature list marks Failover 'Only available in EE and SaaS' (https://www.netmaker.io/resources/netmaker-1-8-brings-better-connectivity-with-a-new-desktop-client-windows-routing-and-ssh-capabilities). The Pro-tier FailOver Servers are at https://docs.netmaker.org/docs/features.
- Defguard product version is out of date. The current release line in the GitHub releases page is v2.2.x (v2.2.2 on 27 Nov). '2.1' is the older 2.1.0 of 04 Sep (https://github.com/DefGuard/client/releases).
- Defguard quote 'a minimalistic tray version for day-to-day activities' is not on https://defguard.net/release-feature/new-desktop-client. The 2.1 blog says 'a minimalistic layout with an intuitive instance picker' (https://defguard.net/blog/defguard-2-1-release).
- Defguard 'Open Defguard' appears in the docs only as the update-notice step 'Click Open Defguard' (https://docs.defguard.net/using-defguard-for-end-users/desktop-client). It is not a verified tray menu item.
- Defguard 'System tray now correctly reflects VPN status' is in App Store notes (https://apps.apple.com/pg/app/defguard-desktop-client/id6754601166?mt=12). The GitHub issue #773 comment says the tray fix is in Client v1.6.5 (https://github.com/DefGuard/client/issues/773). The version is therefore resolved.
- Cloudflare 'empty white window after wake from sleep' is in https://developers.cloudflare.com/changelog/post/2026-03-10-warp-macos-beta/, not the macOS or common-issues pages. The fix is to exit and reopen the client. The same changelog lists the stuck-Connecting fix as Disconnect then Connect, or change the client's operation mode.
- Cloudflare macOS log locations: GUI logs are under <local path> daemon and install logs under /Library/Application Support/Cloudflare. ~/Library/Logs/Cloudflare alone is incomplete (https://developers.cloudflare.com/warp-client/get-started/macos/).
- Cloudflare 'the GUI does not name' the CF_PACKET_TUNNEL_UNAVAILABLE cause is unsupported. The client-errors page lists the cause but does not say whether the GUI shows it (https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/troubleshooting/client-errors/).
- Twingate lock icon, 'Authenticate' and 'Renew Session' are on https://www.twingate.com/docs/using-twingate, not on https://www.twingate.com/docs/macos as cited.
- Twingate 'will sit unobtrusively in the background' is not verbatim on either docs page. The closest text is 'you can leave Twingate connected in the background' (https://www.twingate.com/docs/macos) and 'You may leave the Client connected' (https://www.twingate.com/docs/using-twingate).
- Twingate connector-details does not show a 'P2P vs. Relayed' label, an Online/Offline field, or a relayed label. It has uptime and downtime text and STUN/P2P notes (https://www.twingate.com/docs/connector-details).
- Twingate internet-security doc has no scheduled task. Recovery mechanisms are MDM auto-restart, a macOS KeepAlive Launch Agent, and a Windows Intune remediation script (https://www.twingate.com/docs/internet-security-client-configuration).
- Twingate quoted error 'The Client displays a connection error when attempting to reach a Resource.' is not on https://www.twingate.com/docs/device-failures and did not appear in search. Do not quote it.
- Twingate connector-failures: 'disappears from the Client' is one listed symptom of an offline or flapping Connector, and the page says Resources 'can become unreachable or disappear', not that they always do (https://www.twingate.com/docs/connector-failures).
- ZeroTier ONLINE is defined by the official doc as 'able to communicate with the global root infrastructure'. OFFLINE is 'unable to contact the root infrastructure but will continue retrying' (https://docs.zerotier.com/cli/). 'Connected to at least one root or peer' is FlexKVM's third-party wording (https://flexkvm.com/latest/en/guide/vpn/zerotier).
- ZeroTier forum quote ('Instead of a green ONLINE or a red timestamp...') cannot be checked: discuss.zerotier.com/t/central-change-rollout-last-seen/12836 301-redirects to https://www.zerotier.com/.
- WireGuard timers: the protocol page has no numbers, which the finding is right about. Whitepaper section 6.1 gives REKEY_AFTER_TIME 120 s, REJECT_AFTER_TIME 180 s, KEEPALIVE_TIMEOUT 10 s, REKEY_TIMEOUT 5 s (https://www.wireguard.com/papers/wireguard.pdf). The 120 s is a rekey interval for active sessions. An idle tunnel does not renew its handshake ('Without traffic it does not renew', https://www.miroslavkral.eu/en/navody/wireguard-windows/). So 'healthy handshake within two minutes' holds only while traffic flows.
**still_unverified:** - Twingate: tray or menu bar item names, a Resource online/offline indicator, the 'Connect to...' reconnect wording, and macOS Dock, window-close and quit wording were not found in the opened pages. A university KB (https://service.tamu.edu/TDClient/36/Portal/KB/PrintArticle?ID=799) describes a green dot (active) and gray dot (needs re-auth) on an older Mac client; this is third-party and unconfirmed for the current client.
- Cloudflare: the final 'connected' label in the GUI and the exact GUI string for the admin-directed disconnect were not found in the opened pages. The consumer-versus-Zero-Trust label on the get-started/macos page was not checked.
- Defguard: the 'Connect VPN' tray label, tray quit/Dock/window-close behaviour, and the full status vocabulary were not found in the opened pages. The device-list description was not checked.
- Headplane: the ExpiryTag label text and the StatusCircle markup are in files that were not fetched.
- headscale-ui: the DeepWiki claims (sort by ID, name or last seen; badge green within 1 h, yellow within 24 h, red beyond) are third-party AI-generated docs. The fetch was rate-limited (HTTP 429) and they remain unverified.
- Netmaker: the Devices list columns (Health Status, Endpoint, Public Port, Version, Sync) were seen only in the UI reference, and the default order of the Nodes list was not verified.
- WireGuard Windows tray colours (green when active, red inactive, yellow connecting) are third-party only (https://www.vpnsmith.com/en/blog/wireguard-windows-setup; https://deepwiki.com/hwdsl2/wireguard-install/3.1-windows-client-setup; https://vpnbaron.com/docs/manual-setup/windows/wireguard/). The primary overlay code (iconWithOverlayForState in ui/icon.go) returned 404 from both git.zx2c4.com and GitHub, and tray.go does not define it.
- Tailscale: the changelog entries 'status notifications when disconnected are now background notifications, tapping launches the app' and 'Hide Dock Icon' policy timing were not found in the first 100k characters of https://tailscale.com/changelog. Whether the 1.90 quit preference actually shipped is also unverified.
- Tailscale: issues #1734 and #17634 were not opened (snippet only).

