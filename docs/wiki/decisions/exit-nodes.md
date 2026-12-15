---
type: decision
title: Exit nodes — one node of a network carries another's internet traffic
status: accepted (2026-12-13); decisions 1–11 as recommended, revalidated against the code the same day
last_compiled: 2026-12-13
sources:
  - vendor/github.com/slackhq/nebula/overlay/route.go
  - vendor/github.com/slackhq/nebula/overlay/tun_linux.go
  - vendor/github.com/slackhq/nebula/overlay/tun_darwin.go
  - vendor/github.com/slackhq/nebula/udp/udp_linux.go
  - vendor/github.com/slackhq/nebula/udp/udp_darwin.go
  - internal/pki/pki.go
  - internal/api/renew.go
  - internal/api/proxy.go
  - internal/client/routes.go
  - internal/client/firewall_apply.go
  - ../concepts/firewall-rules.md
  - firewall-rule-sets.md
---

# Exit nodes

An **exit node** is a node of a network that carries other nodes' internet traffic: a device that **uses** it sends everything that is not for the mesh or its own LAN through the tunnel, and the internet sees the exit node's public address. This is Tailscale's exit node. Nothing about it was decided before this page; it starts from the code.

## What Nebula already does, and what hopssh does not

- **`tun.unsafe_routes`** sends a range through the tunnel to a peer: `{route, via, mtu, metric, install}`. `via` is required (a VPN address, or a list `[{gateway, weight}]`; `overlay/route.go:207`). `0.0.0.0/0` is accepted. `install: false` keeps the route in Nebula's own table (it still picks the peer for a packet) but adds nothing to the kernel's (`tun_linux.go:693,732`, `tun_darwin.go:411,438`). Kernel TUN reloads the routes in place; **userspace mode ignores them**.
- **The certificate decides who may route what.** A cert's unsafe networks (v1 `Subnets`, v2 `UnsafeNetworks`) are the ranges a node may send and receive *for others*. The exit node's cert must carry `0.0.0.0/0`: without it the sender drops with `ErrInvalidRemoteIP` and the exit with `ErrInvalidLocalIP`. The **user's** cert needs nothing: a reply from the internet arrives with a source inside the exit's 0/0, and the firewall's conntrack lets it in.
- **Nebula does no NAT.** A packet leaves the exit with the user's VPN address as its source; the exit must masquerade it.
- **The firewall matches only the node's own addresses when `local_cidr` is empty**, as soon as its cert has unsafe networks (`default_local_cidr_any: false`). Forwarding rules need an explicit `local_cidr`.
- **hopssh today:** `IssueCert` sets no unsafe networks; `UpdateRoutes` refuses `/0` ("use exit-node support when shipped"). Subnet routing (roadmap #5) is half built and broken: the gateway writes `{"route": r}` with no `via`, which Nebula refuses, and peers never get the routes. See [[../open-questions]].

## Offer and approval

1. **An admin of the network offers a node** in the dashboard (`CanAdmin`). Nothing is needed on the device. The device's "Block incoming" switch (point 5 of [[firewall-rule-sets]]) still wins: with it on, the node forwards nothing and says so.
2. **The lighthouse / control plane can't be an exit.** Its address is not a node row; it would carry every network's traffic.
3. **Only a node that can forward serves.** Kernel TUN, Linux or macOS, the tools present (iptables or nft; pf), "Block incoming" off. A node that can't reports why in its heartbeat (`exit.reason`: `userspace`, `windows`, `no-nat-tool`, `incoming-blocked`), and the server shows it as offered but **not ready**; nobody's traffic is sent to it.

## Certificate

4. `IssueCert` takes the unsafe networks. Only an offered node's cert carries `0.0.0.0/0`; nobody else's changes.
5. The server records the unsafe networks of the cert it last issued (`nodes.cert_unsafe`). When they differ from what the node should have, the heartbeat answer carries `renew: true` and the agent renews at once, so an offer takes effect in one heartbeat, not at the next renewal.
6. **Withdrawal:** the next cert drops 0/0 (renewed at once, as above). The old cert keeps it until it expires (24 h at most), but the agent removes its forwarding and NAT on the same heartbeat, so the old cert carries nothing. Users are told the exit is gone (below).
7. The server lists an exit as **ready** only after the exit's own heartbeat says it serves (cert with 0/0 loaded, forwarding and NAT in place).

## How a user's device sends its traffic

8. **Two half routes, not a default route:** `0.0.0.0/1` and `128.0.0.0/1` via the exit's VPN address. They win over the default route without replacing it; the mesh, the LAN and any more specific route stay direct. Not chosen: replacing `0/0` (macOS refuses a second default with EEXIST, and taking the old one away breaks the underlay).
9. **Nebula's own UDP must not go into the tunnel.** Without care, the packets to the lighthouse and to peers would follow the half routes into the tunnel they carry.
   - **Linux:** the routes are `install: false` in Nebula; the agent puts a default route via `hop-<name>` in its own table T, `ip rule not fwmark M lookup T`, `ip rule lookup main suppress_prefixlength 0`, `listen.so_mark: M` (`udp_linux.go:295`), and `src_valid_mark=1`. Nebula's socket carries the mark and uses the main table; everything else goes to T. This is how WireGuard's `wg-quick` and Tailscale do it.
   - **macOS:** the routes are `install: false` in Nebula too, and the agent installs the two halves itself (`route add -net 0.0.0.0/1 -interface utunN`). Nebula's own add can't be used: it writes `RTM_ADD` with no metric and treats `EEXIST` as a warning (`tun_darwin.go:418`), so a reject route put there first to block would stay, and `Route.Equal` ignores `via`, so a change of exit is not seen as a change of route. Nebula's UDP socket is bound to the physical interface with `IP_BOUND_IF`, so it ignores the halves. Upstream only ever sets it to 0 (`udp_darwin.go:741,743`): `darwin-udp.patch` (it rewrites those lines already, and two patches can't share lines) adds `udp.SetBoundInterface(index)`, one index for the process, applied to every new socket and on every rebind (`IP_BOUND_IF`, `IPV6_BOUND_IF`); the agent sets the new index before it rebinds when the network changes (it already watches for that).
   - Not chosen: `/32` routes to the lighthouse and every peer's underlay address (peers move, NAT-PMP addresses change, a missed one loops).
10. **The control plane's HTTPS goes around the tunnel the same way**, through `net.Dialer.Control` on the agent's control-plane client: `SO_MARK` on Linux, `IP_BOUND_IF` on macOS. Renewal and heartbeat keep working when the exit is down; that is how the device learns the exit is gone. Its DNS lookup would go to the exit: the agent keeps the control plane's last resolved addresses and dials those when the name doesn't resolve. The LAN and NAT-PMP stay direct, because connected routes are more specific than a /1.
11. **Applied in place**, as an overlay on the config like the firewall and the blocklist (`withOverlays`, `ReloadConfigString`); no restart. The overlay adds `tun.unsafe_routes` (merged with the ones in `nebula.yaml`), `listen.so_mark` and the exit's inbound rules; `sameApartFromOverlays` strips the same keys. **The exit itself installs no unsafe route**: only the user's device does.
12. **One exit per device**, across all its networks: the internet has one way out.
13. **Two layers, the block underneath.** The block goes in first and stays while an exit is chosen; the route through the exit sits on top of it only while the exit is ready, so there is no moment without a route and taking the top layer away leaves the block.
    - **Linux:** table T holds `unreachable default` (v4 and v6) at the highest metric, and the default via `hop-<name>` only while ready; the rules (prio 4870 `lookup main suppress_prefixlength 0`, prio 4871 `not fwmark M lookup T`) are added after Nebula's socket has its mark and removed before it loses it.
    - **macOS:** reject routes for the /1 halves (v4 `0/1`, `128/1`; v6 `::/1`, `8000::/1`), and the four /2 quarters via `utunN` while ready; the more specific quarters win. Nebula's sockets are bound before the routes go in. If another VPN already holds the /1 halves, the agent refuses to use an exit (it says so) rather than take them over.
    - **Every network marks while one uses an exit.** On a device with several networks, the others' Nebula sockets must stay out of T too: while any network chose an exit, every network's config gets `listen.so_mark` (userspace ones included), and a choice made or cleared reconciles the others.
    - **Linux `rp_filter`:** a strict `rp_filter` (1) drops the replies to marked packets; while an exit is used, the strict entries are set to 2 (loose) and put back after.

## Forwarding and NAT on the exit

Applied when the offer arrives, removed when it goes, and cleaned at every start (a crash leaves nothing that outlives the next start). Commands run with `exec.Command` and arguments only.

- **Linux:** `net.ipv4.ip_forward=1` (the old value restored on withdrawal); own chains `HOPSSH-FWD` (accept from and back to `hop-<name>`) and `HOPSSH-NAT` (`-s <network /24> ! -o hop-<name> -j MASQUERADE`), jumped to from the top of `FORWARD` and `POSTROUTING`. Own chains at the top because Docker and ufw set `FORWARD` to DROP. With no `iptables` the node reports `no-nat-tool` (an nft table `inet hopssh` is for later). Forwarding is counted per network and put back to 0 only when the last one stops serving, and only if it was 0.
- **macOS:** `net.inet.ip.forwarding=1`; a pf anchor under `com.apple/` with `nat on <egress> inet from <network /24> to any -> (<egress>)`; pf enabled with a reference (`pfctl -E`, released with `pfctl -X <token>`) so it is not turned off under another user of pf; reloaded when the egress interface changes.
- **Windows:** not in v1 (the node reports `windows`).

## Firewall

- The agent adds an overlay to the exit's inbound rules: from group `node`, any protocol, with `local_cidr` set to each prefix of the **public** IPv4 space (0/0 minus 0/8, 10/8, 100.64/10, 127/8, 169.254/16, 172.16/12, 192.168/16, 224/3). The exit carries traffic to the internet, **not into its own LAN**; that is subnet routing (#5), with its own approval.
- Plus UDP and TCP 53 to its own VPN address, for DNS (below).
- "Block incoming" on the exit removes both.
- Nothing is added on the user's side: replies come back through conntrack.
- Which groups may use an exit comes with rule sets (#8); in v1 every node of the network may.

## DNS

- **The exit answers DNS on its VPN address, port 53** (UDP and TCP, a miekg/dns forwarder like the Windows one): the network's own domain goes to the lighthouse's DNS, everything else to the exit's own resolver. If it can't bind, the node does not serve and reports `failed`: an exit whose DNS doesn't answer would leave its users with no names. On macOS the sockets take `SO_REUSEADDR`: with Internet Sharing on, mDNSResponder answers on `*:53`, and without the option the bind beside it failed and the exit reported `failed` (a Mac mini, 2026-12-15).
- **Linux user:** systemd-resolved, link `hop-<name>`: `dns <exit VPN IP>`, `domain ~.` plus the mesh domain, `default-route yes`. Without resolved, DNS is not moved, and the UI says so.
- **macOS user:** `networksetup -setdnsservers <service> <exit VPN IP>` on every enabled network service; the old servers are saved in `exit-dns.json` (kept through a crash) and put back when the exit is no longer used. The `/etc/resolver` files for mesh names stay. A manual DNS setting survives a change of Wi-Fi; a service that appears later (a USB adapter, tethering) gets the exit's DNS when the agent sees the network change.
- **macOS user, beside another VPN's DNS** (`internal/scdns`, 2026-12-15): the servers of the services are not enough. Of the resolvers that claim no domain, macOS asks the one with the lowest order: Tailscale's is at 100600, the network's own at 200000. So the agent also keeps a resolver of its own in the dynamic store, for every name, at order 1. Measured on a MacBook Pro with Tailscale's DNS on and an exit in use: with the entry 5 of 5 fresh names resolved, without it 0 of 5; `.ts.net` names resolved in both. What matters:
  - The order must be an integer, and `scutil` can only write text, which configd ignores. So the agent calls SystemConfiguration itself, without cgo (dlopen and dlsym; the frameworks can't be imported directly, because a build with cgo would not link).
  - It is a *temporary* value: it goes when the agent's process ends, also after a crash. A permanent one would send every name to an address where nobody answers.
  - It names the mesh interface. mDNSResponder tells resolvers apart by servers and interface and keeps the order of one it knows; without an interface ours is the same one as the network service that was given the exit's address.
  - The 5-second loop that refreshes the host routes puts it again if it is gone (configd started anew, another program). It is the first thing to go when the exit is turned off.
  - Resolvers for a domain of their own (`ts.net`, `/etc/resolver/*`, a company VPN's split DNS) keep it. A VPN that is asked for *every* name no longer is while the exit is in use, so names only its resolver knows, and for which it claims no domain, don't resolve.
- Mesh names keep working through the lighthouse when the exit is gone.
- **macOS: a new choice is tried before it stands** (`internal/client/exit_check.go`, 2026-12-15). Routes can work while no name resolves: with Tailscale's DNS on, macOS asks 100.100.100.100 first, and with the exit in use that resolver timed out while the exit's own resolver answered. Cached names hid it for minutes. So: (1) before anything changes, the choice is refused when another tunnel's resolver would be asked before ours (the lowest `order` in `scutil --dns` among those with no domain; `scutil` does not list them by it); (2) after a choice that is ready took effect, the agent empties the DNS cache and resolves a name as applications do, for up to about 20 s; if none resolves, or the resolver asked first is not the exit's (another VPN's may answer too), it takes the choice back and says why. **Only a new choice**, made on the device or in the dashboard: one that stood before a restart or a network change is never undone, which would break fail closed. Whether a choice is new is kept in memory, not told from its `setAt`: the server sets that back to its own clock for a device whose clock is ahead.

## When the exit goes away: fail closed

- **Exit offline:** the routes stay, packets are lost; nothing leaks onto the local network.
- **Exit withdrawn or deleted:** the heartbeat says `state: gone`; the agent puts unreachable/reject routes in place of the half routes, and the UI says "Exit node gone — internet blocked".
- **Only the user** (turn it off, or choose another exit) gives direct internet back. The choice is kept in `exit.json` and applied at start, before Nebula is up.
- **Agent crashed:** the block outlives it (Linux: T and the rules are the kernel's, the device's route goes with the device; macOS: the reject halves stay, the quarters go with `utunN`), so traffic is blocked until the agent is back. At start the agent applies `exit.json`; with no exit chosen it takes down only what it finds of its own (the rules at 4870/4871, its reject halves, `exit-dns.json`), never another VPN's routes.
- **Network disconnected, agent stopped, or uninstalled:** the user's act, so traffic goes direct: the agent takes the routes, the rules and the DNS down. Uninstall also removes the exit's chains and pf anchor.

## Userspace TUN

Exit nodes need **kernel TUN**, for both roles: Nebula ignores `unsafe_routes` in userspace mode, and its netstack can't forward to the internet. The desktop app's bundled agent shows "Needs the always-on install" with the button that converts it. Not chosen: a forwarder written on the netstack (a userspace NAT, a project of its own).

## IPv6

**IPv4 only in v1.** While an exit is in use, IPv6 is **blocked** on the user's device, so it can't leak around the exit: Linux an `ip -6` table with `unreachable default` and the same rules; macOS reject routes `::/1` and `8000::/1`, and `IPV6_BOUND_IF` on Nebula's socket. IPv6 through the exit needs v2 certs (roadmap #19).

## Server: data and API

**Migration 016** (one transaction):

| column | |
|---|---|
| `nodes.exit_offer INTEGER NOT NULL DEFAULT 0` | offered by an admin |
| `nodes.exit_via TEXT` | the node this one uses; no foreign key, so a deleted exit leaves the choice in place and the device fails closed ("gone") |
| `nodes.exit_set_at INTEGER` | when the choice was made, unix milliseconds; the later one wins between dashboard and device, so a change on a device that was offline is not lost to an older one from the dashboard |
| `nodes.exit_report TEXT` | the exit part of the last heartbeat (`serving`, `reason`), JSON; written at once, only when it changed (not part of the heartbeat flush, whose ten callers would all change) |
| `nodes.cert_unsafe TEXT NOT NULL DEFAULT ''` | the unsafe networks of the last renewed cert, comma separated |

An enrollment cert never carries unsafe networks: a node can't be offered before it exists, and the first heartbeat after an offer asks it to renew.

**Routes** (both `CanAdmin`, `MaxBytesReader`, `writeTimeout`, DTOs, audited):

- `PUT /api/networks/{networkID}/nodes/{nodeID}/exit-node` `{"offer": bool}` — audit `node.exit_offer`, event `node.exit`. 400 for the lighthouse; 409 for a node that uses an exit (no chains).
- `PUT /api/networks/{networkID}/nodes/{nodeID}/exit-node-use` `{"via": nodeID | ""}` — `via` must be in the same network, offered, and not the node itself; a node that offers can't use one. Audit `node.exit_use`, event `node.exit`. Its time is the server's now, or one past the stored one if that is later.
- The device's own choice: the local API `GET`/`PUT /local/exit-node`, applied at once and sent in the heartbeat with its time; the server keeps it if it is later than the stored one and valid, and records a network event `node.exit` with `by: device`. No new server route, no audit entry without a user. A device time ahead of the server's counts as the server's now, or a fast clock would outvote every later choice from the dashboard.

**Heartbeat request:** `exit: {serving, reason, use: {via, setAt, state}}`. Reasons: `userspace`, `windows`, `no-nat-tool`, `incoming-blocked`, `failed`; anything else is stored as `other`.
**Heartbeat answer:** `exit: {offer, use: {via, setAt, state: none|ready|offline|gone, vpnIp (when ready), name}}`, left out when the server could not read the network (the device keeps what it does); `peerInfo[].exit`: `ready` or `offline` for an offered peer; `renew: true` while the cert's unsafe networks do not match the offer. The device adopts `use`, which already merged its own report, unless its own choice changed after it sent the beat.
**States:** `gone` — the exit is deleted or no longer offered; `offline` — offered, but not online, its cert lacks 0.0.0.0/0, or it does not report that it forwards; `ready` — all of it holds.
**`NodeResponse.exit`:** `{offer, ready, reason, via, state}`, left out when the node neither offers nor uses an exit.
`TestE2E_Access` and `TestE2E_Audit` have both routes; `TestE2E_ExitNodes` runs the whole server side against the real server.

## Dashboard and desktop

- **Dashboard, node page:** an "Exit node" card: the switch "Offer as exit node" with its state ("Ready", "Not ready: needs the always-on install", "Blocked by the device") and "Use exit node" (None, or an offered node with its state). Badges in the device list: "Exit", "via <name>".
- **Desktop, Connected view:** "Exit node" per network: None or a ready exit. The line under it: "Internet via <name>", or "Exit node offline — internet blocked [Turn off]". In bundled mode it is disabled with the reason.
- Plain words only: no "unsafe route", "masquerade", "0.0.0.0/0" in the UI.

## v1 does not do

Windows (either role), userspace TUN, IPv6 through the exit, a kill switch that outlives the agent, per-app exits, "allow LAN access" switch (the LAN stays direct, always), subnet routing (#5, a separate PR on the same plumbing).

## Tests

As built (2026-12-13):

- **Unit** (`internal/client/exit*_test.go`, `internal/api/exit_test.go`, `internal/db/exit_test.go`, `internal/pki`): the plan per OS and switch, the rendered `unsafe_routes` and firewall overlay, the exact command lists of each OS with a fake runner, the choice file, the local API, the server's states and validation. `TestDarwinRoutingTable_System` reads the Mac's real routing table (read only).
- **Server e2e** (`internal/api/exit_e2e_test.go`, the real server): who may offer and choose, the audit, the heartbeat fields, 0.0.0.0/0 only in an offered node's cert, `renew: true` after an offer and a withdrawal, a later device choice winning.
- **Agent e2e** (`cmd/agent/exit_e2e_test.go`, the real server and two real agents, in-app; it skips as root): offer → renewed cert with 0.0.0.0/0 → the agent's reason (`userspace`) on the dashboard; the other agent lists the exit, saves its choice, says why it can't use it here, and drops it when the dashboard does; a withdrawal takes 0.0.0.0/0 out of the cert.
- **Network lab** (`internal/netlab/exit_linux_test.go`, `scripts/netlab.sh`, [[../concepts/netlab]], Linux namespaces, kernel TUN): the user behind one router, the exit behind another; the web host sees the exit's address; 20 MB through it; the user's agent killed → blocked, not leaked, and through again after its restart; the exit stopped → blocked, through after its restart; the dashboard's "none" → direct, with no rule or route of ours left in either family. Last run (podman VM, Apple silicon): ready after 1m2s; 20 MB in 3.21 s (52 Mbit/s); blocked 10 s and 15 s while the agent and the exit were down; direct 43 s after "none".
- **Not run:** a Mac routing a real device's traffic through an exit, or serving as one. The two remote Macs could not be reached from the dev Mac (one off the network, the other without a known host key or a key that logs in); the macOS command lists are covered by the unit tests only.

## Not chosen

- Replacing the default route (EEXIST on macOS; breaks the underlay).
- `/32` routes for the underlay (peers move).
- `default_local_cidr_any: true` (opens every unsafe network to every rule).
- The device advertises, an admin approves (two steps where one is enough; the device's "Block incoming" already lets it refuse).
- A userspace exit on the netstack.
- Fixing #5 in the same PR.
- Telling peers about the exit through Nebula or the lighthouse (the heartbeat already carries per-peer data).

## Decisions (accepted 2026-12-13)

1. Only an admin offers a node, in the dashboard; nothing on the device (its "Block incoming" still stops forwarding).
2. The choice of exit is kept on the server, set from the dashboard (admin) or from the device (local API); a change on the device applies at once.
3. Fail closed when the exit goes away; an agent crash fails open in v1.
4. DNS goes through the exit while one is in use.
5. The exit forwards only to public addresses, not into its own LAN.
6. IPv6 is blocked on the user's device while an exit is in use.
7. Kernel TUN only, for both roles.
8. v1 is Linux and macOS for both roles; Windows later.
9. Subnet routing (#5) is fixed in a follow-up PR on the shared plumbing.
10. Any node of the network may use an offered exit (groups come with rule sets).
11. One exit per device, across its networks.

## Revalidation and gaps (2026-12-13)

Every claim above was checked against the vendored Nebula and the code before building. **No decision changed.**

- **7 holds:** userspace mode can't carry it at all: `overlay/user.go:44-46` routes every destination to itself, so a packet for the internet never reaches a peer.
- **6 holds, and is forced:** v1 certs refuse IPv6 networks and unsafe networks (`cert_v1.go:351-353, 369-371`); IPv6 through an exit needs v2 certs.
- **4 needs no CA change:** a v1 cert can carry `0.0.0.0/0` as an unsafe network (`cert_v1.go:355-376`); `unsafe_routes` accepts 0/1, 128/1 and 0/0 (the only overlap check, `route.go:296-303`, is against the VPN networks).
- **5 holds:** with unsafe networks in the cert and `default_local_cidr_any` false (`firewall.go:214`), an empty `local_cidr` matches only the node's own address (`firewall.go:893-908`), so the public-only rules are the only way traffic is forwarded. Replies to the user pass through conntrack (`firewall.go:460-476`).
- **The loop is real:** Nebula's UDP socket is not bound to an interface, so without points 9-10 its packets would follow the half routes. `listen.so_mark` exists on Linux only (`udp_linux.go:295-306`, re-applied on reload); darwin's `ReloadConfig` is empty and `Rebind` sets `IP_BOUND_IF` to 0 (`udp_darwin.go:735-758`). Hence the vendor patch.
- **Changed in the design, not in the decisions:** macOS installs its routes from the agent (point 9), the control-plane bypass uses `Dialer.Control` (point 10), the overlay's keys are named (point 11), and the exit installs no unsafe route.

**Gaps to build** (nothing below exists today):

- (a) `pki.IssueCert` takes no unsafe networks; the groups are written out at each caller (`api/enroll.go`, `api/renew.go`, `api/networks.go`).
- (b) The server can't ask an agent to renew: the heartbeat answer gets `renew`, and the agent renews on it.
- (c) The dashboard has no page per node: the controls go in the network page's device list and a dialog.
- (d) `UpdateRoutes`' refusal of `/0` points at exit nodes; its message changes.
- (e) The sqlc code and the swagger spec are checked in: regenerate both.
- (f) `TestE2E_Access` fails for a route it doesn't know, and the audit test lists the actions: both get the new routes.
- (g) The desktop's jargon tripwire (`lib.rs`) gets the banned words of point "Dashboard and desktop".
- (h) No `iptables`, `nft`, `pfctl`, `sysctl`, `ip rule` or `scutil` code exists in the agent; resolved's `default-route` and `~.` are not used yet. All of it is new.
- (i) Routes reach Nebula today only by a full restart (`client/routes.go`); the exit's go through the in-place overlay.
- (j) The heartbeat is every 60 s by default (the answer's `next` sets it; the e2e harness and the lab set 5 s); an offer, a choice or a withdrawal sends one at once (`signalHeartbeat`).

## Known limits of v1 (as built)

- **Linux with nft and no `iptables`:** the node can't serve (`no-nat-tool`).
- **Linux user without systemd-resolved:** traffic goes through the exit, DNS does not; the device shows the error.
- **macOS:** a DNS setting changed by hand while an exit is used is overwritten at the next network change, and is there again when the exit is no longer used.
- **macOS, names that don't go to the exit:** domains another resolver claims (`ts.net`, `/etc/resolver/*`), and apps that ask a resolver of their own (DNS over HTTPS in a browser, iCloud Private Relay). Looking up a name for an address on the local network goes to the exit, which does not know it.
- **macOS:** an exit is not tried that was chosen while it was offline or while the network was disconnected. A choice made in the dashboard and undone on the device: the desktop app and the agent's log say why, the dashboard only shows no exit.
- **macOS user with another full-tunnel VPN** (its own /1 halves): refused, with the reason; the other VPN is left alone.
- **Exit blocked before its address is known** (chosen on a device that has not had a heartbeat since): routes are blocked, DNS stays where it was.
- **After a crash:** forwarding (`ip_forward`, `net.inet.ip.forwarding`), the pf reference and a loosened `rp_filter` stay as they were set; Linux's `HOPSSH-*` chains stay until the next serve or uninstall (Nebula's firewall still refuses what they would let through).
- **Offering takes up to about two minutes**: the exit learns of the offer at its next heartbeat (up to a minute), renews, and beats again at once; a user's list shows it ready at the user's next heartbeat (up to a minute). The lab measured 1m2s (2026-12-13); before the beat after the renewal it was 1m57s and 3m6s. A choice made on the device beats at once.
- **Linux teardown:** `ip -6 route flush table 4873` leaves the IPv6 unreachable route (iproute2 6.10); the teardown deletes the unreachable routes of both families by name. The lab found it.
- **Other networks of the same device** take the mark a moment after the first claim (they reconcile in turn); their packets in that window are refused, not leaked.
