---
type: decision
title: Subnet routes — a node of a network carries traffic to its LAN for the others
status: accepted (2026-12-13); built on the exit-node plumbing (exit-nodes.md)
last_compiled: 2026-12-13
sources:
  - exit-nodes.md
  - ../open-questions.md
  - internal/api/proxy.go
  - internal/api/renew.go
  - internal/api/exit.go
  - internal/client/exit.go
  - internal/client/exit_config.go
  - vendor/github.com/slackhq/nebula/overlay/route.go
  - vendor/github.com/slackhq/nebula/overlay/tun_linux.go
  - vendor/github.com/slackhq/nebula/overlay/tun_darwin.go
---

# Subnet routes

A **subnet route** is an IPv4 range behind a node of the network, its **gateway**: a LAN, a cloud VPC. The other nodes reach hosts in it through the gateway, which forwards and masquerades. This is Tailscale's subnet router (roadmap #5).

Subnet routes were half built and broken until this page. The gateway wrote `{"route": r}` with no `via`, which Nebula refuses ("entry N.via in tun.unsafe_routes is not present"). Peers never got the routes, no certificate covered them, and nothing in the dashboard set them ([[../open-questions]], 2026-12-13). They now share what exit nodes built ([[exit-nodes]]): unsafe networks in the cert with a renewal when they change, `tun.unsafe_routes` through the config overlay, firewall rules with `local_cidr`, forwarding and NAT.

## Decisions

1. **An admin approves a node's routes**, in the dashboard (`PUT …/nodes/{id}/routes`, `CanAdmin`). Nothing is set on the device: a device does not advertise ranges for approval. The server issues the cert, and a device cannot widen it. The same holds for exit nodes (decision 1 there). The device's "Block incoming" switch still wins: with it on, the gateway forwards nothing and says so.
2. **What a route may be:** an IPv4 prefix, not `/0` (that is an exit node), not loopback, link-local or multicast, and not overlapping the network's own address range. It may not overlap **another node's** routes either: one gateway per range, so a peer never has to choose. Failover between two gateways waits. At most 32 routes a node. The lighthouse cannot be a gateway.
3. **The gateway's cert carries its routes** as unsafe networks, beside `0.0.0.0/0` when it is also an exit. Nebula drops a packet for an address outside the gateway's cert, on both sides (`ErrInvalidRemoteIP`, `ErrInvalidLocalIP`). A change of routes makes the next heartbeat ask for a renewal (`renew: true`), as an exit offer does.
4. **Every node of the network may use every route**, once the gateway's current cert covers it. A route the cert does not yet cover is not sent to peers. Narrowing who may use a route waits for rule sets, as for exit nodes (decision 10 there).
5. **A peer installs a route through Nebula** (`tun.unsafe_routes`: `route`, `via` the gateway's mesh address, `install: true`). It needs kernel TUN, on Linux or macOS. It skips a route that lies inside one of its own connected networks (it is on that LAN already, and the route would hide it), and a route that contains the address of the control plane or a lighthouse. It logs each skip.
6. **The gateway lets the traffic in and forwards it.** Its Nebula firewall gets one inbound rule per route: any node, any port, `local_cidr` the route. Without `local_cidr`, a rule covers only the node's own address once its cert has unsafe networks. Forwarding and NAT are the exit's: masquerade, so LAN hosts need no route back. On macOS the NAT goes on the interface by which the route leaves. No DNS is served; that is the exit's.
7. **Down means unreachable, not leaked.** While the gateway is offline, the peer keeps the route, and packets for it go into the tunnel and are lost. They never take the peer's default route.
8. **Status.** The gateway reports whether it forwards for its routes in the exit part of its heartbeat (`subnets.serving`, `subnets.reason`: `userspace`, `windows`, `no-nat-tool`, `incoming-blocked`, `failed`, `other`). The dashboard shows it beside the routes.
9. **The old `routes` field of the heartbeat answer is gone.** Agents that read it wrote the broken config. The answer now has `subnets`: `serve` (this node's approved routes, as its cert covers them) and `routes` (the other nodes' routes: `route`, `via`, `name`). An agent from before this change ignores `subnets`. One that wrote the broken entries has them taken out when it starts, together with its `routes.json`.
10. **IPv4, kernel TUN, Linux and macOS.** Windows, IPv6 and userspace nodes come later. A node that cannot serve says why (decision 8). A node that cannot use routes installs none.

## Known limits

- **A route over a peer's own path breaks that path.** If a route covers the public address by which a peer reaches another node, that tunnel's packets would follow the route. Decision 5 guards the control plane and the lighthouses, not every peer.
- **A gateway that uses an exit node** forwards to a route only where its own routing table has a route for it that is more specific than the default. Otherwise the traffic leaves by the exit.
- **No failover:** one gateway per range (decision 2).

## Where it lives

- Server: `internal/api/subnets.go` (the routes a cert carries, the answer, validation); `UpdateRoutes` in `internal/api/proxy.go`; the cert in `internal/api/renew.go`.
- Agent: `internal/client/subnets.go` (the saved routes and the plan), the overlay in `internal/client/exit_config.go`, forwarding in `exit_linux.go` and `exit_darwin.go`.
- Tests: `internal/e2etest` (a real server: approval, cert, delivery, status) and `scripts/netlab.sh` (scenario `subnet`: a peer reaches a host on the gateway's LAN).
